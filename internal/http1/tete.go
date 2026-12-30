// Package http1 lit et écrit HTTP/1.1 à la main : la tête d'un message (première ligne et en-têtes) ici, le corps
// dans corps.go.
// Utilisé par : internal/relais. Ne connaît ni les sites ni le réseau : on lui donne un flux d'octets.
//
// Règle du paquet : au moindre doute, refuser. Un proxy qui « répare » une requête mal écrite la comprend peut-être
// autrement que le service derrière lui, et c'est ce que cherche l'attaque dite de contrebande (request smuggling).
package http1

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const (
	// TailleTete borne la première ligne et tous les en-têtes réunis. Les navigateurs restent loin en dessous.
	TailleTete = 32 << 10
	maxEntetes = 100
	// maxInfos : nombre de réponses provisoires (1xx) qu'un service peut envoyer avant la vraie.
	maxInfos = 5
)

// Valeurs spéciales de la longueur d'un corps, quand elle n'est pas connue d'avance.
const (
	Morceaux        int64 = -1 // « Transfer-Encoding: chunked » : chaque morceau annonce sa taille
	JusquaFermeture int64 = -2 // réponse sans longueur : le corps finit quand le service ferme la connexion
)

// Erreur : un message refusé, avec le code HTTP à répondre. Raison est pour le journal, jamais pour le client.
type Erreur struct {
	Code   int
	Raison string
}

func (e *Erreur) Error() string { return e.Raison }

// Entete est une ligne « Nom: valeur ».
type Entete struct{ Nom, Valeur string }

// Entetes garde l'ordre et les répétitions : deux Set-Cookie sont deux cookies, les fusionner les casserait.
type Entetes []Entete

// Valeurs rend toutes les valeurs d'un en-tête, sans tenir compte des majuscules.
func (e Entetes) Valeurs(nom string) []string {
	var v []string
	for _, x := range e {
		if strings.EqualFold(x.Nom, nom) {
			v = append(v, x.Valeur)
		}
	}
	return v
}

// Requete est la tête d'une requête acceptée. Corps : taille en octets, ou Morceaux.
type Requete struct {
	Methode, Cible, Hote string
	Entetes              Entetes
	Corps                int64
}

// Reponse est la tête d'une réponse acceptée. SansCorps : rien ne suit, même si une longueur est annoncée
// (réponse à HEAD, codes 204 et 304).
type Reponse struct {
	Code      int
	Raison    string
	Entetes   Entetes
	Corps     int64
	SansCorps bool
}

// LireRequete lit la tête d'une requête et refuse tout ce qui est ambigu. Le corps reste à lire dans br.
// Rend une *Erreur si la requête est mauvaise, sinon l'erreur du réseau telle quelle. Avec une erreur, la requête rendue
// contient ce qui a pu être lu : bon pour le journal, jamais à transmettre.
func LireRequete(br *bufio.Reader) (Requete, error) {
	reste := TailleTete
	ligne, err := lireLigne(br, &reste)
	if err != nil {
		return Requete{}, err
	}
	// Exactement « MÉTHODE CIBLE VERSION », avec un seul espace à chaque fois.
	p := strings.Split(ligne, " ")
	if len(p) != 3 || !jeton(p[0]) {
		return Requete{}, &Erreur{400, "première ligne mal formée"}
	}
	// HTTP/1.0 est refusé aussi : ses règles sur la fin du corps sont différentes, donc une source d'ambiguïté.
	if p[2] != "HTTP/1.1" {
		return Requete{}, &Erreur{505, "version de HTTP non gérée"}
	}
	// CONNECT demande un tunnel vers une adresse choisie par le client : le contraire de ce que fait portier.
	if p[0] == "CONNECT" {
		return Requete{}, &Erreur{501, "CONNECT refusé"}
	}
	r := Requete{Methode: p[0], Cible: p[1]}
	if !cibleValide(p[0], p[1]) {
		return r, &Erreur{400, "cible mal formée"}
	}
	if r.Entetes, err = lireEntetes(br, &reste); err != nil {
		return r, err
	}
	// Deux Host : portier choisirait un site, et le service un autre.
	hotes := r.Entetes.Valeurs("Host")
	if len(hotes) != 1 {
		return r, &Erreur{400, "il faut exactement un en-tête Host"}
	}
	r.Hote = hotes[0]
	if r.Corps, err = longueur(r.Entetes); err != nil {
		return r, err
	}
	if r.Corps == JusquaFermeture {
		r.Corps = 0 // une requête sans longueur n'a pas de corps (RFC 9112 §6.3)
	}
	return r, nil
}

// LireReponse lit la tête de la réponse à une requête « methode ». Les réponses provisoires (1xx) sont sautées.
func LireReponse(br *bufio.Reader, methode string) (Reponse, error) {
	for range maxInfos {
		reste := TailleTete
		ligne, err := lireLigne(br, &reste)
		if err != nil {
			return Reponse{}, err
		}
		// « HTTP/1.1 404 Not Found » : la raison est facultative et peut contenir des espaces.
		version, suite, _ := strings.Cut(ligne, " ")
		chiffres, raison, _ := strings.Cut(suite, " ")
		code, err := strconv.ParseUint(chiffres, 10, 16)
		if version != "HTTP/1.1" && version != "HTTP/1.0" || err != nil || len(chiffres) != 3 || code < 100 {
			return Reponse{}, &Erreur{502, "première ligne de réponse mal formée"}
		}
		r := Reponse{Code: int(code), Raison: raison}
		if r.Entetes, err = lireEntetes(br, &reste); err != nil {
			return Reponse{}, err
		}
		if code < 200 {
			continue // même un 101 : portier n'a jamais demandé à changer de protocole, la suite sera donc refusée
		}
		if r.Corps, err = longueur(r.Entetes); err != nil {
			return Reponse{}, err
		}
		if version == "HTTP/1.0" && r.Corps == Morceaux {
			return Reponse{}, &Erreur{502, "morceaux en HTTP/1.0"}
		}
		r.SansCorps = methode == "HEAD" || code == 204 || code == 304
		return r, nil
	}
	return Reponse{}, &Erreur{502, "trop de réponses provisoires"}
}

// longueur dit où finit le corps, d'après les en-têtes. C'est ici que se joue la contrebande : si portier et le
// service ne voient pas la même fin, la suite du corps devient pour l'un d'eux une deuxième requête, cachée.
func longueur(e Entetes) (int64, error) {
	te, cl := e.Valeurs("Transfer-Encoding"), e.Valeurs("Content-Length")
	switch {
	case len(te) > 0 && len(cl) > 0:
		return 0, &Erreur{400, "Content-Length et Transfer-Encoding ensemble"}
	case len(te) > 1 || len(te) == 1 && !strings.EqualFold(te[0], "chunked"):
		return 0, &Erreur{501, "Transfer-Encoding non géré"}
	case len(te) == 1:
		return Morceaux, nil
	case len(cl) == 0:
		return JusquaFermeture, nil
	case len(cl) > 1:
		return 0, &Erreur{400, "plusieurs Content-Length"}
	}
	// ParseUint n'accepte que des chiffres : « +5 », « 5, 5 » ou « 0x5 » sont refusés. 63 bits : tient dans un int64.
	n, err := strconv.ParseUint(cl[0], 10, 63)
	if err != nil {
		return 0, &Erreur{400, "Content-Length invalide"}
	}
	return int64(n), nil
}

// lireEntetes lit jusqu'à la ligne vide. reste : octets encore permis, partagés avec la première ligne.
func lireEntetes(br *bufio.Reader, reste *int) (Entetes, error) {
	var e Entetes
	for {
		ligne, err := lireLigne(br, reste)
		if err != nil {
			return nil, err
		}
		if ligne == "" {
			return e, nil
		}
		if len(e) == maxEntetes {
			return nil, &Erreur{431, "trop d'en-têtes"}
		}
		// jeton refuse aussi « Content-Length : 5 » (espace avant les deux-points) et une ligne qui commence par un
		// espace (l'ancienne façon de couper un en-tête en deux). Deux pièges classiques de la contrebande.
		nom, valeur, ok := strings.Cut(ligne, ":")
		if !ok || !jeton(nom) {
			return nil, &Erreur{400, "en-tête mal formé"}
		}
		e = append(e, Entete{nom, strings.Trim(valeur, " \t")})
	}
}

// lireLigne lit une ligne finie par CR LF et la rend sans eux. Un LF seul, un CR seul ou un caractère de contrôle
// est refusé : certains programmes y voient une fin de ligne, d'autres non.
// S'arrête dès que *reste tombe à zéro : un client qui n'envoie jamais de fin de ligne ne remplit pas la mémoire.
func lireLigne(br *bufio.Reader, reste *int) (string, error) {
	var ligne []byte
	for {
		b, err := br.ReadByte()
		if err == io.EOF {
			return "", io.ErrUnexpectedEOF
		}
		if err != nil {
			return "", err
		}
		if *reste--; *reste < 0 {
			return "", &Erreur{431, "tête trop longue"}
		}
		apresCR := len(ligne) > 0 && ligne[len(ligne)-1] == '\r'
		switch {
		case b == '\n' && apresCR:
			return string(ligne[:len(ligne)-1]), nil
		case b == '\n' || apresCR || b < ' ' && b != '\t' && b != '\r' || b == 0x7f:
			return "", &Erreur{400, "fin de ligne ou caractère interdit"}
		}
		ligne = append(ligne, b)
	}
}

// cibleValide accepte « /chemin?question » en ASCII visible, et « * » pour OPTIONS. La forme « http://site/ » est
// refusée : elle nomme un deuxième hôte, qui peut contredire l'en-tête Host. « # » n'est jamais envoyé par un
// navigateur, et les serveurs ne le lisent pas tous pareil.
func cibleValide(methode, cible string) bool {
	if cible == "*" {
		return methode == "OPTIONS"
	}
	if !strings.HasPrefix(cible, "/") {
		return false
	}
	for _, c := range []byte(cible) {
		if c <= ' ' || c > '~' || c == '#' {
			return false
		}
	}
	return true
}

// jeton dit si s est un « token » de la RFC 9110 §5.6.2 : lettres, chiffres et quelques signes, au moins un.
func jeton(s string) bool {
	for _, c := range []byte(s) {
		lettre := c|0x20 >= 'a' && c|0x20 <= 'z' // |0x20 met une lettre ASCII en minuscule
		if !lettre && (c < '0' || c > '9') && strings.IndexByte("!#$%&'*+-.^_`|~", c) < 0 {
			return false
		}
	}
	return s != ""
}

// EcrireTete écrit la première ligne, les en-têtes et la ligne vide, en un seul envoi.
func EcrireTete(w io.Writer, premiere string, e Entetes) error {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\r\n", premiere)
	for _, x := range e {
		fmt.Fprintf(&b, "%s: %s\r\n", x.Nom, x.Valeur)
	}
	b.WriteString("\r\n")
	_, err := w.Write(b.Bytes())
	return err
}
