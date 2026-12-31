// Tests du journal (format, secrets, taille bornée) et de la page de métriques.
package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PiotrGc/portier/internal/http1"
	"github.com/PiotrGc/portier/internal/relais"
)

func acces(cible string, entetes ...http1.Entete) relais.Acces {
	return relais.Acces{Site: "a.test", Connecte: netip.MustParseAddr("127.0.0.1"), Client: netip.MustParseAddr("192.0.2.9"),
		Requete: http1.Requete{Methode: "GET", Cible: cible, Hote: "a.test", Entetes: entetes},
		Code:    404, Taille: 12, Debut: time.UnixMicro(1766253600_250000), Duree: 1500 * time.Microsecond}
}

// La ligne exacte : les mêmes clés que Caddy, celles que Sonde lit.
func TestLigneDuJournal(t *testing.T) {
	ligne, err := formater(acces("/a?q=1", http1.Entete{Nom: "user-agent", Valeur: "curl/8"}))
	voulu := `{"level":"info","ts":1766253600.25,"logger":"http.log.access.portier","msg":"handled request","request":` +
		`{"remote_ip":"127.0.0.1","client_ip":"192.0.2.9","proto":"HTTP/1.1","method":"GET","host":"a.test","uri":"/a?q=REDACTED",` +
		`"headers":{"User-Agent":["curl/8"]}},"status":404,"size":12,"duration":0.0015}` + "\n"
	if err != nil || string(ligne) != voulu {
		t.Errorf("%s%v\nvoulu\n%s", ligne, err, voulu)
	}
}

func TestAucunSecretDansLeJournal(t *testing.T) {
	const s = "S3CRET"
	for _, cible := range []string{"/?auth=" + s, "/?a=1&token=" + s + "&b", "/?" + s, "/?a&" + s, "/?a=b=" + s, "/?a=?" + s, "/?a;t=" + s,
		"/?" + s + "=", "/?" + s + "==", "/?a=1&" + s + "=", "/?" + strings.Repeat(s, 6) + "=x", "/?" + s + "+/=x"} {
		ligne, err := formater(acces(cible, http1.Entete{Nom: "Cookie", Valeur: s}, http1.Entete{Nom: "Authorization", Valeur: s},
			http1.Entete{Nom: "X-Api-Key", Valeur: s}, http1.Entete{Nom: "Referer", Valeur: s}))
		if err != nil || strings.Contains(string(ligne), s) {
			t.Errorf("%s : %s %v", cible, ligne, err)
		}
	}
	if m := masquer("/a?b=1&&c&d="); m != "/a?b=REDACTED&&REDACTED&REDACTED" {
		t.Errorf("%s", m)
	}
}

// Un client ne peut ni créer une deuxième ligne, ni faire une ligne énorme, ni empêcher d'écrire avec des octets bizarres.
func TestTexteHostileDansLeJournal(t *testing.T) {
	for _, texte := range []string{"a\"}\n{\"status\":200}", "\xff\xfe", "\x1b[2J", strings.Repeat("é", 20_000)} {
		ligne, err := formater(acces("/"+texte, http1.Entete{Nom: "User-Agent", Valeur: texte}))
		var lu ligneAcces
		if err != nil || bytes.Count(ligne, []byte("\n")) != 1 || len(ligne) > 3*maxTexte || bytes.ContainsRune(ligne, 0x1b) ||
			json.Unmarshal(ligne, &lu) != nil || lu.Code != 404 {
			t.Errorf("%.40q : %d octets, %v", texte, len(ligne), err)
		}
	}
}

// Beaucoup de requêtes à la fois : aucune ligne mélangée ni perdue, deux fichiers au plus, chacun sous la limite.
func TestTailleDuJournal(t *testing.T) {
	chemin := filepath.Join(t.TempDir(), "acces.log")
	os.WriteFile(chemin, []byte("ligne coupée par une panne"), 0o600)
	j, err := ouvrirJournal(chemin)
	if err != nil {
		t.Fatal(err)
	}
	j.max = 20_000 // une ligne fait un peu moins de 300 octets : 100 lignes demandent un renommage, pas deux
	var tous sync.WaitGroup
	for range 100 {
		tous.Go(func() { j.noter(acces("/")) })
	}
	tous.Wait()
	bonnes := 0
	for _, f := range []string{chemin, chemin + ".1"} {
		texte, err := os.ReadFile(f)
		if info, _ := os.Stat(f); err != nil || len(texte) > 20_000 || info.Mode().Perm() != 0o600 {
			t.Errorf("%s : %d octets, %v", f, len(texte), err)
		}
		for ligne := range strings.Lines(string(texte)) {
			if json.Valid([]byte(ligne)) {
				bonnes++
			}
		}
	}
	if bonnes != 100 || j.perdues.Load() != 0 {
		t.Errorf("%d lignes lisibles, %d perdues", bonnes, j.perdues.Load())
	}
}

// Renommage impossible : les lignes sont comptées comme perdues et le fichier ne grossit pas ; il repart ensuite.
func TestJournalEnPanne(t *testing.T) {
	chemin := filepath.Join(t.TempDir(), "acces.log")
	j, err := ouvrirJournal(chemin)
	if err != nil {
		t.Fatal(err)
	}
	j.max = 500
	os.MkdirAll(chemin+".1/plein", 0o700) // un dossier non vide ne peut pas être remplacé
	for range 5 {
		j.noter(acces("/"))
	}
	if info, _ := os.Stat(chemin); info.Size() > 500 || j.perdues.Load() != 4 {
		t.Errorf("%d octets, %d perdues", info.Size(), j.perdues.Load())
	}
	os.RemoveAll(chemin + ".1")
	j.noter(acces("/"))
	if j.perdues.Load() != 4 {
		t.Error("ne repart pas après la panne")
	}
	if _, err := ouvrirJournal("/dev/null"); err == nil {
		t.Error("/dev/null accepté comme journal")
	}
}

func TestMetriques(t *testing.T) {
	m := nouvellesMetriques(map[string]relais.Site{"a.test": {Chemins: map[string]relais.Site{"/x/": {}}}}, func() int64 { return 3 },
		func() map[string]bool { return map[string]bool{"a.test": true, "a.test/x/": false} })
	m.compter(acces("/?jeton"))
	lent := acces("/")
	lent.Code, lent.Duree, lent.Taille = 777, time.Minute, 30
	m.compter(lent)
	refus := acces("/")
	refus.Site, refus.Code = "", 421
	m.compter(refus)
	rep := httptest.NewRecorder()
	m.serveur().Handler.ServeHTTP(rep, httptest.NewRequest("GET", "/metrics", nil))
	page := rep.Body.String()
	for _, ligne := range []string{
		`portier_info{version="` + version + `"} 1`,
		`portier_requetes_total{site="a.test",code="2xx"} 0`,
		`portier_requetes_total{site="a.test",code="4xx"} 1`,
		`portier_requetes_total{site="a.test",code="5xx"} 1`,
		`portier_requetes_total{site="a.test/x/",code="5xx"} 0`,
		`portier_requetes_total{site="aucun",code="4xx"} 1`,
		`portier_octets_total{site="a.test"} 42`,
		`portier_requete_seconds_bucket{site="a.test",le="0.005"} 1`,
		`portier_requete_seconds_bucket{site="a.test",le="10"} 1`,
		`portier_requete_seconds_bucket{site="a.test",le="+Inf"} 2`,
		`portier_requete_seconds_sum{site="a.test"} 60.0015`,
		`portier_requete_seconds_count{site="a.test"} 2`,
		`portier_service_debout{site="a.test"} 1`,
		`portier_service_debout{site="a.test/x/"} 0`,
		`portier_journal_lignes_perdues_total 3`,
	} {
		if !strings.Contains(page, "\n"+ligne+"\n") {
			t.Errorf("il manque %s", ligne)
		}
	}
	if strings.Contains(page, "jeton") || strings.Contains(page, "192.0.2.9") {
		t.Error("la page montre une requête")
	}
}
