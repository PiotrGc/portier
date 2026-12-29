// portier : un reverse proxy écrit à la main, pour comprendre ce qui se passe entre un navigateur et un service.
// Ce fichier lit les options, ouvre le port et s'arrête proprement. Le travail est dans internal/relais.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/PiotrGc/portier/internal/relais"
)

// version est affichée par « portier -version ». Elle suit les versions du plan (V0.1 → 0.1.0).
const version = "0.0.0"

func main() {
	voir := flag.Bool("version", false, "affiche la version et quitte")
	ecouter := flag.String("ecouter", "127.0.0.1:8080", "`adresse` où attendre les clients, sur ce PC seulement")
	hote := flag.String("hote", "", "`nom` du site accepté (notes.localhost) ; tout autre nom est refusé")
	vers := flag.String("vers", "", "`adresse` du service qui répond (127.0.0.1:9000)")
	flag.Parse()
	if *voir {
		fmt.Println("portier", version)
		return
	}
	if err := lancer(*ecouter, *hote, *vers, flag.NArg()); err != nil {
		fmt.Fprintln(os.Stderr, "portier :", err)
		os.Exit(1)
	}
}

// lancer vérifie les options, puis sert jusqu'à Ctrl+C ou SIGTERM (« docker stop », systemd).
func lancer(ecouter, hote, vers string, enTrop int) error {
	if enTrop > 0 {
		return fmt.Errorf("argument en trop")
	}
	if hote == "" || hote != strings.ToLower(hote) || strings.ContainsAny(hote, ": /") {
		return fmt.Errorf("-hote : un nom en minuscules et sans port est nécessaire")
	}
	if _, port, err := net.SplitHostPort(vers); err != nil || port == "" {
		return fmt.Errorf("-vers : il faut une adresse et un port, comme 127.0.0.1:9000")
	}
	if err := local(ecouter); err != nil {
		return err
	}
	if vers == ecouter {
		return fmt.Errorf("-vers : portier s'appellerait lui-même sans fin")
	}
	ctx, fin := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer fin()
	l, err := net.Listen("tcp", ecouter)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "portier %s : http://%s vers %s\n", version, l.Addr(), vers)
	return relais.Nouveau(hote, vers).Servir(ctx, l)
}

// local refuse toute adresse d'écoute qui serait joignable depuis un autre appareil. Une IP est exigée : un nom
// comme « localhost » dépend du DNS et de /etc/hosts.
func local(ecouter string) error {
	a, err := netip.ParseAddrPort(ecouter)
	if err != nil || !a.Addr().IsLoopback() {
		return fmt.Errorf("-ecouter : seulement une adresse de ce PC, comme 127.0.0.1:8080")
	}
	return nil
}
