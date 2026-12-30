// Tests du choix du service : par nom et port, par chemin, et ce qui est retiré avant de transmettre.
package relais

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"testing"

	"github.com/PiotrGc/portier/internal/http1"
)

// Chaque chemin piégé a deux lectures possibles : portier doit le refuser, pas choisir l'une des deux.
func TestCheminsAmbigus(t *testing.T) {
	t.Parallel()
	for _, c := range []string{
		"/grafana/../", "/grafana/..", "/..", "/./grafana/", "/grafana/.", "/grafana/%2e%2e/", "/grafana/.%2E/x", "/%2e/",
		"//grafana/", "/grafana//x", "/grafana%2fx", "/grafana%2F..%2Fx", "/x%2f%2fy", `/grafana/..\x`, "/grafana/%5c..", "/a%5Cb",
		"/grafana/%252e%252e/", "/a%252fb", "/a%255cb", "/grafana/..;/x", "/grafana/%2e%2e;a=b/", "/a%00", "/a%0d%0ab", "/a%7f",
		"/a%zz", "/a%", "/a%2",
	} {
		if lu, err := cheminSur(c); err == nil {
			t.Errorf("%s accepté, lu %q", c, lu)
		}
	}
	for c, voulu := range map[string]string{
		"/": "/", "/grafana/": "/grafana/", "/%67rafana/": "/grafana/", "/a%20b/%C3%A9": "/a b/é", "/...": "/...",
		"/.config": "/.config", "/a..b/": "/a..b/", "/100%25": "/100%", "/a;b": "/a;b",
	} {
		if lu, err := cheminSur(c); err != nil || lu != voulu {
			t.Errorf("%s : %q, %v", c, lu, err)
		}
	}
}

// Tout le trajet : le bon service reçoit la cible telle quelle, et un chemin refusé n'atteint personne.
func TestChoixParChemin(t *testing.T) {
	t.Parallel()
	service := func(nom string) Site {
		adresse, _ := serviceBrut(t, func(c net.Conn, br *bufio.Reader) {
			r, _ := http1.LireRequete(br)
			corps := nom + " " + r.Cible
			fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(corps), corps)
		})
		return devant(adresse)
	}
	racine := service("racine")
	racine.Chemins = map[string]Site{"/g/": service("g"), "/g/api/": service("api")}
	simple := service("simple")
	portier := demarrerSites(t, map[string]Site{"a.test": racine, "a.test:8443": simple})
	for _, c := range []struct{ hote, cible, voulu string }{
		{"a.test", "/", "racine /"},
		{"a.test", "/g/x?y=/../", "g /g/x?y=/../"}, // les pièges ne comptent que dans le chemin
		{"a.test", "/%67/x", "g /%67/x"},
		{"a.test", "/g/api/1", "api /g/api/1"},
		{"a.test", "/gx", "racine /gx"},
		{"a.test", "/G/", "racine /G/"},
		{"a.test", "/x/../g/", "400 Bad Request\n"},
		{"a.test:8443", "/g/../x", "simple /g/../x"}, // un seul service : rien à confondre
		{"A.test:8443", "/g/", "simple /g/"},
		{"a.test:443", "/g/", "g /g/"},
	} {
		lu := brut(t, portier, "GET "+c.cible+" HTTP/1.1\r\nHost: "+c.hote+"\r\nConnection: close\r\n\r\n")
		if _, corps, _ := strings.Cut(lu, "\r\n\r\n"); corps != c.voulu {
			t.Errorf("%s%s : %q, voulu %q", c.hote, c.cible, corps, c.voulu)
		}
	}
	for cible, voulu := range map[string]string{"/g": "/g/", "/g?a=b": "/g/?a=b", "/g?": "/g/?"} {
		lu := brut(t, portier, "GET "+cible+" HTTP/1.1\r\nHost: a.test\r\n\r\n")
		if !strings.HasPrefix(lu, "HTTP/1.1 307 Temporary Redirect\r\n") || !strings.Contains(lu, "\r\nLocation: "+voulu+"\r\n") {
			t.Errorf("%s : %q", cible, lu)
		}
	}
}

// Le cookie d'un autre site et le mot de passe du navigateur s'arrêtent à portier ; le reste passe.
func TestCookiesEtMotDePasse(t *testing.T) {
	t.Parallel()
	s := Site{SansCookies: []string{"__Host-session"}, SansBasic: true}
	for _, c := range []struct{ nom, valeur, voulu string }{
		{"Cookie", "__Host-session=x", "-"},
		{"Cookie", "a=1; __Host-session=x; b=2", "a=1; b=2"},
		{"cookie", "__Host-session=x;a=1", "a=1"},
		{"Cookie", "a=1;\t__Host-session =x", "a=1"},
		{"Cookie", "__Host-session=x; __Host-session=y", "-"},
		{"Cookie", "__Host-session2=x; a=__Host-session", "__Host-session2=x; a=__Host-session"},
		{"Authorization", "Basic YTpi", "-"},
		{"authorization", "bAsIc YTpi", "-"},
		{"Authorization", "Bearer abc", "Bearer abc"},
	} {
		req := http1.Requete{Hote: "a.test", Entetes: http1.Entetes{{Nom: c.nom, Valeur: c.valeur}}}
		recu := "-"
		if v := versService(req, s, netip.Addr{}, "http").Valeurs(c.nom); len(v) > 0 {
			recu = v[0]
		}
		if recu != c.voulu {
			t.Errorf("%s: %s : transmis %q, voulu %q", c.nom, c.valeur, recu, c.voulu)
		}
		if v := versService(req, Site{}, netip.Addr{}, "http").Valeurs(c.nom); len(v) != 1 || v[0] != c.valeur {
			t.Errorf("%s: %s : changé sans règle, %q", c.nom, c.valeur, v)
		}
	}
}

// L'adresse donnée par X-Forwarded-For n'est crue que si elle vient d'un voisin, et seulement la dernière.
func TestOrigine(t *testing.T) {
	t.Parallel()
	voisin, autre := netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("127.0.0.2")
	r := Nouveau(nil, []netip.Prefix{netip.PrefixFrom(voisin, 32)})
	for _, c := range []struct {
		connecte netip.Addr
		xff      []string
		proto    string
		voulu    string
	}{
		{autre, []string{"192.0.2.9"}, "https", "127.0.0.2 http"},
		{voisin, []string{"192.0.2.9"}, "https", "192.0.2.9 https"},
		{voisin, []string{"6.6.6.6, 192.0.2.9"}, "http", "192.0.2.9 http"},
		{voisin, []string{"6.6.6.6", "192.0.2.9"}, "", "192.0.2.9 http"},
		{voisin, []string{"6.6.6.6, "}, "", "127.0.0.1 http"},
		{voisin, []string{"6.6.6.6, inconnu"}, "gopher", "127.0.0.1 http"},
		{voisin, []string{"192.0.2.9:80"}, "", "127.0.0.1 http"},
		{voisin, []string{"fe80::1%eth0"}, "", "127.0.0.1 http"},
		{voisin, []string{"::ffff:192.0.2.9"}, "", "192.0.2.9 http"},
		{voisin, []string{"2001:db8::1"}, "", "2001:db8::1 http"},
		{voisin, nil, "", "127.0.0.1 http"},
	} {
		var e http1.Entetes
		for _, v := range c.xff {
			e = append(e, http1.Entete{Nom: "x-forwarded-for", Valeur: v})
		}
		if c.proto != "" {
			e = append(e, http1.Entete{Nom: "X-Forwarded-Proto", Valeur: c.proto})
		}
		if ip, proto := r.origine(c.connecte, e); ip.String()+" "+proto != c.voulu {
			t.Errorf("%+v : %v %s", c, ip, proto)
		}
	}
}

// Sur une vraie connexion : le service reçoit l'adresse donnée par le voisin, une seule fois.
func TestVoisinDeBoutEnBout(t *testing.T) {
	t.Parallel()
	recu := make(chan http1.Entetes, 1)
	service, _ := serviceBrut(t, func(c net.Conn, br *bufio.Reader) {
		r, _ := http1.LireRequete(br)
		recu <- r.Entetes
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	})
	portier := demarrer(t, service, func(r *Relais) { r.voisins = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")} })
	brut(t, portier, "GET / HTTP/1.1\r\nHost: "+hote+"\r\nConnection: close\r\nX-Forwarded-For: 6.6.6.6, 192.0.2.9\r\nX-Forwarded-Proto: https\r\n\r\n")
	e := <-recu
	if fmt.Sprint(e.Valeurs("X-Forwarded-For"), e.Valeurs("X-Forwarded-Proto")) != "[192.0.2.9] [https]" {
		t.Errorf("%v", e)
	}
}

// Un chemin accepté ne doit plus rien avoir à simplifier : path.Clean le laisse tel quel, et Go le décode pareil.
func FuzzChemin(f *testing.F) {
	f.Add("/grafana/%2e%2e/x;y")
	f.Add("/a%20b/")
	f.Fuzz(func(t *testing.T, brut string) {
		lu, err := cheminSur(brut)
		if err != nil || !strings.HasPrefix(brut, "/") {
			return // une cible commence toujours par « / » : vérifié avant, dans http1
		}
		propre := path.Clean(lu)
		if propre != "/" && strings.HasSuffix(lu, "/") {
			propre += "/" // Clean retire la barre finale, qui ne prête pas à confusion
		}
		if propre != lu {
			t.Errorf("%q accepté, mais se simplifie en %q", lu, propre)
		}
		if u, err := url.ParseRequestURI(brut); err == nil && !strings.Contains(brut, "?") && u.Path != lu {
			t.Errorf("%q : %q ici, %q pour Go", brut, lu, u.Path)
		}
	})
}
