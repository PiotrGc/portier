// Le journal d'accès : une ligne JSON par requête, avec les mêmes clés que celui de Caddy. Sonde sait donc déjà le lire.
//
//	{"level":"info","ts":1766253600.25,"logger":"http.log.access.portier","msg":"handled request","request":{"remote_ip":"127.0.0.1","client_ip":"192.0.2.9","proto":"HTTP/1.1","method":"GET","host":"notes.localhost","uri":"/a?q=REDACTED","headers":{"User-Agent":["curl"]}},"status":200,"size":12,"duration":0.0012}
//
// Ce qui n'y est jamais : un cookie, un mot de passe, un jeton. Un seul en-tête est noté, User-Agent, au lieu d'une liste
// d'en-têtes à masquer qu'il faudrait tenir à jour. Utilisé par : main.go.
package main

import (
	"encoding/json/v2"
	"errors"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/PiotrGc/portier/internal/relais"
)

// ligneAcces : Sonde dépend de ces noms de clés (sonde/internal/caddy).
type ligneAcces struct {
	Niveau  string  `json:"level"`
	Heure   float64 `json:"ts"` // secondes depuis 1970, à la microseconde
	Logger  string  `json:"logger"`
	Message string  `json:"msg"`
	Requete struct {
		Connecte string              `json:"remote_ip"` // qui est branché sur portier
		Client   string              `json:"client_ip"` // le vrai client, si un voisin de confiance l'a donné
		Proto    string              `json:"proto"`
		Methode  string              `json:"method"`
		Hote     string              `json:"host"`
		Cible    string              `json:"uri"`
		Entetes  map[string][]string `json:"headers"`
	} `json:"request"`
	Code   int     `json:"status"`
	Taille int64   `json:"size"`     // octets du corps rendus au client
	Duree  float64 `json:"duration"` // secondes
}

// maxTexte borne chaque texte venu du client : une ligne reste courte, même si l'en-tête fait 30 Ko.
const maxTexte = 2048

// formater rend la ligne, avec sa fin de ligne. Le JSON échappe tout caractère spécial : une requête ne peut pas créer une
// fausse ligne.
func formater(a relais.Acces) ([]byte, error) {
	l := ligneAcces{Niveau: "info", Heure: float64(a.Debut.UnixMicro()) / 1e6, Logger: "http.log.access.portier",
		Message: "handled request", Code: a.Code, Taille: a.Taille, Duree: a.Duree.Seconds()}
	l.Requete.Connecte, l.Requete.Client = a.Connecte.String(), a.Client.String()
	l.Requete.Proto = "HTTP/1.1"
	l.Requete.Methode, l.Requete.Hote = court(a.Requete.Methode), court(a.Requete.Hote)
	l.Requete.Cible = court(masquer(a.Requete.Cible))
	l.Requete.Entetes = map[string][]string{}
	if v := a.Requete.Entetes.Valeurs("User-Agent"); len(v) > 0 {
		l.Requete.Entetes["User-Agent"] = []string{court(v[0])}
	}
	texte, err := json.Marshal(l)
	return append(texte, '\n'), err
}

// court coupe un texte trop long, et remplace les octets qui ne sont pas de l'UTF-8 : le JSON les refuserait.
func court(s string) string {
	return strings.ToValidUTF8(s[:min(len(s), maxTexte)], "\uFFFD")
}

// nomDeChamp : un nom de champ ordinaire. Plus long, ou avec d'autres signes, ce pourrait être un jeton.
var nomDeChamp = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,32}$`)

// masquer garde les noms de « ?nom=valeur » et cache toutes les valeurs : des services acceptent un jeton dans
// l'adresse (« ?auth=… »), et aucun nom ne le garantit. Un morceau qui n'est pas clairement un nom et sa valeur est caché
// en entier : « ?dG9rZW4= » est un jeton en base64, pas un nom sans valeur.
// Limite : un secret placé dans le chemin lui-même reste visible.
func masquer(cible string) string {
	chemin, question, avec := strings.Cut(cible, "?")
	if !avec {
		return cible
	}
	morceaux := strings.Split(question, "&")
	for i, m := range morceaux {
		nom, valeur, _ := strings.Cut(m, "=")
		switch {
		case nomDeChamp.MatchString(nom) && strings.Trim(valeur, "=") != "":
			morceaux[i] = nom + "=REDACTED"
		case m != "":
			morceaux[i] = "REDACTED"
		}
	}
	return chemin + "?" + strings.Join(morceaux, "&")
}

// maxJournal : taille à partir de laquelle le fichier est renommé en « .1 », qui remplace le précédent.
const maxJournal = 10 << 20

// journal écrit dans un fichier, deux fois max octets au plus sur le disque. Sonde sait suivre le renommage.
type journal struct {
	chemin  string
	max     int64
	perdues atomic.Int64 // lignes pas écrites (disque plein), pour /metrics

	mu     sync.Mutex // une ligne à la fois : les requêtes finissent en même temps
	f      *os.File   // nil après une erreur : rouvert à la ligne suivante
	taille int64
}

func ouvrirJournal(chemin string) (*journal, error) {
	j := &journal{chemin: chemin, max: maxJournal}
	return j, j.ouvrir()
}

// ouvrir reprend le fichier à la fin, ou le crée, lisible par son seul propriétaire. Si une panne a coupé la dernière
// ligne, elle est terminée ici : sinon la suivante s'y collerait, et les deux seraient perdues.
func (j *journal) ouvrir() error {
	f, err := os.OpenFile(j.chemin, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New(j.chemin + " : le journal doit être un vrai fichier, pour pouvoir être renommé")
	}
	if err != nil {
		f.Close()
		return err
	}
	j.f, j.taille = f, info.Size()
	var fin [1]byte
	if _, err := f.ReadAt(fin[:], j.taille-1); err == nil && fin[0] != '\n' {
		n, _ := f.Write([]byte{'\n'})
		j.taille += int64(n)
	}
	return nil
}

// noter écrit une requête. Une erreur ne gêne jamais le client : la ligne est comptée comme perdue.
func (j *journal) noter(a relais.Acces) {
	ligne, err := formater(a)
	j.mu.Lock()
	defer j.mu.Unlock()
	if err == nil {
		err = j.preparer(int64(len(ligne)))
	}
	if err == nil {
		var n int
		n, err = j.f.Write(ligne)
		j.taille += int64(n)
		if err != nil {
			j.f.Close()
			j.f = nil
		}
	}
	if err != nil {
		j.perdues.Add(1)
	}
}

// preparer rouvre le fichier si besoin, et le renomme s'il n'a plus la place pour n octets. Si le renommage échoue, rien
// n'est écrit : la taille reste bornée.
func (j *journal) preparer(n int64) error {
	if j.f == nil {
		if err := j.ouvrir(); err != nil {
			return err
		}
	}
	if j.taille+n <= j.max {
		return nil
	}
	j.f.Close()
	j.f = nil
	if err := os.Rename(j.chemin, j.chemin+".1"); err != nil {
		return err
	}
	return j.ouvrir()
}
