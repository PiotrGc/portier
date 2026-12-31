// Le contrôle de santé : portier essaie chaque service à intervalles réguliers, sans attendre qu'un client tombe sur
// la panne. Utilisé par : Servir (relais.go), et Debout par la page de métriques.
//
// Il informe, il ne décide pas : une requête part toujours vers le service, même noté en panne. Sinon, un contrôle qui
// se trompe couperait un site qui marche.
package relais

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"net"
	"time"

	"github.com/PiotrGc/portier/internal/http1"
)

// tous appelle f pour chaque site et chacun de ses chemins.
func (r *Relais) tous(f func(site)) {
	for _, s := range r.sites {
		f(s)
		for _, c := range s.chemins {
			f(c.site)
		}
	}
}

// Debout dit, pour chaque site et chemin, si son dernier contrôle a réussi.
func (r *Relais) Debout() map[string]bool {
	etats := map[string]bool{}
	r.tous(func(s site) { etats[s.nom] = s.debout.Load() })
	return etats
}

// surveiller contrôle un service jusqu'à la fin de ctx, et note dans le journal des erreurs chaque changement.
func (r *Relais) surveiller(ctx context.Context, s site) {
	defer secours()
	for premier := true; ; premier = false {
		err := essayer(ctx, s, r.delais.connexion)
		if avant := s.debout.Swap(err == nil); err != nil && (avant || premier) {
			log.Printf("%q en panne : %v", s.nom, err)
		} else if err == nil && !avant && !premier {
			log.Printf("%q de nouveau debout", s.nom)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(r.delais.sante):
		}
	}
}

// essayer se connecte au service. Avec Sante, il demande aussi cette page, et attend un code 2xx ou 3xx : un programme
// bloqué accepte encore les connexions, mais ne répond plus. delai vaut pour la connexion, puis pour l'échange.
func essayer(ctx context.Context, s site, delai time.Duration) error {
	c, err := (&net.Dialer{Timeout: delai}).DialContext(ctx, "tcp", s.Vers)
	if err != nil || s.Sante == "" {
		if err == nil {
			c.Close()
		}
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(delai))
	if err := http1.EcrireTete(c, "GET "+s.Sante+" HTTP/1.1", http1.Entetes{{Nom: "Host", Valeur: s.Vers},
		{Nom: "User-Agent", Valeur: "portier-sante"}, {Nom: "Connection", Valeur: "close"}}); err != nil {
		return err
	}
	rep, err := http1.LireReponse(bufio.NewReader(c), "GET")
	if err == nil && (rep.Code < 200 || rep.Code > 399) {
		err = fmt.Errorf("%s répond %d", s.Sante, rep.Code)
	}
	return err
}
