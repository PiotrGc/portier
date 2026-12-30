// Tests de ce que le relais raconte de chaque requête : le journal et les métriques en dépendent.
package relais

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/PiotrGc/portier/internal/http1"
)

func TestAcces(t *testing.T) {
	t.Parallel()
	recus := make(chan Acces, 10)
	service := func(texte string) Site { a, _ := repond(t, texte); return devant(a) }
	bon := service("HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nabcde")
	bon.Chemins = map[string]Site{
		"/m/":     service("HTTP/1.1 201 Created\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n4\r\ndefg\r\n0\r\n\r\n"),
		"/coupe/": service("HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\nabc"),
		"/panne/": service("n'importe quoi\r\n"),
	}
	portier := demarrerSites(t, map[string]Site{"a.test": bon}, func(r *Relais) {
		r.Noter = func(a Acces) { recus <- a }
		r.voisins = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	})
	const h = " HTTP/1.1\r\nHost: a.test\r\nConnection: close\r\nX-Forwarded-For: 192.0.2.9\r\n"
	for _, c := range []struct{ texte, voulu string }{
		{"GET /x?y" + h + "\r\n", "a.test GET /x?y 200 5 192.0.2.9"},
		{"GET /m/" + h + "\r\n", "a.test/m/ GET /m/ 201 7 192.0.2.9"}, // sans les tailles des morceaux
		{"GET /coupe/" + h + "\r\n", "a.test/coupe/ GET /coupe/ 200 3 192.0.2.9"},
		{"GET /panne/" + h + "\r\n", "a.test/panne/ GET /panne/ 502 16 192.0.2.9"},
		{"HEAD /panne/" + h + "\r\n", "a.test/panne/ HEAD /panne/ 502 0 192.0.2.9"},
		{"GET /m" + h + "\r\n", "a.test GET /m 307 23 192.0.2.9"},
		// Une attaque refusée doit se voir dans le journal, avec sa cible : Sonde la cherche là.
		{"GET /m/../../etc/passwd" + h + "\r\n", "a.test GET /m/../../etc/passwd 400 16 192.0.2.9"},
		{"GET /x HTTP/1.1\r\nHost: b.test\r\n\r\n", " GET /x 421 24 127.0.0.1"},
		{"POST /x" + h + "Content-Length: 1\r\nTransfer-Encoding: chunked\r\n\r\n", " POST /x 400 16 192.0.2.9"},
		{"GET http://b.test/" + h + "\r\n", " GET http://b.test/ 400 16 127.0.0.1"},
		{"n'importe quoi\r\n", "   400 16 127.0.0.1"},
	} {
		brut(t, portier, c.texte)
		a := <-recus
		if lu := fmt.Sprintf("%s %s %s %d %d %s", a.Site, a.Requete.Methode, a.Requete.Cible, a.Code, a.Taille, a.Client); lu != c.voulu {
			t.Errorf("%q : %q, voulu %q", c.texte, lu, c.voulu)
		}
		if a.Connecte.String() != "127.0.0.1" || time.Since(a.Debut) > 5*time.Second || a.Duree <= 0 || a.Duree > 2*time.Second {
			t.Errorf("%q : connecté %v, début %v, durée %v", c.texte, a.Connecte, a.Debut, a.Duree)
		}
	}
}

// Le client part avant la réponse : la requête est notée 499, pas 502, car le service n'y est pour rien.
func TestAccesClientParti(t *testing.T) {
	t.Parallel()
	recu, recus := make(chan struct{}), make(chan Acces, 1)
	service, _ := serviceBrut(t, func(c net.Conn, br *bufio.Reader) {
		http1.LireRequete(br)
		close(recu)
		io.Copy(io.Discard, br)
	})
	s := devant(service)
	s.Attente = 5 * time.Second
	client := ouvrir(t, demarrerSites(t, map[string]Site{hote: s}, func(r *Relais) { r.Noter = func(a Acces) { recus <- a } }))
	io.WriteString(client, "GET / HTTP/1.1\r\nHost: "+hote+"\r\n\r\n")
	<-recu
	client.Close()
	if a := <-recus; a.Code != 499 || a.Taille != 0 || a.Duree > 3*time.Second {
		t.Errorf("code %d, %d octets, %v", a.Code, a.Taille, a.Duree)
	}
}
