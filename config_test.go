// Tests de la configuration : l'exemple du dépôt est bon, et chaque erreur dit quelle clé corriger.
package main

import (
	"os"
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
	ecouter, sites, err := lireConfig(f)
	normal := relais.Site{Vers: "127.0.0.1:9000", CorpsMax: 10 << 20, Simultanees: 64, Attente: 30 * time.Second, Silence: time.Minute}
	regle := relais.Site{Vers: "127.0.0.1:9001", CorpsMax: 64 << 10, Simultanees: 8, Attente: 5 * time.Second, Silence: time.Hour}
	if err != nil || ecouter != "127.0.0.1:8080" || len(sites) != 2 || sites["notes.localhost"] != normal || sites["alertes.localhost"] != regle {
		t.Errorf("%q, %+v, %v", ecouter, sites, err)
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
		{ici + `"sites": {"a.test:80": {"vers": "127.0.0.1:1"}}}`, "minuscules"},
		{ici + `"sites": {"": {"vers": "127.0.0.1:1"}}}`, "minuscules"},
		{site(``), "vers"},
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
		if _, _, err := lireConfig(strings.NewReader(c.texte)); err == nil || !strings.Contains(err.Error(), c.voulu) {
			t.Errorf("%s\n  %v, voulu %q", c.texte, err, c.voulu)
		}
	}
}
