// Les en-têtes : ce que portier retire, et ce qu'il ajoute. Fonctions pures, sans réseau.
// Utilisé par : relais.go, pour la requête (vers le service) et pour la réponse (vers le client).
package relais

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/PiotrGc/portier/internal/http1"
)

// parSaut : les en-têtes « hop-by-hop » (RFC 9110 §7.6.1). Ils parlent d'UNE connexion, pas du message : celle du
// client avec portier n'est pas celle de portier avec le service. Content-Length est dans la liste parce que portier
// le réécrit lui-même, d'après la longueur qu'il a vraiment comprise.
var parSaut = map[string]bool{
	"connection": true, "keep-alive": true, "proxy-connection": true, "proxy-authenticate": true,
	"proxy-authorization": true, "te": true, "trailer": true, "transfer-encoding": true, "upgrade": true,
	"content-length": true,
}

// cle : un nom d'en-tête pour le comparer. « X_Forwarded_For » devient « x-forwarded-for » : beaucoup de services
// (CGI, Python WSGI) confondent les deux écritures, donc un client pourrait passer un faux en-tête avec des « _ ».
func cle(nom string) string {
	return strings.ReplaceAll(strings.ToLower(nom), "_", "-")
}

// nettoyer rend une copie sans les en-têtes de saut, ni ceux que l'en-tête Connection désigne comme tels.
func nettoyer(e http1.Entetes) http1.Entetes {
	retirer := maps.Clone(parSaut)
	for _, nom := range options(e) {
		retirer[nom] = true
	}
	return slices.DeleteFunc(slices.Clone(e), func(x http1.Entete) bool { return retirer[cle(x.Nom)] })
}

// options rend les mots de l'en-tête Connection : « close, X-Truc » → « close », « x-truc ».
func options(e http1.Entetes) []string {
	var mots []string
	for _, v := range e.Valeurs("Connection") {
		for mot := range strings.SplitSeq(v, ",") {
			mots = append(mots, cle(strings.TrimSpace(mot)))
		}
	}
	return mots
}

// versService prépare les en-têtes envoyés au service. ip : l'adresse de celui qui est vraiment connecté à portier.
// Tout ce que le client raconte sur sa propre origine est effacé d'abord : un service qui bloque ou journalise par
// adresse croirait n'importe qui. Les ajouts viennent après le nettoyage, donc « Connection: X-Forwarded-For » ne
// peut pas les faire disparaître.
func versService(req http1.Requete, ip string) http1.Entetes {
	e := slices.DeleteFunc(nettoyer(req.Entetes), func(x http1.Entete) bool {
		c := cle(x.Nom)
		return c == "host" || c == "expect" || c == "forwarded" || c == "x-real-ip" ||
			strings.HasPrefix(c, "x-forwarded-")
	})
	e = append(http1.Entetes{{Nom: "Host", Valeur: req.Hote}}, e...)
	e = append(e,
		http1.Entete{Nom: "X-Forwarded-For", Valeur: ip},
		http1.Entete{Nom: "X-Forwarded-Host", Valeur: req.Hote},
		http1.Entete{Nom: "X-Forwarded-Proto", Valeur: "http"},
		http1.Entete{Nom: "Via", Valeur: "1.1 portier"},
		// Une connexion par requête : voir echange.
		http1.Entete{Nom: "Connection", Valeur: "close"})
	// « Content-Length: 0 » est transmis s'il était là : certains services l'exigent sur un POST vide.
	if req.Corps != 0 || len(req.Entetes.Valeurs("Content-Length")) > 0 {
		e = append(e, cadre(req.Corps))
	}
	return e
}

// versClient prépare les en-têtes rendus au client. fermer : portier fermera la connexion après cette réponse.
func versClient(rep http1.Reponse, fermer bool) http1.Entetes {
	e := nettoyer(rep.Entetes)
	switch {
	case rep.Code == 204: // jamais de longueur sur un 204 (RFC 9110 §8.6)
	case rep.Corps >= 0:
		e = append(e, cadre(rep.Corps)) // y compris pour HEAD : c'est la taille qu'aurait eue le corps
	case !rep.SansCorps:
		e = append(e, cadre(http1.Morceaux))
	}
	if fermer {
		e = append(e, http1.Entete{Nom: "Connection", Valeur: "close"})
	}
	return e
}

// cadre rend l'unique en-tête qui annonce la fin du corps : une taille, sinon des morceaux.
func cadre(n int64) http1.Entete {
	if n >= 0 {
		return http1.Entete{Nom: "Content-Length", Valeur: strconv.FormatInt(n, 10)}
	}
	return http1.Entete{Nom: "Transfer-Encoding", Valeur: "chunked"}
}

// nomHote tire le nom de l'en-tête Host, sans le port et en minuscules. Rend "" si le port n'en est pas un : l'en-tête
// est transmis tel quel, donc « notes.localhost:80@autre » ne doit pas passer pour « notes.localhost ».
func nomHote(hote string) string {
	nom, port, avecPort := strings.Cut(hote, ":")
	if _, err := strconv.ParseUint(port, 10, 16); avecPort && err != nil {
		return ""
	}
	return strings.ToLower(nom)
}
