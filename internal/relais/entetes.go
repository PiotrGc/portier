// Les en-têtes : ce que portier retire, et ce qu'il ajoute. Fonctions pures, sans réseau.
// Utilisé par : relais.go, pour la requête (vers le service) et pour la réponse (vers le client).
package relais

import (
	"maps"
	"net/netip"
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

// versService prépare les en-têtes envoyés au service s. ip et proto : voir origine.
// Tout ce que le client raconte sur sa propre origine est effacé d'abord : un service qui bloque ou journalise par
// adresse croirait n'importe qui. Les ajouts viennent après le nettoyage, donc « Connection: X-Forwarded-For » ne
// peut pas les faire disparaître.
func versService(req http1.Requete, s Site, ip netip.Addr, proto string) http1.Entetes {
	e := slices.DeleteFunc(nettoyer(req.Entetes), func(x http1.Entete) bool {
		c := cle(x.Nom)
		return c == "host" || c == "expect" || c == "forwarded" || c == "x-real-ip" ||
			strings.HasPrefix(c, "x-forwarded-") || s.SansBasic && c == "authorization" && basic(x.Valeur)
	})
	e = sansCookies(e, s.SansCookies)
	e = append(http1.Entetes{{Nom: "Host", Valeur: req.Hote}}, e...)
	e = append(e,
		http1.Entete{Nom: "X-Forwarded-For", Valeur: ip.String()},
		http1.Entete{Nom: "X-Forwarded-Host", Valeur: req.Hote},
		http1.Entete{Nom: "X-Forwarded-Proto", Valeur: proto},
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

// origine dit qui est le client, et s'il est venu en http ou en https. connecte : l'adresse de celui qui est vraiment
// branché sur portier. Si c'est un voisin de confiance, on croit ce qu'il a noté ; sinon, seule la connexion compte.
// Seule la DERNIÈRE adresse de X-Forwarded-For est lue : c'est celle que le voisin a ajoutée. Celles d'avant ont pu
// être écrites par le client.
func (r *Relais) origine(connecte netip.Addr, e http1.Entetes) (netip.Addr, string) {
	ip, proto := connecte, "http"
	if !slices.ContainsFunc(r.voisins, func(p netip.Prefix) bool { return p.Contains(connecte) }) {
		return ip, proto
	}
	if v := e.Valeurs("X-Forwarded-For"); len(v) > 0 {
		dernier := v[len(v)-1]
		dernier = strings.TrimSpace(dernier[strings.LastIndex(dernier, ",")+1:])
		if a, err := netip.ParseAddr(dernier); err == nil && a.Zone() == "" {
			ip = a.Unmap() // « ::ffff:192.0.2.1 » et « 192.0.2.1 » sont la même adresse
		}
	}
	if v := e.Valeurs("X-Forwarded-Proto"); len(v) == 1 && v[0] == "https" {
		proto = "https"
	}
	return ip, proto
}

// basic reconnaît « Basic … », en majuscules ou non. Un jeton « Bearer … » n'est pas concerné.
func basic(autorisation string) bool {
	genre, _, _ := strings.Cut(autorisation, " ")
	return strings.EqualFold(genre, "Basic")
}

// sansCookies retire des cookies par leur nom, et garde les autres. Le navigateur envoie un cookie à tous les ports
// d'un même nom : sans ce tri, la session d'un site partirait aussi vers le service d'à côté.
func sansCookies(e http1.Entetes, noms []string) http1.Entetes {
	if len(noms) == 0 {
		return e
	}
	var garde http1.Entetes
	for _, x := range e {
		if cle(x.Nom) != "cookie" {
			garde = append(garde, x)
			continue
		}
		var restent []string
		for morceau := range strings.SplitSeq(x.Valeur, ";") {
			morceau = strings.TrimSpace(morceau)
			nom, _, _ := strings.Cut(morceau, "=")
			if morceau != "" && !slices.Contains(noms, strings.TrimSpace(nom)) {
				restent = append(restent, morceau)
			}
		}
		if len(restent) > 0 {
			garde = append(garde, http1.Entete{Nom: x.Nom, Valeur: strings.Join(restent, "; ")})
		}
	}
	return garde
}
