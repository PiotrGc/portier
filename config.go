// La configuration : un fichier JSON qui dit où écouter, et quel service répond pour chaque nom de site.
// Utilisé par : main.go, au démarrage seulement. Tout est vérifié ici : une erreur arrête portier avant qu'il ouvre
// son port, avec le nom de la clé à corriger. Exemple : exemples/portier.json.
package main

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"time"

	"github.com/PiotrGc/portier/internal/relais"
)

// fichier et siteJSON : la forme exacte du JSON. Une valeur absente vaut zéro, donc la valeur normale.
type fichier struct {
	Ecouter     string              `json:"ecouter"`
	ReseauPrive bool                `json:"reseau_prive"`
	Voisins     []string            `json:"voisins"`
	Journal     string              `json:"journal"`
	Metriques   string              `json:"metriques"`
	Sites       map[string]siteJSON `json:"sites"`
}

type siteJSON struct {
	Vers           string              `json:"vers"`
	CorpsMaxKo     int                 `json:"corps_max_ko"`
	SimultaneesMax int                 `json:"simultanees_max"`
	AttenteS       int                 `json:"attente_s"`
	SilenceS       int                 `json:"silence_s"`
	Sante          string              `json:"sante"`
	SansCookies    []string            `json:"sans_cookies"`
	SansBasic      bool                `json:"sans_basic"`
	Chemins        map[string]siteJSON `json:"chemins"`
}

// reglages : la configuration vérifiée, prête à servir.
type reglages struct {
	ecouter   string
	journal   string // fichier du journal d'accès ; vide : pas de journal
	metriques string // adresse de la page /metrics ; vide : pas de page
	voisins   []netip.Prefix
	sites     map[string]relais.Site
}

var (
	// nomDeSite accepte « notes.localhost », « nas » et « nas:8443 » ; refuse « Notes » (majuscule), « nas:http »,
	// « -a » et « a..b ». portier compare en minuscules : un nom avec une majuscule ne correspondrait jamais.
	nomDeSite = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*(:[1-9][0-9]{0,4})?$`)
	// debutDeChemin accepte « /grafana/ » et « /a/b-c/ » ; refuse « /grafana » (il prendrait aussi « /grafanax »),
	// « / » (c'est le site lui-même), « //a/ » et « /../ ».
	debutDeChemin = regexp.MustCompile(`^/([A-Za-z0-9_-]+/)+$`)
	pageDeSante   = regexp.MustCompile(`^/[A-Za-z0-9_./-]*$`)
	nomDeCookie   = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// lireConfig lit et vérifie la configuration.
func lireConfig(r io.Reader) (reglages, error) {
	var f fichier
	// La version 2 du lecteur JSON de Go refuse les clés en double et le texte après la fin. RejectUnknownMembers
	// refuse aussi une clé inconnue : une limite mal orthographiée serait ignorée sans rien dire.
	if err := json.UnmarshalRead(r, &f, json.RejectUnknownMembers(true)); err != nil {
		return reglages{}, err
	}
	if !ecouteSure(f.Ecouter, f.ReseauPrive) {
		return reglages{}, fmt.Errorf("ecouter : une adresse de ce PC, comme 127.0.0.1:8080, ou privée avec reseau_prive ; jamais partout")
	}
	if f.Metriques != "" && (!ecouteSure(f.Metriques, f.ReseauPrive) || f.Metriques == f.Ecouter) {
		return reglages{}, fmt.Errorf("metriques : une autre adresse, avec les mêmes règles que ecouter, comme 127.0.0.1:9180")
	}
	if len(f.Sites) == 0 {
		return reglages{}, fmt.Errorf("sites : il en faut au moins un")
	}
	g := reglages{ecouter: f.Ecouter, journal: f.Journal, metriques: f.Metriques, sites: map[string]relais.Site{}}
	for _, v := range f.Voisins {
		// Des adresses exactes, pas de plage : portier n'écoute que sur ce PC, un voisin est donc un programme précis.
		a, err := netip.ParseAddr(v)
		if err != nil || a.Zone() != "" {
			return reglages{}, fmt.Errorf("voisins : %q n'est pas une adresse IP", v)
		}
		g.voisins = append(g.voisins, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
	}
	for nom, s := range f.Sites {
		if !nomDeSite.MatchString(nom) {
			return reglages{}, fmt.Errorf("sites : %q n'est pas un nom en minuscules, avec un port ou sans", nom)
		}
		site, err := lireSite(nom, s, f.Ecouter)
		if err != nil {
			return reglages{}, err
		}
		g.sites[nom] = site
	}
	return g, nil
}

// ecouteSure dit si portier peut écouter sur cette adresse : ce PC, ou une IP privée si prive est vrai. Dans un conteneur,
// 127.0.0.1 n'est joignable que de l'intérieur : il faut l'IP fixe du conteneur. Jamais 0.0.0.0, qui ouvrirait à tous les
// réseaux du conteneur à la fois. Une IP est exigée, jamais un nom : il dépendrait du DNS.
func ecouteSure(adresse string, prive bool) bool {
	a, err := netip.ParseAddrPort(adresse)
	if err != nil {
		return false
	}
	ip := a.Addr().Unmap()
	return ip.IsLoopback() || prive && ip.IsPrivate()
}

// lireSite vérifie un site, ou un chemin d'un site (nom vaut alors « site/chemin/ », pour le message d'erreur).
func lireSite(nom string, s siteJSON, ecouter string) (relais.Site, error) {
	hote, port, err := net.SplitHostPort(s.Vers)
	if n, errPort := strconv.ParseUint(port, 10, 16); err != nil || errPort != nil || n == 0 || hote == "" {
		return relais.Site{}, fmt.Errorf("%s, vers : il faut une adresse et un port, comme 127.0.0.1:9000", nom)
	}
	if s.Vers == ecouter {
		return relais.Site{}, fmt.Errorf("%s, vers : portier s'appellerait lui-même sans fin", nom)
	}
	// Chaque nombre : la valeur normale s'il est absent, et un maximum, pour qu'une faute de frappe ne retire pas la
	// limite.
	for _, x := range []struct {
		cle          string
		valeur       *int
		normale, max int
	}{
		{"corps_max_ko", &s.CorpsMaxKo, 10 << 10, 1 << 20}, // 10 Mo, au plus 1 Go
		{"simultanees_max", &s.SimultaneesMax, 64, 128},    // au plus la moitié des 256 clients : il en reste aux autres
		{"attente_s", &s.AttenteS, 30, 3600},               // avant le début de la réponse
		{"silence_s", &s.SilenceS, 60, 24 * 3600},          // au milieu de la réponse
	} {
		if *x.valeur == 0 {
			*x.valeur = x.normale
		}
		if *x.valeur < 0 || *x.valeur > x.max {
			return relais.Site{}, fmt.Errorf("%s, %s : entre 1 et %d", nom, x.cle, x.max)
		}
	}
	if s.Sante != "" && !pageDeSante.MatchString(s.Sante) {
		return relais.Site{}, fmt.Errorf("%s, sante : un chemin simple, comme /api/health", nom)
	}
	for _, c := range s.SansCookies {
		if !nomDeCookie.MatchString(c) {
			return relais.Site{}, fmt.Errorf("%s, sans_cookies : %q n'est pas un nom de cookie", nom, c)
		}
	}
	site := relais.Site{
		Vers: s.Vers, CorpsMax: int64(s.CorpsMaxKo) << 10, Simultanees: s.SimultaneesMax,
		Attente: time.Duration(s.AttenteS) * time.Second, Silence: time.Duration(s.SilenceS) * time.Second,
		Sante: s.Sante, SansCookies: s.SansCookies, SansBasic: s.SansBasic,
	}
	for debut, sous := range s.Chemins {
		if !debutDeChemin.MatchString(debut) {
			return relais.Site{}, fmt.Errorf("%s, chemins : %q doit commencer et finir par une barre, comme /grafana/", nom, debut)
		}
		if len(sous.Chemins) > 0 {
			return relais.Site{}, fmt.Errorf("%s%s, chemins : un seul niveau", nom, debut)
		}
		// Un secret retiré pour le site l'est aussi pour ses chemins : l'oublier sur l'un d'eux serait une fuite.
		// Le reste ne s'hérite pas : un autre service a d'autres limites.
		sous.SansCookies = append(sous.SansCookies, s.SansCookies...)
		sous.SansBasic = sous.SansBasic || s.SansBasic
		if site.Chemins == nil {
			site.Chemins = map[string]relais.Site{}
		}
		if site.Chemins[debut], err = lireSite(nom+debut, sous, ecouter); err != nil {
			return relais.Site{}, err
		}
	}
	return site, nil
}
