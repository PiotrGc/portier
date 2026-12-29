// Tests de la lecture de HTTP : ce qui doit être refusé, et une comparaison avec la bibliothèque de Go.
package http1

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"strings"
	"testing"
)

func lecteur(s string) *bufio.Reader { return bufio.NewReader(strings.NewReader(s)) }

// Chaque requête est mauvaise d'une seule façon ; le code attendu est à gauche.
func TestRequetesRefusees(t *testing.T) {
	const h = "Host: a.test\r\n"
	cas := []struct {
		nom, texte string
		code       int
	}{
		{"longueur et morceaux", "POST / HTTP/1.1\r\n" + h + "Content-Length: 5\r\nTransfer-Encoding: chunked\r\n\r\n", 400},
		{"deux longueurs", "POST / HTTP/1.1\r\n" + h + "Content-Length: 5\r\nContent-Length: 6\r\n\r\n", 400},
		{"deux longueurs égales", "POST / HTTP/1.1\r\n" + h + "Content-Length: 5\r\nContent-Length: 5\r\n\r\n", 400},
		{"longueurs en liste", "POST / HTTP/1.1\r\n" + h + "Content-Length: 5, 5\r\n\r\n", 400},
		{"longueur +5", "POST / HTTP/1.1\r\n" + h + "Content-Length: +5\r\n\r\n", 400},
		{"longueur -5", "POST / HTTP/1.1\r\n" + h + "Content-Length: -5\r\n\r\n", 400},
		{"longueur vide", "POST / HTTP/1.1\r\n" + h + "Content-Length:\r\n\r\n", 400},
		{"longueur sur 64 bits", "POST / HTTP/1.1\r\n" + h + "Content-Length: 9223372036854775808\r\n\r\n", 400},
		{"deux encodages", "POST / HTTP/1.1\r\n" + h + "Transfer-Encoding: chunked\r\nTransfer-Encoding: identity\r\n\r\n", 501},
		{"encodage inconnu", "POST / HTTP/1.1\r\n" + h + "Transfer-Encoding: gzip, chunked\r\n\r\n", 501},
		{"encodage déguisé", "POST / HTTP/1.1\r\n" + h + "Transfer-Encoding: \x0bchunked\r\n\r\n", 400},
		{"espace avant les deux-points", "POST / HTTP/1.1\r\n" + h + "Transfer-Encoding : chunked\r\n\r\n", 400},
		{"en-tête plié", "GET / HTTP/1.1\r\n" + h + "X-A: 1\r\n Content-Length: 5\r\n\r\n", 400},
		{"en-tête sans nom", "GET / HTTP/1.1\r\n" + h + ": 1\r\n\r\n", 400},
		{"en-tête sans deux-points", "GET / HTTP/1.1\r\n" + h + "X-A\r\n\r\n", 400},
		{"LF seul", "GET / HTTP/1.1\r\n" + h + "X-A: 1\nX-B: 2\r\n\r\n", 400},
		{"CR seul", "GET / HTTP/1.1\r\n" + h + "X-A: 1\rX-B: 2\r\n\r\n", 400},
		{"octet nul", "GET / HTTP/1.1\r\n" + h + "X-A: 1\x00\r\n\r\n", 400},
		{"octet DEL", "GET / HTTP/1.1\r\n" + h + "X-A: 1\x7f\r\n\r\n", 400},
		{"sans Host", "GET / HTTP/1.1\r\nX-A: 1\r\n\r\n", 400},
		{"deux Host", "GET / HTTP/1.1\r\n" + h + "host: b.test\r\n\r\n", 400},
		{"deux espaces", "GET  / HTTP/1.1\r\n" + h + "\r\n", 400},
		{"méthode mal écrite", "GE(T / HTTP/1.1\r\n" + h + "\r\n", 400},
		{"cible absolue", "GET http://b.test/ HTTP/1.1\r\n" + h + "\r\n", 400},
		{"cible avec dièse", "GET /a#b HTTP/1.1\r\n" + h + "\r\n", 400},
		{"cible non ASCII", "GET /é HTTP/1.1\r\n" + h + "\r\n", 400},
		{"étoile sans OPTIONS", "GET * HTTP/1.1\r\n" + h + "\r\n", 400},
		{"tunnel", "CONNECT b.test:443 HTTP/1.1\r\n" + h + "\r\n", 501},
		{"HTTP/1.0", "GET / HTTP/1.0\r\n" + h + "\r\n", 505},
		{"HTTP/2", "PRI * HTTP/2.0\r\n\r\n", 505},
		{"trop d'en-têtes", "GET / HTTP/1.1\r\n" + h + strings.Repeat("X-A: 1\r\n", maxEntetes) + "\r\n", 431},
		{"tête énorme", "GET / HTTP/1.1\r\n" + h + "X-A: " + strings.Repeat("a", TailleTete) + "\r\n\r\n", 431},
	}
	for _, c := range cas {
		_, err := LireRequete(lecteur(c.texte))
		var e *Erreur
		if !errors.As(err, &e) || e.Code != c.code {
			t.Errorf("%s : %v, voulu le code %d", c.nom, err, c.code)
		}
	}
	if _, err := LireRequete(lecteur("GET / HTTP/1.1\r\nHost: a")); err != io.ErrUnexpectedEOF {
		t.Errorf("tête coupée : %v", err)
	}
}

func TestRequeteAcceptee(t *testing.T) {
	r, err := LireRequete(lecteur("POST /a?b=%20 HTTP/1.1\r\nhost: \ta.test \r\nX-A: 1\r\nx-a: é\r\ncontent-length: 5\r\n\r\n"))
	if err != nil || r.Methode != "POST" || r.Cible != "/a?b=%20" || r.Hote != "a.test" || r.Corps != 5 ||
		strings.Join(r.Entetes.Valeurs("X-A"), "|") != "1|é" {
		t.Errorf("%+v, %v", r, err)
	}
	for texte, voulu := range map[string]int64{
		"GET / HTTP/1.1\r\nHost: a\r\n\r\n":                                0,
		"OPTIONS * HTTP/1.1\r\nHost: a\r\n\r\n":                            0,
		"POST / HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: Chunked\r\n\r\n": Morceaux,
	} {
		if r, err := LireRequete(lecteur(texte)); err != nil || r.Corps != voulu {
			t.Errorf("%q : %+v, %v", texte, r, err)
		}
	}
}

func TestReponses(t *testing.T) {
	refusees := map[string]string{
		"pas du HTTP":          "salut\r\n\r\n",
		"code à deux chiffres": "HTTP/1.1 20 OK\r\n\r\n",
		"code 099":             "HTTP/1.1 099 Non\r\n\r\n",
		"longueur et morceaux": "HTTP/1.1 200 OK\r\nContent-Length: 5\r\nTransfer-Encoding: chunked\r\n\r\n",
		"morceaux en 1.0":      "HTTP/1.0 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n",
		"101 non demandé":      "HTTP/1.1 101 Switching Protocols\r\n\r\n",
		"100 sans fin":         strings.Repeat("HTTP/1.1 100 Continue\r\n\r\n", maxInfos) + "HTTP/1.1 200 OK\r\n\r\n",
	}
	for nom, texte := range refusees {
		if r, err := LireReponse(lecteur(texte), "GET"); err == nil {
			t.Errorf("%s : acceptée, %+v", nom, r)
		}
	}
	acceptees := []struct {
		texte, methode string
		code           int
		corps          int64
		sansCorps      bool
	}{
		{"HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\n", "GET", 200, 5, false},
		{"HTTP/1.1 200\r\n\r\n", "GET", 200, JusquaFermeture, false},
		{"HTTP/1.0 404 Not Found\r\n\r\n", "GET", 404, JusquaFermeture, false},
		{"HTTP/1.1 103 Early Hints\r\nLink: x\r\n\r\nHTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n", "GET", 200, Morceaux, false},
		{"HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\n", "HEAD", 200, 5, true},
		{"HTTP/1.1 304 Not Modified\r\nContent-Length: 5\r\n\r\n", "GET", 304, 5, true},
		{"HTTP/1.1 204 No Content\r\n\r\n", "GET", 204, JusquaFermeture, true},
	}
	for _, c := range acceptees {
		r, err := LireReponse(lecteur(c.texte), c.methode)
		if err != nil || r.Code != c.code || r.Corps != c.corps || r.SansCorps != c.sansCorps {
			t.Errorf("%q : %+v, %v", c.texte, r, err)
		}
	}
}

func TestCorps(t *testing.T) {
	cas := []struct {
		nom, texte string
		n          int64
		voulu      string
		reste      string // ce qui doit rester à lire : la requête suivante
		mauvais    bool
	}{
		{"taille connue", "bonjourGET", 7, "bonjour", "GET", false},
		{"taille connue, coupé", "bon", 7, "bon", "", true},
		{"jusqu'à la fermeture", "bonjour", JusquaFermeture, "bonjour", "", false},
		{"morceaux", "3\r\nbon\r\n4;x=y\r\njour\r\n0\r\nX-Fin: 1\r\n\r\nGET", Morceaux, "bonjour", "GET", false},
		{"morceaux coupés", "3\r\nbon\r\n", Morceaux, "bon", "", true},
		{"morceau coupé", "5\r\nbon", Morceaux, "bon", "", true},
		{"taille signée", "+3\r\nbon\r\n0\r\n\r\n", Morceaux, "", "", true},
		{"taille en 0x", "0x3\r\nbon\r\n0\r\n\r\n", Morceaux, "", "", true},
		{"taille vide", "\r\n\r\n", Morceaux, "", "", true},
		{"taille trop grande", "8000000000000000\r\n", Morceaux, "", "", true},
		{"morceau plus long qu'annoncé", "3\r\nbonjour\r\n0\r\n\r\n", Morceaux, "bon", "", true},
		{"extension sans fin", "3;" + strings.Repeat("x", tailleLigneMorceau) + "\r\nbon\r\n0\r\n\r\n", Morceaux, "", "", true},
		{"LF seul après la taille", "3\nbon\r\n0\r\n\r\n", Morceaux, "", "", true},
	}
	for _, c := range cas {
		br := lecteur(c.texte)
		lu, err := io.ReadAll(Corps(br, c.n))
		if string(lu) != c.voulu || (err != nil) != c.mauvais {
			t.Errorf("%s : %q, %v", c.nom, lu, err)
		}
		if reste, _ := io.ReadAll(br); !c.mauvais && string(reste) != c.reste {
			t.Errorf("%s : reste %q", c.nom, reste)
		}
	}
}

// Toute requête acceptée, une fois réécrite, doit être comprise de la même façon par la bibliothèque de Go.
func FuzzRequete(f *testing.F) {
	f.Add([]byte("POST /a?b HTTP/1.1\r\nHost: a.test\r\nContent-Length: 5\r\nX-A: 1\r\n\r\nabcde"))
	f.Add([]byte("GET / HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n0\r\n\r\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := LireRequete(bufio.NewReader(bytes.NewReader(b)))
		if err != nil {
			return
		}
		var ecrit bytes.Buffer
		EcrireTete(&ecrit, r.Methode+" "+r.Cible+" HTTP/1.1", r.Entetes)
		g, err := http.ReadRequest(bufio.NewReader(&ecrit))
		if err != nil {
			// Go refuse aussi les « % » mal formés dans la cible. Ce n'est pas une différence de découpage.
			if strings.Contains(err.Error(), "invalid URL escape") {
				return
			}
			t.Fatalf("accepté ici, refusé par Go : %v\n%q", err, b)
		}
		if g.ContentLength != r.Corps || g.Host != r.Hote || g.Method != r.Methode || g.RequestURI != r.Cible {
			t.Fatalf("lu autrement par Go : %+v\n%+v", g, r)
		}
	})
}

// Un corps en morceaux accepté doit donner les mêmes octets que le lecteur de Go.
func FuzzMorceaux(f *testing.F) {
	f.Add([]byte("3\r\nbon\r\n4;x=y\r\njour\r\n0\r\nX-Fin: 1\r\n\r\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		ici, err := io.ReadAll(Corps(bufio.NewReader(bytes.NewReader(b)), Morceaux))
		if err != nil {
			return
		}
		go_, err := io.ReadAll(httputil.NewChunkedReader(bytes.NewReader(b)))
		if err != nil || !bytes.Equal(ici, go_) {
			t.Fatalf("%q ici, %q (%v) pour Go", ici, go_, err)
		}
	})
}
