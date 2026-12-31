// portier : un reverse proxy écrit à la main, pour comprendre ce qui se passe entre un navigateur et un service.
// Ce fichier lit les options, ouvre le port et s'arrête proprement. La configuration est lue dans config.go, le
// travail est dans internal/relais, et ce qu'il raconte va dans journal.go et metriques.go.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/PiotrGc/portier/internal/relais"
)

// version est affichée par « portier -version ». Elle suit les versions du plan (V0.1 → 0.1.0).
const version = "0.4.0"

func main() {
	voir := flag.Bool("version", false, "affiche la version et quitte")
	config := flag.String("config", "portier.json", "`fichier` JSON qui décrit les sites")
	flag.Parse()
	if *voir {
		fmt.Println("portier", version)
		return
	}
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "portier : argument en trop : %q\n", flag.Arg(0))
		os.Exit(2)
	}
	if err := lancer(*config); err != nil {
		fmt.Fprintln(os.Stderr, "portier :", err)
		os.Exit(1)
	}
}

// lancer lit la configuration, puis sert jusqu'à Ctrl+C ou SIGTERM (« docker stop », systemd).
func lancer(chemin string) error {
	f, err := os.Open(chemin)
	if err != nil {
		return err
	}
	g, err := lireConfig(f)
	f.Close()
	if err != nil {
		return fmt.Errorf("%s : %w", chemin, err)
	}
	ctx, fin := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer fin()
	l, err := net.Listen("tcp", g.ecouter)
	if err != nil {
		return err
	}
	r := relais.Nouveau(g.sites, g.voisins)
	j := &journal{}
	if g.journal != "" {
		if j, err = ouvrirJournal(g.journal); err != nil {
			return err
		}
	}
	m := nouvellesMetriques(g.sites, j.perdues.Load, r.Debout)
	r.Noter = func(a relais.Acces) {
		m.compter(a)
		if g.journal != "" {
			j.noter(a)
		}
	}
	if g.metriques != "" {
		page, err := net.Listen("tcp", g.metriques)
		if err != nil {
			return err
		}
		s := m.serveur()
		defer s.Close()
		go s.Serve(page)
	}
	fmt.Fprintf(os.Stderr, "portier %s : écoute sur %s, %d site(s)\n", version, l.Addr(), len(g.sites))
	return r.Servir(ctx, l)
}
