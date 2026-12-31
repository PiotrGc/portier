// Tests de la configuration : l'exemple du dépôt est bon, et chaque erreur dit quelle clé corriger.
package main

import (
	"net/netip"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/PiotrGc/portier/internal/relais"
)

func TestExemple(t *testing.T) {
	f, err := os.Open("exemples/portier.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	g, err := lireConfig(f)
	normal := relais.Site{Vers: "127.0.0.1:9000", CorpsMax: 10 << 20, Simultanees: 64, Attente: 30 * time.Second, Silence: time.Minute,
		SansCookies: []string{"__Host-session"}}
	grafana := normal // le cookie retiré du site l'est aussi du chemin
	grafana.Vers, grafana.SansBasic, grafana.Sante = "127.0.0.1:9002", true, "/api/health"
	normal.Chemins = map[string]relais.Site{"/grafana/": grafana}
	regle := relais.Site{Vers: "127.0.0.1:9001", CorpsMax: 64 << 10, Simultanees: 8, Attente: 5 * time.Second, Silence: time.Hour}
	voulu := reglages{"127.0.0.1:8080", "acces.log", "127.0.0.1:9180", []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
		map[string]relais.Site{"notes.localhost": normal, "alertes.localhost": regle}}
	if err != nil || !reflect.DeepEqual(g, voulu) {
		t.Errorf("%+v, %v\nvoulu %+v", g, err, voulu)
	}
}

// Ce qui est retiré pour un site l'est aussi pour ses chemins, même s'ils ne le redisent pas.
func TestSecretsRetiresSurLesChemins(t *testing.T) {
	g, err := lireConfig(strings.NewReader(`{"ecouter": "127.0.0.1:8080", "sites": {"a.test": {"vers": "127.0.0.1:1",
		"sans_basic": true, "sans_cookies": ["s"], "chemins": {"/x/": {"vers": "127.0.0.1:2", "sans_cookies": ["t"]}}}}}`))
	x := g.sites["a.test"].Chemins["/x/"]
	if err != nil || !x.SansBasic || strings.Join(x.SansCookies, " ") != "t s" {
		t.Errorf("%+v, %v", x, err)
	}
}

// Une IP privée est acceptée seulement si on l'a demandé, et « partout » jamais.
func TestEcouteSure(t *testing.T) {
	for _, c := range []struct {
		adresse     string
		seul, prive bool
	}{
		{"127.0.0.1:80", true, true}, {"[::1]:80", true, true},
		{"10.1.2.3:80", false, true}, {"172.16.0.1:80", false, true}, {"192.168.1.2:80", false, true}, {"[::ffff:10.0.0.1]:80", false, true},
		{"0.0.0.0:80", false, false}, {"[::]:80", false, false}, {":80", false, false}, {"192.0.2.1:80", false, false},
		{"[2001:db8::1]:80", false, false}, {"169.254.1.1:80", false, false}, {"localhost:80", false, false}, {"10.1.2.3", false, false},
	} {
		if ecouteSure(c.adresse, false) != c.seul || ecouteSure(c.adresse, true) != c.prive {
			t.Errorf("%s : %v sans l'option, %v avec", c.adresse, ecouteSure(c.adresse, false), ecouteSure(c.adresse, true))
		}
	}
}

func TestConfigRefusee(t *testing.T) {
	const ici = `{"ecouter": "127.0.0.1:8080", `
	site := func(s string) string { return ici + `"sites": {"a.test": {` + s + `}}}` }
	cas := []struct{ texte, voulu string }{
		{`{"ecouter": "0.0.0.0:8080", "sites": {}}`, "ecouter"},
		{`{"ecouter": ":8080", "sites": {}}`, "ecouter"},
		{`{"ecouter": "[::]:8080", "sites": {}}`, "ecouter"},
		{`{"ecouter": "192.0.2.1:8080", "sites": {}}`, "ecouter"},
		{`{"ecouter": "localhost:8080", "sites": {}}`, "ecouter"},
		{ici + `"sites": {}}`, "au moins un"},
		{ici + `"site": {}}`, "site"},
		{site(`"vers": "127.0.0.1:9000", "corps_max": 5`), "corps_max"},
		{site(`"vers": "127.0.0.1:9000"`) + "x", "x"},
		{ici + `"sites": {"a.test": {"vers": "127.0.0.1:1"}, "a.test": {"vers": "127.0.0.1:2"}}}`, "duplicate"},
		{ici + `"sites": {"A.test": {"vers": "127.0.0.1:1"}}}`, "minuscules"},
		{ici + `"sites": {"a.test:http": {"vers": "127.0.0.1:1"}}}`, "minuscules"},
		{ici + `"sites": {"": {"vers": "127.0.0.1:1"}}}`, "minuscules"},
		{site(``), "vers"},
		{`{"ecouter": "0.0.0.0:8080", "reseau_prive": true, "sites": {}}`, "ecouter"},
		{`{"ecouter": "10.0.0.2:8080", "sites": {}}`, "ecouter"},
		{`{"ecouter": "10.0.0.2:8080", "reseau_prive": true, "metriques": "0.0.0.0:9180", "sites": {}}`, "metriques"},
		{site(`"vers": "127.0.0.1:1", "sante": "sante"`), "sante"},
		{site(`"vers": "127.0.0.1:1", "sante": "/x HTTP/1.1"`), "sante"},
		{ici + `"voisins": ["10.0.0.0/8"], "sites": {"a.test": {"vers": "127.0.0.1:1"}}}`, "voisins"},
		{ici + `"metriques": "0.0.0.0:9180", "sites": {}}`, "metriques"},
		{ici + `"metriques": "127.0.0.1:8080", "sites": {}}`, "metriques"},
		{ici + `"voisins": ["localhost"], "sites": {"a.test": {"vers": "127.0.0.1:1"}}}`, "voisins"},
		{site(`"vers": "127.0.0.1:1", "sans_cookies": ["a=b"]`), "sans_cookies"},
		{site(`"vers": "127.0.0.1:1", "chemins": {"/x": {"vers": "127.0.0.1:2"}}`), "barre"},
		{site(`"vers": "127.0.0.1:1", "chemins": {"/": {"vers": "127.0.0.1:2"}}`), "barre"},
		{site(`"vers": "127.0.0.1:1", "chemins": {"//x/": {"vers": "127.0.0.1:2"}}`), "barre"},
		{site(`"vers": "127.0.0.1:1", "chemins": {"/../": {"vers": "127.0.0.1:2"}}`), "barre"},
		{site(`"vers": "127.0.0.1:1", "chemins": {"/x/": {"vers": "127.0.0.1:8080"}}`), "a.test/x/, vers : portier"},
		{site(`"vers": "127.0.0.1:1", "chemins": {"/x/": {"vers": "127.0.0.1:2", "chemins": {"/y/": {"vers": "127.0.0.1:3"}}}}`), "un seul niveau"},
		{site(`"vers": "127.0.0.1"`), "vers"},
		{site(`"vers": ":9000"`), "vers"},
		{site(`"vers": "127.0.0.1:0"`), "vers"},
		{site(`"vers": "127.0.0.1:http"`), "vers"},
		{site(`"vers": "127.0.0.1:8080"`), "lui-même"},
		{site(`"vers": "127.0.0.1:9000", "corps_max_ko": -1`), "corps_max_ko"},
		{site(`"vers": "127.0.0.1:9000", "simultanees_max": 129`), "simultanees_max"},
		{site(`"vers": "127.0.0.1:9000", "attente_s": 3601`), "attente_s"},
		{site(`"vers": "127.0.0.1:9000", "silence_s": 86401`), "silence_s"},
	}
	for _, c := range cas {
		if _, err := lireConfig(strings.NewReader(c.texte)); err == nil || !strings.Contains(err.Error(), c.voulu) {
			t.Errorf("%s\n  %v, voulu %q", c.texte, err, c.voulu)
		}
	}
}
