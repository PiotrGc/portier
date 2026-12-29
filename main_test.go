// Tests des options : portier refuse de démarrer avec une configuration dangereuse.
package main

import (
	"strings"
	"testing"
)

func TestOptionsRefusees(t *testing.T) {
	const ici, hote, vers = "127.0.0.1:0", "notes.localhost", "127.0.0.1:9000"
	cas := []struct{ ecouter, hote, vers, voulu string }{
		{"0.0.0.0:8080", hote, vers, "-ecouter"},
		{":8080", hote, vers, "-ecouter"},
		{"192.0.2.1:8080", hote, vers, "-ecouter"},
		{"[::]:8080", hote, vers, "-ecouter"},
		{"localhost:8080", hote, vers, "-ecouter"},
		{ici, "", vers, "-hote"},
		{ici, "Notes.localhost", vers, "-hote"},
		{ici, "notes.localhost:80", vers, "-hote"},
		{ici, hote, "127.0.0.1", "-vers"},
		{ici, hote, "127.0.0.1:", "-vers"},
		{"127.0.0.1:9000", hote, vers, "lui-même"},
	}
	for _, c := range cas {
		if err := lancer(c.ecouter, c.hote, c.vers, 0); err == nil || !strings.Contains(err.Error(), c.voulu) {
			t.Errorf("%+v : %v", c, err)
		}
	}
	if lancer(ici, hote, vers, 1) == nil {
		t.Error("argument en trop accepté")
	}
}
