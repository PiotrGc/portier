// Tests du contrôle de santé, contre un service qui marche, un éteint, un muet, un en erreur, et un qui revient.
package relais

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PiotrGc/portier/internal/http1"
)

func TestEssayer(t *testing.T) {
	t.Parallel()
	muet, _ := serviceBrut(t, func(c net.Conn, br *bufio.Reader) { io.Copy(io.Discard, br) })
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	eteint := l.Addr().String()
	l.Close()
	demande := make(chan http1.Requete, 1)
	bon, _ := serviceBrut(t, func(c net.Conn, br *bufio.Reader) {
		r, _ := http1.LireRequete(br)
		demande <- r
		io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
	})
	code := func(c string) string { a, _ := repond(t, "HTTP/1.1 "+c+"\r\n\r\n"); return a }
	for _, c := range []struct {
		nom, vers, sante string
		debout           bool
	}{
		{"connexion seule", muet, "", true},
		{"éteint", eteint, "", false},
		{"page bonne", bon, "/sante", true},
		{"renvoi", code("302 Found"), "/", true},
		{"en erreur", code("503 Non"), "/", false},
		{"page absente", code("404 Non"), "/", false},
		{"pas du HTTP", code(""), "/", false},
		{"accepte mais ne répond plus", muet, "/", false},
	} {
		depart := time.Now()
		err := essayer(context.Background(), nouveauSite("a", Site{Vers: c.vers, Sante: c.sante}), 300*time.Millisecond)
		if (err == nil) != c.debout || time.Since(depart) > 2*time.Second {
			t.Errorf("%s : %v en %v", c.nom, err, time.Since(depart))
		}
	}
	if r := <-demande; r.Methode != "GET" || r.Cible != "/sante" || r.Hote != bon {
		t.Errorf("%+v", r)
	}
}

// Un service tombe, puis revient : l'état suit. Pendant la panne, les requêtes partent quand même vers lui.
func TestSurveiller(t *testing.T) {
	t.Parallel()
	var malade atomic.Bool
	service, _ := serviceBrut(t, func(c net.Conn, br *bufio.Reader) {
		if r, _ := http1.LireRequete(br); r.Cible == "/sante" && malade.Load() {
			io.WriteString(c, "HTTP/1.1 500 Non\r\n\r\n")
			return
		}
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	})
	s := devant(service)
	s.Sante = "/sante"
	dessus := s
	dessus.Chemins = map[string]Site{"/x/": s}
	var relais *Relais
	portier := demarrerSites(t, map[string]Site{hote: dessus}, func(r *Relais) { r.delais.sante = 20 * time.Millisecond; relais = r })
	attendre := func(voulu bool) {
		t.Helper()
		for range 200 {
			if e := relais.Debout(); len(e) == 2 && e[hote] == voulu && e[hote+"/x/"] == voulu {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Errorf("jamais %v : %v", voulu, relais.Debout())
	}
	attendre(true)
	malade.Store(true)
	attendre(false)
	if lu := brut(t, portier, "GET / HTTP/1.1\r\nHost: "+hote+"\r\nConnection: close\r\n\r\n"); !strings.HasPrefix(lu, "HTTP/1.1 200 ") {
		t.Errorf("noté en panne, mais il répond : %q", lu)
	}
	malade.Store(false)
	attendre(true)
}
