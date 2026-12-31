// Le choix du service : d'après le nom demandé, puis d'après le début du chemin (« /grafana/ »).
// Utilisé par : relais.go, avant de contacter qui que ce soit. Fonctions pures, sans réseau.
//
// Le piège : portier choisit d'après un chemin, puis le service relit ce chemin à sa façon. Si l'un des deux
// simplifie « /grafana/../ » et pas l'autre, ils ne parlent plus de la même page. Un chemin qui peut se lire de deux
// façons est donc refusé, jamais « nettoyé ».
package relais

import (
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
)

// site ajoute à Site le compteur de ses requêtes en cours, et ses chemins du plus long au plus court.
type site struct {
	Site
	nom     string // « notes.localhost » ou « notes.localhost/grafana/ », pour les métriques
	places  chan struct{}
	debout  *atomic.Bool // résultat du dernier contrôle de santé ; un pointeur, car site est copié
	chemins []chemin
}

type chemin struct {
	debut string // « /grafana/ »
	site  site
}

func nouveauSite(nom string, s Site) site {
	n := site{Site: s, nom: nom, places: make(chan struct{}, s.Simultanees), debout: new(atomic.Bool)}
	for debut, sous := range s.Chemins {
		n.chemins = append(n.chemins, chemin{debut, nouveauSite(nom+debut, sous)})
	}
	// Le plus long d'abord : « /a/b/ » doit être essayé avant « /a/ ».
	slices.SortFunc(n.chemins, func(a, b chemin) int { return len(b.debut) - len(a.debut) })
	return n
}

// trouver cherche le site de l'en-tête Host : d'abord « nom:port », puis « nom » seul. Le port compte parce que
// Tailscale donne le même nom à plusieurs sites. Un port qui n'en est pas un est refusé : l'en-tête est transmis tel
// quel, donc « notes.localhost:80@autre » ne doit pas passer pour « notes.localhost ».
func (r *Relais) trouver(hote string) (site, bool) {
	hote = strings.ToLower(hote)
	nom, port, avecPort := strings.Cut(hote, ":")
	if _, err := strconv.ParseUint(port, 10, 16); avecPort && err != nil {
		return site{}, false
	}
	if s, ok := r.sites[hote]; ok {
		return s, true
	}
	s, ok := r.sites[nom]
	return s, ok
}

// choisir rend le service de cette cible. ailleurs n'est pas vide s'il faut plutôt renvoyer le client : « /grafana »
// sans barre finale mène à « /grafana/ », sinon les liens de la page seraient faux.
func (s site) choisir(cible string) (choix site, ailleurs string, err error) {
	if len(s.chemins) == 0 {
		return s, "", nil // un seul service : rien à choisir, donc rien à confondre
	}
	brut, question, avecQuestion := strings.Cut(cible, "?")
	lu, err := cheminSur(brut)
	if err != nil {
		return site{}, "", err
	}
	for _, c := range s.chemins {
		if strings.HasPrefix(lu, c.debut) {
			return c.site, "", nil
		}
		if lu+"/" == c.debut {
			if avecQuestion {
				question = "?" + question
			}
			return site{}, c.debut + question, nil
		}
	}
	return s, "", nil
}

// cheminSur décode les « %xx » d'un chemin et refuse ce qui a deux lectures. Rend le chemin décodé, qui sert à
// choisir : « /%67rafana/ » est « /grafana/ » pour le service, donc aussi pour portier.
func cheminSur(brut string) (string, error) {
	double := errors.New("chemin ambigu")
	lu, err := url.PathUnescape(brut)
	if err != nil {
		return "", double
	}
	// Une barre cachée (%2f) sépare deux dossiers pour certains services, pas pour d'autres. Windows et quelques
	// bibliothèques prennent « \ » pour « / ».
	if strings.Contains(strings.ToLower(brut), "%2f") || strings.Contains(lu, `\`) || strings.Contains(lu, "//") {
		return "", double
	}
	// Encore du « %2e » après un décodage : un service qui décode deux fois y verrait un point.
	deuxFois := strings.ToLower(lu)
	for _, x := range []string{"%2e", "%2f", "%5c"} {
		if strings.Contains(deuxFois, x) {
			return "", double
		}
	}
	for partie := range strings.SplitSeq(lu, "/") {
		// « ..;x » : des serveurs Java jettent ce qui suit le « ; » et lisent « .. ».
		partie, _, _ = strings.Cut(partie, ";")
		if partie == "." || partie == ".." {
			return "", double
		}
	}
	for _, c := range []byte(lu) {
		if c < ' ' || c == 0x7f {
			return "", double
		}
	}
	return lu, nil
}
