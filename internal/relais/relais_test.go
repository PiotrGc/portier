// Tests du relais, avec de vraies connexions locales. Le client et le service viennent de la bibliothèque de Go quand
// tout va bien (un avis indépendant), et sont écrits à la main quand il faut mentir, couper ou se taire.
package relais

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PiotrGc/portier/internal/http1"
)

const hote = "notes.localhost"

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard)
	os.Exit(m.Run())
}

// courts : les mêmes délais, en plus court, pour que les tests ne durent pas une minute.
var courts = delais{
	inactif: 2 * time.Second, tete: 300 * time.Millisecond, corps: 900 * time.Millisecond, pause: 300 * time.Millisecond,
	connexion: 300 * time.Millisecond, arret: 2 * time.Second,
}

// devant : un site de test, avec des délais courts lui aussi.
func devant(vers string) Site {
	return Site{Vers: vers, CorpsMax: 10 << 20, Simultanees: 64, Attente: 300 * time.Millisecond, Silence: 600 * time.Millisecond}
}

// petitCorps : 100 octets au plus, et un long délai de réponse, pour voir qu'un refus ne l'attend pas.
func petitCorps(r *Relais) {
	s := r.sites[hote]
	s.CorpsMax, s.Attente = 100, 5*time.Second
	r.sites[hote] = s
}

// demarrer lance un portier devant un seul service, sur un port libre, et rend son adresse.
func demarrer(t *testing.T, vers string, regler ...func(*Relais)) string {
	t.Helper()
	return demarrerSites(t, map[string]Site{hote: devant(vers)}, regler...)
}

func demarrerSites(t *testing.T, sites map[string]Site, regler ...func(*Relais)) string {
	t.Helper()
	r := Nouveau(sites, nil)
	r.delais = courts
	for _, f := range regler {
		f(r)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, fin := context.WithCancel(context.Background())
	fini := make(chan struct{})
	go func() { r.Servir(ctx, l); close(fini) }()
	t.Cleanup(func() { fin(); <-fini })
	return l.Addr().String()
}

// serviceGo lance un service écrit avec net/http et rend son adresse.
func serviceGo(t *testing.T, f http.HandlerFunc) string {
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	return s.Listener.Addr().String()
}

// serviceBrut lance un service qui fait ce que f veut de chaque connexion. Le compteur dit combien il en a reçu.
func serviceBrut(t *testing.T, f func(c net.Conn, br *bufio.Reader)) (string, *atomic.Int32) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var n atomic.Int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			go func() { defer c.Close(); f(c, bufio.NewReader(c)) }()
		}
	}()
	return l.Addr().String(), &n
}

// repond : un service brut qui lit la tête de la requête, puis envoie toujours les mêmes octets et ferme.
func repond(t *testing.T, texte string) (string, *atomic.Int32) {
	return serviceBrut(t, func(c net.Conn, br *bufio.Reader) {
		http1.LireRequete(br)
		io.WriteString(c, texte)
	})
}

func ouvrir(t *testing.T, adresse string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", adresse)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	return c
}

// brut envoie des octets tels quels, et rend tout ce qui revient jusqu'à la fermeture par portier.
func brut(t *testing.T, adresse, texte string) string {
	t.Helper()
	c := ouvrir(t, adresse)
	io.WriteString(c, texte)
	lu, err := io.ReadAll(c)
	if err != nil {
		t.Errorf("la connexion n'a pas été fermée proprement : %v", err)
	}
	return string(lu)
}

// demander fait une vraie requête HTTP avec le client de Go, pour le site de test.
func demander(t *testing.T, methode, adresse, chemin string, corps io.Reader) (*http.Response, string, error) {
	t.Helper()
	req, err := http.NewRequest(methode, "http://"+adresse+chemin, corps)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = hote
	rep, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer rep.Body.Close()
	lu, err := io.ReadAll(rep.Body)
	return rep, string(lu), err
}

func TestRelayer(t *testing.T) {
	t.Parallel()
	service := serviceGo(t, func(w http.ResponseWriter, r *http.Request) {
		corps, _ := io.ReadAll(r.Body)
		w.Header().Add("Set-Cookie", "a=1")
		w.Header().Add("Set-Cookie", "b=2")
		w.WriteHeader(201)
		fmt.Fprintf(w, "%s %s %s %d %d", r.Method, r.RequestURI, r.Host, r.ContentLength, len(corps)) // faux service, jamais lu par un navigateur. nosemgrep
	})
	portier := demarrer(t, service)
	gros := strings.Repeat("x", 200_000)
	cas := []struct {
		methode string
		corps   io.Reader
		voulu   string
	}{
		{"GET", nil, "GET //a%2Fb?c=%20d " + hote + " 0 0"},
		{"POST", strings.NewReader(gros), "POST //a%2Fb?c=%20d " + hote + " 200000 200000"},
		// Un io.Reader dont Go ne connaît pas la taille part en morceaux : le service doit les voir aussi (-1).
		{"PUT", io.MultiReader(strings.NewReader(gros)), "PUT //a%2Fb?c=%20d " + hote + " -1 200000"},
	}
	for _, c := range cas {
		rep, corps, err := demander(t, c.methode, portier, "//a%2Fb?c=%20d", c.corps)
		if err != nil || rep.StatusCode != 201 || corps != c.voulu || len(rep.Header["Set-Cookie"]) != 2 {
			t.Errorf("%s : %v, %q, %v", c.methode, rep, corps, err)
		}
	}
	rep, corps, err := demander(t, "HEAD", portier, "/", nil)
	if err != nil || rep.StatusCode != 201 || corps != "" {
		t.Errorf("HEAD : %v, %q, %v", rep, corps, err)
	}
}

// Ce que le service reçoit vraiment, en-tête par en-tête, quand le client essaie de tricher.
func TestEntetesVersLeService(t *testing.T) {
	t.Parallel()
	recu := make(chan http1.Entetes, 1)
	service, _ := serviceBrut(t, func(c net.Conn, br *bufio.Reader) {
		r, _ := http1.LireRequete(br)
		recu <- r.Entetes
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: X-Interne\r\nX-Interne: 1\r\nKeep-Alive: timeout=5\r\nX-Garde: 1\r\n\r\n")
	})
	portier := demarrer(t, service)
	reponse := brut(t, portier, "POST / HTTP/1.1\r\nHost: Notes.Localhost:8080\r\nConnection: close, X-Secret, X-Forwarded-For, Host\r\n"+
		"X-Secret: 1\r\nX-Forwarded-For: 6.6.6.6\r\nX_Forwarded_For: 6.6.6.6\r\nX-Forwarded-Proto: https\r\nX-Forwarded-User: admin\r\n"+
		"Forwarded: for=6.6.6.6\r\nX-Real-IP: 6.6.6.6\r\nKeep-Alive: 1\r\nProxy-Connection: x\r\nProxy-Authorization: x\r\n"+
		"TE: trailers\r\nTrailer: X\r\nUpgrade: websocket\r\nTransfer_Encoding: chunked\r\nContent-Length: 0\r\nX-Garde: oui\r\nX-Garde: deux\r\n\r\n")
	voulu := http1.Entetes{
		{Nom: "Host", Valeur: "Notes.Localhost:8080"}, {Nom: "X-Garde", Valeur: "oui"}, {Nom: "X-Garde", Valeur: "deux"},
		{Nom: "X-Forwarded-For", Valeur: "127.0.0.1"}, {Nom: "X-Forwarded-Host", Valeur: "Notes.Localhost:8080"},
		{Nom: "X-Forwarded-Proto", Valeur: "http"}, {Nom: "Via", Valeur: "1.1 portier"},
		{Nom: "Connection", Valeur: "close"}, {Nom: "Content-Length", Valeur: "0"},
	}
	if e := <-recu; fmt.Sprint(e) != fmt.Sprint(voulu) {
		t.Errorf("le service a reçu :\n%v\nvoulu :\n%v", e, voulu)
	}
	if reponse != "HTTP/1.1 200 OK\r\nX-Garde: 1\r\nContent-Length: 0\r\nConnection: close\r\n\r\n" {
		t.Errorf("le client a reçu %q", reponse)
	}
}

// Une requête refusée ne doit jamais ouvrir de connexion vers le service.
func TestRefusSansToucherAuService(t *testing.T) {
	t.Parallel()
	service, visites := repond(t, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	portier := demarrer(t, service, petitCorps)
	h := "Host: " + hote + "\r\n"
	cas := []struct {
		nom, texte string
		code       int
	}{
		{"contrebande", "POST / HTTP/1.1\r\n" + h + "Content-Length: 4\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\nGET /cache HTTP/1.1\r\n" + h + "\r\n", 400},
		{"hôte inconnu", "GET / HTTP/1.1\r\nHost: pirate.test\r\n\r\n", 421},
		{"hôte par IP", "GET / HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n", 421},
		{"hôte avec faux port", "GET / HTTP/1.1\r\nHost: " + hote + ":80@pirate.test\r\n\r\n", 421},
		{"destination du client", "GET http://pirate.test/ HTTP/1.1\r\n" + h + "\r\n", 400},
		{"corps annoncé trop grand", "POST / HTTP/1.1\r\n" + h + "Content-Length: 101\r\n\r\n", 413},
		{"Expect inconnu", "POST / HTTP/1.1\r\n" + h + "Expect: cafe\r\nContent-Length: 1\r\n\r\n", 417},
		{"client muet au milieu", "GET / HTTP/1.1\r\nHos", 408},
	}
	for _, c := range cas {
		depart := time.Now()
		if lu := brut(t, portier, c.texte); !strings.HasPrefix(lu, fmt.Sprintf("HTTP/1.1 %d ", c.code)) || strings.Count(lu, "HTTP/1.1") != 1 {
			t.Errorf("%s : %q, voulu %d une seule fois", c.nom, lu, c.code)
		}
		if d := time.Since(depart); d > courts.inactif {
			t.Errorf("%s : %v d'attente", c.nom, d)
		}
	}
	if n := visites.Load(); n != 0 {
		t.Errorf("le service a reçu %d connexions", n)
	}
}

// Les corps en morceaux trop grands, coupés, trop lents ou mal écrits : le service ne doit jamais voir une fin normale.
func TestCorpsClientMauvais(t *testing.T) {
	t.Parallel()
	entier := make(chan bool, 1)
	service, _ := serviceBrut(t, func(c net.Conn, br *bufio.Reader) {
		r, _ := http1.LireRequete(br)
		_, err := io.Copy(io.Discard, http1.Corps(br, r.Corps))
		entier <- err == nil
	})
	// Un long délai de réponse : le refus ne doit pas l'attendre.
	portier := demarrer(t, service, petitCorps)
	debut := "POST / HTTP/1.1\r\nHost: " + hote + "\r\n"
	for _, c := range []struct {
		nom, texte string
		code       int
	}{
		{"trop grand", debut + "Transfer-Encoding: chunked\r\n\r\n65\r\n" + strings.Repeat("x", 101) + "\r\n0\r\n\r\n", 413},
		{"morceau mal écrit", debut + "Transfer-Encoding: chunked\r\n\r\nzz\r\n", 400},
		{"trop lent", debut + "Content-Length: 50\r\n\r\nabc", 408},
	} {
		depart := time.Now()
		if lu := brut(t, portier, c.texte); !strings.HasPrefix(lu, fmt.Sprintf("HTTP/1.1 %d ", c.code)) || time.Since(depart) > 3*time.Second {
			t.Errorf("%s : %q, voulu %d, en %v", c.nom, lu, c.code, time.Since(depart))
		}
		if <-entier {
			t.Errorf("%s : le service a cru le corps entier", c.nom)
		}
	}
	// Un octet de temps en temps évite la limite de pause, pas la durée totale.
	c := ouvrir(t, portier)
	io.WriteString(c, debut+"Content-Length: 50\r\n\r\n")
	go func() {
		for range 50 {
			if _, err := c.Write([]byte("x")); err != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
	depart := time.Now()
	lu, _ := io.ReadAll(c)
	if !strings.HasPrefix(string(lu), "HTTP/1.1 408 ") || time.Since(depart) > 3*time.Second {
		t.Errorf("goutte à goutte : %q en %v", lu, time.Since(depart))
	}
	<-entier
}

// Les services en panne ou menteurs, avant que la tête de la réponse soit partie : un code propre, sans détail.
func TestServiceEnPanne(t *testing.T) {
	t.Parallel()
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	eteint := l.Addr().String()
	l.Close()
	muet, _ := serviceBrut(t, func(c net.Conn, br *bufio.Reader) { io.Copy(io.Discard, br) })
	cas := []struct {
		nom, texte, adresse string
		code                int
	}{
		{"éteint", "", eteint, 502},
		{"muet", "", muet, 504},
		{"ferme sans répondre", "", "", 502},
		{"parle autre chose", "SSH-2.0-x\r\n", "", 502},
		{"coupe dans la tête", "HTTP/1.1 200 OK\r\nX-A", "", 502},
		{"longueur et morceaux", "HTTP/1.1 200 OK\r\nContent-Length: 3\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n", "", 502},
		{"deux longueurs", "HTTP/1.1 200 OK\r\nContent-Length: 3\r\nContent-Length: 4\r\n\r\nabcd", "", 502},
		{"tête énorme", "HTTP/1.1 200 OK\r\nX-A: " + strings.Repeat("a", http1.TailleTete) + "\r\n\r\n", "", 502},
		{"fausse ligne", "HTTP/1.1 200 OK\r\nX-A: 1\nX-B: 2\r\n\r\n", "", 502},
	}
	for _, c := range cas {
		if c.adresse == "" {
			c.adresse, _ = repond(t, c.texte)
		}
		portier := demarrer(t, c.adresse)
		voulu := fmt.Sprintf("%d %s", c.code, textes[c.code])
		depart := time.Now()
		lu := brut(t, portier, "GET / HTTP/1.1\r\nHost: "+hote+"\r\n\r\n")
		if lu != fmt.Sprintf("HTTP/1.1 %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s\n", voulu, len(voulu)+1, voulu) {
			t.Errorf("%s : %q", c.nom, lu)
		}
		if d := time.Since(depart); d > 2*time.Second {
			t.Errorf("%s : %v d'attente", c.nom, d)
		}
	}
}

// Une fois la tête partie, un corps coupé doit se voir : le client de Go doit rendre une erreur, jamais un succès.
func TestReponseCoupee(t *testing.T) {
	t.Parallel()
	for nom, texte := range map[string]string{
		"coupe au milieu, ou annonce trop": "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nabc",
		"coupe entre deux morceaux":        "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n",
		"coupe dans un morceau":            "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n9\r\nabc",
		"morceau mal écrit":                "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabcdef\r\n0\r\n\r\n",
	} {
		service, _ := repond(t, texte)
		if _, lu, err := demander(t, "GET", demarrer(t, service), "/", nil); err == nil || lu != "abc" {
			t.Errorf("%s : %q, %v", nom, lu, err)
		}
	}
	// Un service qui se tait au milieu est coupé aussi, après le délai de silence.
	muet, _ := serviceBrut(t, func(c net.Conn, br *bufio.Reader) {
		http1.LireRequete(br)
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nabc")
		io.Copy(io.Discard, br)
	})
	depart := time.Now()
	if _, lu, err := demander(t, "GET", demarrer(t, muet), "/", nil); err == nil || lu != "abc" || time.Since(depart) > 3*time.Second {
		t.Errorf("muet au milieu : %q, %v, %v", lu, err, time.Since(depart))
	}
}

// Un service annonce 3 octets et en envoie plus, avec une fausse réponse derrière. Le client n'en voit rien, et la
// requête suivante sur la même connexion reçoit sa vraie réponse.
func TestServiceTropBavard(t *testing.T) {
	t.Parallel()
	service, visites := repond(t, "HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\nabcHTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\npirate")
	portier := demarrer(t, service)
	une := "GET / HTTP/1.1\r\nHost: " + hote + "\r\n"
	// Les deux requêtes partent d'un coup : portier doit les séparer lui-même.
	lu := brut(t, portier, une+"\r\n"+une+"Connection: close\r\n\r\n")
	voulu := "HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\nabcHTTP/1.1 200 OK\r\nContent-Length: 3\r\nConnection: close\r\n\r\nabc"
	if lu != voulu || visites.Load() != 2 {
		t.Errorf("%q, %d visites", lu, visites.Load())
	}
}

// La connexion du client ressert après un corps entièrement lu, et la requête suivante commence au bon octet.
func TestConnexionReutiliseeApresUnCorps(t *testing.T) {
	t.Parallel()
	service := serviceGo(t, func(w http.ResponseWriter, r *http.Request) {
		corps, _ := io.ReadAll(r.Body)
		w.Header()["Date"] = nil
		w.Write(corps) // faux service, jamais lu par un navigateur. nosemgrep
	})
	h := " / HTTP/1.1\r\nHost: " + hote + "\r\n"
	lu := brut(t, demarrer(t, service), "POST"+h+"Content-Length: 3\r\n\r\nabc"+
		"POST"+h+"Transfer-Encoding: chunked\r\n\r\n3\r\ndef\r\n0\r\n\r\n"+"GET"+h+"Connection: close\r\n\r\n")
	if strings.Count(lu, "HTTP/1.1 200 OK") != 3 || !strings.Contains(lu, "\r\n\r\nabcHTTP") || !strings.Contains(lu, "\r\n\r\ndefHTTP") {
		t.Errorf("%q", lu)
	}
}

// Le service refuse sans lire le corps. Le client doit recevoir ce refus, et la connexion se fermer : les octets
// restants ne doivent pas être lus comme une nouvelle requête.
func TestReponseAvantLaFinDuCorps(t *testing.T) {
	t.Parallel()
	service, visites := serviceBrut(t, func(c net.Conn, br *bufio.Reader) {
		http1.LireRequete(br)
		io.WriteString(c, "HTTP/1.1 401 Unauthorized\r\nContent-Length: 0\r\n\r\n")
		io.Copy(io.Discard, br)
	})
	portier := demarrer(t, service, func(r *Relais) {
		r.delais.pause, r.delais.corps, r.delais.inactif = 5*time.Second, 5*time.Second, 5*time.Second
	})
	une := " / HTTP/1.1\r\nHost: " + hote + "\r\n"
	depart := time.Now()
	lu := brut(t, portier, "POST"+une+"Content-Length: 1000\r\n\r\nGET"+une+"\r\n")
	if strings.Count(lu, "HTTP/1.1") != 1 || !strings.HasPrefix(lu, "HTTP/1.1 401 ") || visites.Load() != 1 || time.Since(depart) > 3*time.Second {
		t.Errorf("%q, %d visites, %v", lu, visites.Load(), time.Since(depart))
	}
	// Même chose si le corps devient illisible juste après la réponse.
	c := ouvrir(t, portier)
	io.WriteString(c, "POST"+une+"Transfer-Encoding: chunked\r\n\r\n")
	br := bufio.NewReader(c)
	if ligne, _ := br.ReadString('\n'); ligne != "HTTP/1.1 401 Unauthorized\r\n" {
		t.Errorf("%q", ligne)
	}
	io.WriteString(c, "zz\r\nGET"+une+"\r\n")
	if lu, _ := io.ReadAll(br); strings.Contains(string(lu), "HTTP/1.1") || visites.Load() != 2 {
		t.Errorf("%q, %d visites", lu, visites.Load())
	}
}

func TestPermissionAvantLeCorps(t *testing.T) {
	t.Parallel()
	service := serviceGo(t, func(w http.ResponseWriter, r *http.Request) {
		corps, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s%s", corps, r.Header.Get("Expect")) // faux service, jamais lu par un navigateur. nosemgrep
	})
	c := ouvrir(t, demarrer(t, service))
	io.WriteString(c, "POST / HTTP/1.1\r\nHost: "+hote+"\r\nExpect: 100-Continue\r\nContent-Length: 3\r\nConnection: close\r\n\r\n")
	debut := make([]byte, len("HTTP/1.1 100 Continue\r\n\r\n"))
	if _, err := io.ReadFull(c, debut); err != nil || string(debut) != "HTTP/1.1 100 Continue\r\n\r\n" {
		t.Fatalf("%q, %v", debut, err)
	}
	io.WriteString(c, "abc")
	if lu, _ := io.ReadAll(c); !strings.HasPrefix(string(lu), "HTTP/1.1 200 OK") || !strings.HasSuffix(string(lu), "\r\n\r\nabc") {
		t.Errorf("%q", lu)
	}
}

// Les notifications en direct : le premier morceau doit arriver alors que le service n'a pas fini.
func TestAuFurEtAMesure(t *testing.T) {
	t.Parallel()
	suite := make(chan struct{})
	service := serviceGo(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "un")
		w.(http.Flusher).Flush()
		<-suite
		io.WriteString(w, "deux")
	})
	req, _ := http.NewRequest("GET", "http://"+demarrer(t, service), nil)
	req.Host = hote
	rep, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer rep.Body.Close()
	un := make([]byte, 2)
	_, err = io.ReadFull(rep.Body, un)
	close(suite)
	reste, _ := io.ReadAll(rep.Body)
	if err != nil || string(un) != "un" || string(reste) != "deux" {
		t.Errorf("%q puis %q, %v", un, reste, err)
	}
}

// Un client qui ne lit plus sa réponse est lâché : le service voit sa connexion se fermer.
func TestClientQuiNeLitPas(t *testing.T) {
	t.Parallel()
	lache := make(chan struct{})
	service, _ := serviceBrut(t, func(c net.Conn, br *bufio.Reader) {
		http1.LireRequete(br)
		io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
		io.Copy(c, zeros{})
		close(lache)
	})
	io.WriteString(ouvrir(t, demarrer(t, service)), "GET / HTTP/1.1\r\nHost: "+hote+"\r\n\r\n")
	select {
	case <-lache:
	case <-time.After(5 * time.Second):
		t.Error("toujours servi après 5 s")
	}
}

// zeros : une réponse sans fin.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) { return len(p), nil }

// Avec une seule place, le deuxième client attend que le premier parte ; il n'est ni servi ni refusé avant.
func TestNombreDeClients(t *testing.T) {
	t.Parallel()
	service, visites := repond(t, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	portier := demarrer(t, service, func(r *Relais) { r.places = 1 })
	premier := ouvrir(t, portier)
	io.WriteString(premier, "GET / HTTP/1.1\r\nHost: "+hote+"\r\n\r\n")
	bufio.NewReader(premier).ReadString('\n')
	second := ouvrir(t, portier)
	io.WriteString(second, "GET / HTTP/1.1\r\nHost: "+hote+"\r\nConnection: close\r\n\r\n")
	time.Sleep(100 * time.Millisecond)
	if visites.Load() != 1 {
		t.Errorf("%d visites alors que la seule place est prise", visites.Load())
	}
	premier.Close()
	if lu, err := io.ReadAll(second); err != nil || !bytes.HasPrefix(lu, []byte("HTTP/1.1 200")) {
		t.Errorf("%q, %v", lu, err)
	}
}

// À l'arrêt, la requête en cours se termine, et un client qui ne demande rien ne retarde pas la fin.
func TestArretPropre(t *testing.T) {
	t.Parallel()
	recu := make(chan struct{})
	service := serviceGo(t, func(w http.ResponseWriter, r *http.Request) {
		close(recu)
		time.Sleep(200 * time.Millisecond)
		io.WriteString(w, "fini")
	})
	r := Nouveau(map[string]Site{hote: devant(service)}, nil) // délais normaux : 60 s d'inactivité permises
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	ctx, fin := context.WithCancel(context.Background())
	fini := make(chan error, 1)
	go func() { fini <- r.Servir(ctx, l) }()
	ouvrir(t, l.Addr().String()) // connecté, mais muet
	corps := make(chan string, 1)
	go func() {
		_, lu, _ := demander(t, "GET", l.Addr().String(), "/", nil)
		corps <- lu
	}()
	<-recu
	fin()
	if lu := <-corps; lu != "fini" {
		t.Errorf("requête en cours : %q", lu)
	}
	select {
	case err := <-fini:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(3 * time.Second):
		t.Error("portier ne s'arrête pas")
	}
}

// Deux sites derrière le même port : chacun reçoit ses requêtes, avec ses propres limites.
func TestPlusieursSites(t *testing.T) {
	t.Parallel()
	a, _ := repond(t, "HTTP/1.1 200 OK\r\nContent-Length: 1\r\n\r\nA")
	b, _ := repond(t, "HTTP/1.1 200 OK\r\nContent-Length: 1\r\n\r\nB")
	petit := devant(b)
	petit.CorpsMax = 3
	portier := demarrerSites(t, map[string]Site{"a.test": devant(a), "b.test": petit})
	// Une seule connexion : le site est choisi à chaque requête, pas une fois pour toutes.
	requete := func(site, corps, fin string) string {
		return fmt.Sprintf("POST / HTTP/1.1\r\nHost: %s\r\n%sContent-Length: %d\r\n\r\n%s", site, fin, len(corps), corps)
	}
	lu := brut(t, portier, requete("a.test", "abcd", "")+requete("b.test", "abc", "")+requete("A.TEST:80", "", "")+requete("b.test", "abcd", ""))
	var corps []string
	for _, partie := range strings.Split(lu, "\r\n\r\n")[1:] {
		corps = append(corps, partie[:1])
	}
	if strings.Join(corps, "") != "ABA4" || !strings.Contains(lu, "HTTP/1.1 413 ") {
		t.Errorf("%q", lu)
	}
}

// Un site muet et plein répond 503 aux suivants, sans gêner l'autre site ; sa place se libère ensuite.
func TestSitePlein(t *testing.T) {
	t.Parallel()
	recu, liberer := make(chan struct{}, 10), make(chan struct{})
	lent, visites := serviceBrut(t, func(c net.Conn, br *bufio.Reader) {
		http1.LireRequete(br)
		recu <- struct{}{}
		<-liberer
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	})
	vif, _ := repond(t, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	une := devant(lent)
	une.Simultanees, une.Attente = 1, 5*time.Second
	portier := demarrerSites(t, map[string]Site{"lent.test": une, "vif.test": devant(vif)})
	get := func(site string) string { return "GET / HTTP/1.1\r\nHost: " + site + "\r\nConnection: close\r\n\r\n" }

	premier := ouvrir(t, portier)
	io.WriteString(premier, get("lent.test"))
	<-recu
	if lu := brut(t, portier, get("lent.test")); !strings.HasPrefix(lu, "HTTP/1.1 503 Service Unavailable\r\n") {
		t.Errorf("site plein : %q", lu)
	}
	if lu := brut(t, portier, get("vif.test")); !strings.HasPrefix(lu, "HTTP/1.1 200 ") {
		t.Errorf("l'autre site : %q", lu)
	}
	if visites.Load() != 1 {
		t.Errorf("le site plein a reçu %d connexions", visites.Load())
	}
	close(liberer)
	io.ReadAll(premier)
	if lu := brut(t, portier, get("lent.test")); !strings.HasPrefix(lu, "HTTP/1.1 200 ") {
		t.Errorf("place libérée : %q", lu)
	}
}

// Le délai de réponse est celui du site : le lent a droit à plus de temps que l'autre.
func TestDelaisParSite(t *testing.T) {
	t.Parallel()
	service, _ := serviceBrut(t, func(c net.Conn, br *bufio.Reader) {
		http1.LireRequete(br)
		time.Sleep(700 * time.Millisecond)
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	})
	patient := devant(service)
	patient.Attente = 5 * time.Second
	portier := demarrerSites(t, map[string]Site{"patient.test": patient, "presse.test": devant(service)})
	for site, code := range map[string]string{"patient.test": "200", "presse.test": "504"} {
		if lu := brut(t, portier, "GET / HTTP/1.1\r\nHost: "+site+"\r\nConnection: close\r\n\r\n"); !strings.HasPrefix(lu, "HTTP/1.1 "+code) {
			t.Errorf("%s : %q, voulu %s", site, lu, code)
		}
	}
	// Un service qui ne répond jamais est attendu une fois, pas deux.
	muet, _ := serviceBrut(t, func(c net.Conn, br *bufio.Reader) { io.Copy(io.Discard, br) })
	seconde := devant(muet)
	seconde.Attente = time.Second
	portier = demarrerSites(t, map[string]Site{"muet.test": seconde})
	depart := time.Now()
	brut(t, portier, "GET / HTTP/1.1\r\nHost: muet.test\r\n\r\n")
	if d := time.Since(depart); d < 900*time.Millisecond || d > 1700*time.Millisecond {
		t.Errorf("service muet : %v d'attente au lieu d'une seconde", d)
	}
}

// Un client qui part rend tout de suite la place du site, que le service n'ait encore rien dit ou soit au milieu de sa
// réponse, et même si le client avait envoyé d'avance le début d'une autre requête.
func TestClientParti(t *testing.T) {
	t.Parallel()
	for nom, c := range map[string]struct{ debut, enPlus string }{
		"avant la réponse":     {"", ""},
		"pendant la réponse":   {"HTTP/1.1 200 OK\r\n\r\n", ""},
		"requête déjà entamée": {"", "GET /"},
	} {
		recu, lache := make(chan struct{}, 1), make(chan struct{}, 1)
		service, _ := serviceBrut(t, func(s net.Conn, br *bufio.Reader) {
			http1.LireRequete(br)
			io.WriteString(s, c.debut)
			recu <- struct{}{}
			io.Copy(io.Discard, br) // se termine quand portier ferme
			lache <- struct{}{}
		})
		lent := devant(service)
		lent.Simultanees, lent.Attente, lent.Silence = 1, 8*time.Second, 8*time.Second
		client := ouvrir(t, demarrerSites(t, map[string]Site{hote: lent}))
		io.WriteString(client, "GET / HTTP/1.1\r\nHost: "+hote+"\r\n\r\n"+c.enPlus)
		<-recu
		if c.debut != "" {
			bufio.NewReader(client).ReadString('\n')
		}
		select {
		case <-lache:
			t.Errorf("%s : coupé alors que le client est là", nom)
		case <-time.After(200 * time.Millisecond):
		}
		client.Close()
		select {
		case <-lache:
		case <-time.After(3 * time.Second):
			t.Errorf("%s : place gardée après le départ du client", nom)
		}
	}
}
