// Le corps d'un message : trois façons d'en trouver la fin (taille connue, morceaux, fermeture), et l'écriture en
// morceaux. Utilisé par : internal/relais, qui recopie un corps d'une connexion à l'autre.
package http1

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// tailleLigneMorceau : une ligne de taille fait quelques octets. Le reste permet une petite extension, ignorée.
const tailleLigneMorceau = 256

// FinMorceaux est le dernier morceau, de taille zéro. Sans lui, celui qui lit sait que le corps a été coupé.
const FinMorceaux = "0\r\n\r\n"

// Corps rend un lecteur qui s'arrête (io.EOF) exactement à la fin du corps. n : une taille, Morceaux ou
// JusquaFermeture. Une connexion coupée trop tôt donne io.ErrUnexpectedEOF : jamais une fin normale.
func Corps(br *bufio.Reader, n int64) io.Reader {
	switch n {
	case Morceaux:
		return &morceaux{br: br}
	case JusquaFermeture:
		return br
	}
	return &fixe{br, n}
}

// fixe lit un corps de taille connue.
type fixe struct {
	br    *bufio.Reader
	reste int64
}

func (f *fixe) Read(p []byte) (int, error) {
	if f.reste == 0 {
		return 0, io.EOF
	}
	n, err := f.br.Read(p[:min(int64(len(p)), f.reste)])
	f.reste -= int64(n)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// morceaux lit un corps « chunked » (RFC 9112 §7.1) : une taille en hexadécimal, les octets, une fin de ligne, et
// ainsi de suite jusqu'à un morceau de taille zéro.
type morceaux struct {
	br       *bufio.Reader
	reste    int64 // octets encore à lire dans le morceau en cours
	commence bool  // un morceau a déjà été lu : sa fin de ligne reste à vérifier
	fini     bool
}

func (m *morceaux) Read(p []byte) (int, error) {
	if m.reste == 0 && !m.fini {
		if err := m.suivant(); err != nil {
			return 0, err
		}
	}
	if m.fini {
		return 0, io.EOF
	}
	n, err := m.br.Read(p[:min(int64(len(p)), m.reste)])
	m.reste -= int64(n)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// suivant lit la ligne de taille du morceau suivant. Au dernier, il lit aussi les en-têtes de fin (« trailers ») et
// les jette : ils arrivent après les contrôles, donc personne ne les a vérifiés.
func (m *morceaux) suivant() error {
	if m.commence {
		finDeLigne := 2 // CR LF, rien d'autre : un octet de plus dépasse le budget
		if _, err := lireLigne(m.br, &finDeLigne); err != nil {
			return erreurMorceau(err)
		}
	}
	m.commence = true
	budget := tailleLigneMorceau
	ligne, err := lireLigne(m.br, &budget)
	if err != nil {
		return erreurMorceau(err)
	}
	taille, _, _ := strings.Cut(ligne, ";") // après « ; », une extension : elle n'est pas transmise
	n, err := strconv.ParseUint(taille, 16, 63)
	if err != nil {
		return &Erreur{400, "taille de morceau invalide"}
	}
	m.reste = int64(n)
	if n == 0 {
		budget = TailleTete
		if _, err := lireEntetes(m.br, &budget); err != nil {
			return err
		}
		m.fini = true
	}
	return nil
}

// erreurMorceau garde une erreur du réseau telle quelle, et donne le code 400 à une ligne refusée.
func erreurMorceau(err error) error {
	if _, mauvais := err.(*Erreur); !mauvais {
		return err
	}
	return &Erreur{400, "morceau mal formé"}
}

// EcrivainMorceaux écrit chaque Write comme un morceau, aussitôt envoyé. Le dernier (FinMorceaux) s'écrit à part,
// seulement si tout s'est bien passé.
type EcrivainMorceaux struct{ W io.Writer }

func (e EcrivainMorceaux) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil // un morceau vide voudrait dire « fini »
	}
	b := fmt.Appendf(nil, "%x\r\n", len(p))
	b = append(append(b, p...), "\r\n"...)
	if _, err := e.W.Write(b); err != nil {
		return 0, err
	}
	return len(p), nil
}
