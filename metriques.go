// La page /metrics, au format texte de Prometheus, écrite à la main comme dans racine. Les étiquettes viennent de la
// configuration (noms des sites), jamais d'une requête : un client ne peut pas créer des séries sans fin.
// Utilisé par : main.go, sur un port à part. Seule cette page utilise net/http ; le relais n'y touche pas.
//
// Le format (version 0.0.4) : https://prometheus.io/docs/instrumenting/exposition_formats/
package main

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/PiotrGc/portier/internal/relais"
)

// bornes des durées, en secondes. Une notification en direct dure des minutes : elle finit dans la dernière.
var bornes = [...]float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}

// aucunSite : les requêtes refusées avant de savoir à quel site elles s'adressent.
const aucunSite = "aucun"

// compteur : ce qu'un site a reçu depuis le démarrage.
type compteur struct {
	codes   [6]int               // par centaine : codes[2] compte les 2xx
	paniers [len(bornes) + 1]int // par durée ; le dernier : plus de 10 s
	somme   float64
	octets  int64
}

type metriques struct {
	mu      sync.Mutex
	sites   map[string]*compteur
	perdues func() int64
	debout  func() map[string]bool
}

// nouvellesMetriques crée tous les compteurs à 0 : Prometheus mesure une hausse, et un compteur qui apparaîtrait
// directement à 1 n'en montrerait aucune.
func nouvellesMetriques(sites map[string]relais.Site, perdues func() int64, debout func() map[string]bool) *metriques {
	m := &metriques{sites: map[string]*compteur{"": {}}, perdues: perdues, debout: debout}
	for nom, s := range sites {
		m.sites[nom] = &compteur{}
		for debut := range s.Chemins {
			m.sites[nom+debut] = &compteur{}
		}
	}
	return m
}

// compter ajoute une requête finie.
func (m *metriques) compter(a relais.Acces) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.sites[a.Site]
	c.codes[min(a.Code/100, 5)]++ // un service peut inventer un code 700 : compté avec les erreurs
	panier := 0
	for panier < len(bornes) && a.Duree.Seconds() > bornes[panier] {
		panier++
	}
	c.paniers[panier]++
	c.somme += a.Duree.Seconds()
	c.octets += a.Taille
}

// ecrire écrit la page, les sites dans l'ordre alphabétique.
func (m *metriques) ecrire(w io.Writer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entete := func(nom, sorte, aide string) { fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", nom, aide, nom, sorte) }
	// chaque appelle f pour chaque site, avec son étiquette.
	chaque := func(f func(nom string, c *compteur)) {
		for _, nom := range slices.Sorted(maps.Keys(m.sites)) {
			c := m.sites[nom]
			if nom == "" {
				nom = aucunSite
			}
			f(nom, c)
		}
	}

	entete("portier_info", "gauge", "La version de portier, toujours à 1.")
	fmt.Fprintf(w, "portier_info{version=%q} 1\n", version)

	entete("portier_requetes_total", "counter", "Requêtes finies, par site et par famille de codes.")
	chaque(func(nom string, c *compteur) {
		for centaine := 2; centaine <= 5; centaine++ {
			fmt.Fprintf(w, "portier_requetes_total{site=%q,code=\"%dxx\"} %d\n", nom, centaine, c.codes[centaine])
		}
	})

	entete("portier_octets_total", "counter", "Octets de corps rendus aux clients.")
	chaque(func(nom string, c *compteur) { fmt.Fprintf(w, "portier_octets_total{site=%q} %d\n", nom, c.octets) })

	entete("portier_requete_seconds", "histogram", "Durée d'une requête, du premier octet reçu au dernier rendu.")
	chaque(func(nom string, c *compteur) {
		cumul := 0 // un panier compte aussi tous les plus rapides : c'est la règle de Prometheus
		for i, borne := range bornes {
			cumul += c.paniers[i]
			fmt.Fprintf(w, "portier_requete_seconds_bucket{site=%q,le=\"%g\"} %d\n", nom, borne, cumul)
		}
		cumul += c.paniers[len(bornes)]
		fmt.Fprintf(w, "portier_requete_seconds_bucket{site=%q,le=\"+Inf\"} %d\n", nom, cumul)
		fmt.Fprintf(w, "portier_requete_seconds_sum{site=%q} %g\nportier_requete_seconds_count{site=%q} %d\n", nom, c.somme, nom, cumul)
	})

	entete("portier_service_debout", "gauge", "1 si le dernier contrôle de santé du service a réussi.")
	etats := m.debout()
	for _, nom := range slices.Sorted(maps.Keys(etats)) {
		debout := 0
		if etats[nom] {
			debout = 1
		}
		fmt.Fprintf(w, "portier_service_debout{site=%q} %d\n", nom, debout)
	}

	entete("portier_journal_lignes_perdues_total", "counter", "Lignes du journal pas écrites (disque plein, par exemple).")
	fmt.Fprintf(w, "portier_journal_lignes_perdues_total %d\n", m.perdues())
}

// serveur rend le serveur de la page. Délais courts et en-têtes bornés : un client lent ne garde rien.
func (m *metriques) serveur() *http.Server {
	routes := http.NewServeMux()
	routes.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		var page bytes.Buffer // préparée en mémoire : un client lent ne retient pas le verrou
		m.ecrire(&page)
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Write(page.Bytes()) // nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter -- du texte brut (text/plain), sans rien qui vienne d'une requête
	})
	return &http.Server{Handler: routes, ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second,
		IdleTimeout: time.Minute, MaxHeaderBytes: 8 << 10}
}
