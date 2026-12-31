// Package relais reçoit les clients, choisit le service, et recopie la requête puis la réponse.
// Utilisé par : main.go. La lecture de HTTP est dans internal/http1, les en-têtes dans entetes.go.
//
// Une goroutine par client, plus une par requête : elle envoie le corps, puis guette le départ du client.
// Chaque attente a une fin (voir delais) : ni un client ni un service muet ne peut garder une place pour toujours.
package relais

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/PiotrGc/portier/internal/http1"
)

// delais : combien de temps portier attend, à chaque étape. Les délais propres à un service sont dans Site.
type delais struct {
	inactif   time.Duration // client connecté qui ne demande rien
	tete      time.Duration // client qui envoie sa première ligne et ses en-têtes
	corps     time.Duration // client qui envoie son corps, du début à la fin
	pause     time.Duration // client qui s'arrête au milieu, ou qui ne lit plus
	connexion time.Duration // service à joindre, et place à attendre quand son site est plein
	arret     time.Duration // requêtes en cours quand portier s'arrête
	sante     time.Duration // entre deux contrôles de santé d'un service
}

var delaisNormaux = delais{
	inactif: 60 * time.Second, tete: 10 * time.Second, corps: 5 * time.Minute, pause: 30 * time.Second,
	connexion: 2 * time.Second, arret: 10 * time.Second, sante: 10 * time.Second,
}

// maxClients : clients en même temps, tous sites confondus ; les suivants attendent dans la file du système.
const maxClients = 256

// Site : un service et ses limites. Les valeurs sont vérifiées par celui qui les donne (config.go).
type Site struct {
	Vers        string        // son adresse, « 127.0.0.1:9000 »
	CorpsMax    int64         // octets par requête
	Simultanees int           // requêtes en même temps
	Attente     time.Duration // pour commencer à répondre, une fois la requête reçue
	Silence     time.Duration // pause permise au milieu de la réponse

	Sante       string          // page demandée par le contrôle de santé ; vide : une simple connexion
	SansCookies []string        // cookies d'un autre site du même nom, jamais transmis à ce service
	SansBasic   bool            // ne pas transmettre le mot de passe du navigateur (« Authorization: Basic … »)
	Chemins     map[string]Site // d'autres services, selon le début du chemin (« /grafana/ »)
}

// Acces raconte une requête finie, pour le journal et les métriques.
type Acces struct {
	Site             string // le site choisi, tel qu'écrit dans la configuration ; vide si aucun
	Connecte, Client netip.Addr
	Requete          http1.Requete // incomplète si elle était illisible
	Code             int           // rendu au client ; 499 s'il est parti avant (la convention de nginx)
	Taille           int64         // octets du corps rendus au client
	Debut            time.Time     // premier octet reçu
	Duree            time.Duration
}

// Relais choisit le service d'après le nom demandé. sites ne change plus après Nouveau : les goroutines peuvent donc
// le lire ensemble sans verrou.
type Relais struct {
	sites   map[string]site
	voisins []netip.Prefix
	// Noter reçoit chaque requête finie, refusée ou non. Appelé par plusieurs goroutines à la fois. À régler avant Servir.
	Noter  func(Acces)
	delais delais
	places int
}

// Nouveau prépare un relais. Les clés de sites sont des noms en minuscules, avec un port ou sans. voisins : les
// proxys placés devant portier (Tailscale), crus quand ils donnent l'adresse du client.
func Nouveau(sites map[string]Site, voisins []netip.Prefix) *Relais {
	r := &Relais{sites: map[string]site{}, voisins: voisins, Noter: func(Acces) {}, delais: delaisNormaux, places: maxClients}
	for nom, s := range sites {
		r.sites[nom] = nouveauSite(nom, s)
	}
	return r
}

// Servir accepte les clients jusqu'à la fin de ctx, puis laisse un court délai aux requêtes en cours.
func (r *Relais) Servir(ctx context.Context, l net.Listener) error {
	// AfterFunc : fermer l'écoute dès que ctx se termine, ce qui débloque Accept.
	defer context.AfterFunc(ctx, func() { l.Close() })()
	// Un canal à places limitées sert de compteur : y écrire prend une place, y lire la rend.
	places := make(chan struct{}, r.places)
	var enCours sync.WaitGroup
	if r.delais.sante > 0 { // zéro dans les tests, qui comptent les connexions reçues par le service
		r.tous(func(s site) { go r.surveiller(ctx, s) }) // s'arrêtent avec ctx
	}
	for ctx.Err() == nil {
		select {
		case places <- struct{}{}:
		case <-ctx.Done():
			continue
		}
		c, err := l.Accept()
		if err != nil {
			<-places
			if errors.Is(err, net.ErrClosed) && ctx.Err() == nil {
				return err
			}
			// Le plus souvent : plus de fichiers disponibles. Une pause, sinon la boucle prendrait tout le processeur.
			time.Sleep(50 * time.Millisecond)
			continue
		}
		enCours.Go(func() {
			defer func() { <-places }()
			r.client(ctx, c.(*net.TCPConn))
		})
	}
	fini := make(chan struct{})
	go func() { enCours.Wait(); close(fini) }()
	select {
	case <-fini:
	case <-time.After(r.delais.arret):
	}
	return nil
}

// client traite les requêtes d'une connexion, l'une après l'autre (keep-alive).
func (r *Relais) client(ctx context.Context, c *net.TCPConn) {
	defer c.Close()
	defer secours()
	br := bufio.NewReader(c)
	for ctx.Err() == nil {
		// Attendre le premier octet sans le consommer. Si portier s'arrête pendant ce temps, l'attente est coupée.
		c.SetReadDeadline(time.Now().Add(r.delais.inactif))
		annuler := context.AfterFunc(ctx, func() { c.SetReadDeadline(time.Now()) })
		_, err := br.Peek(1)
		annuler()
		if err != nil {
			return
		}
		c.SetReadDeadline(time.Now().Add(r.delais.tete))
		a := Acces{Debut: time.Now(), Connecte: c.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()}
		garder := r.echange(c, br, &a)
		a.Duree = time.Since(a.Debut)
		r.Noter(a)
		if !garder {
			finir(c)
			return
		}
	}
}

// secours empêche un bug sur une requête d'arrêter tout le programme.
func secours() {
	if p := recover(); p != nil {
		log.Printf("panique : %v", p)
	}
}

// finir ferme sans perdre la dernière réponse. Fermer d'un coup alors que le client envoie encore ferait jeter la
// réponse par son système. On annonce donc « j'ai fini d'écrire », puis on lit dans le vide, une seconde au plus.
func finir(c *net.TCPConn) {
	c.CloseWrite()
	c.SetReadDeadline(time.Time{})
	defer time.AfterFunc(time.Second, func() { c.Close() }).Stop()
	io.CopyN(io.Discard, c, 256<<10)
}

// bilan de l'envoi du corps : lire = la faute vient du client, ecrire = le service n'en veut plus.
type bilan struct{ lire, ecrire error }

// echange relaie une requête et sa réponse, et remplit a au passage. Rend vrai si la connexion du client peut servir à la requête suivante.
func (r *Relais) echange(c *net.TCPConn, br *bufio.Reader, a *Acces) bool {
	d := r.delais
	req, err := http1.LireRequete(br)
	ip, proto := r.origine(a.Connecte, req.Entetes)
	a.Requete, a.Client = req, ip
	if err != nil {
		return r.refuser(c, a, codeClient(err), err)
	}
	// Tous les refus possibles d'abord : le service ne voit jamais une requête refusée.
	s, connu := r.trouver(req.Hote)
	if !connu {
		return r.refuser(c, a, 421, errors.New("hôte inconnu"))
	}
	a.Site = s.nom
	s, ailleurs, err := s.choisir(req.Cible)
	if err != nil {
		return r.refuser(c, a, 400, err)
	}
	if ailleurs != "" {
		return r.repondre(c, a, 307, http1.Entete{Nom: "Location", Valeur: ailleurs})
	}
	a.Site = s.nom
	if req.Corps > s.CorpsMax {
		return r.refuser(c, a, 413, errors.New("corps trop grand"))
	}
	attendu := req.Entetes.Valeurs("Expect")
	if len(attendu) > 0 && (len(attendu) > 1 || !strings.EqualFold(attendu[0], "100-continue")) {
		return r.refuser(c, a, 417, errors.New("en-tête Expect inconnu"))
	}

	// Prendre une place chez ce site, ou attendre un peu qu'une autre requête finisse. Un site lent ne peut donc pas
	// occuper toutes les places de portier, et un petit service ne reçoit jamais plus que ce qu'il supporte.
	select {
	case s.places <- struct{}{}:
		defer func() { <-s.places }()
	case <-time.After(d.connexion):
		return r.refuser(c, a, 503, errors.New("site plein"))
	}

	// Une connexion neuve par requête, fermée à la fin. shortcut: une réserve de connexions irait plus vite, à faire
	// si la mesure le demande. Avantage d'ici là : un service qui envoie trop d'octets ne salit pas la réponse d'après.
	service, err := net.DialTimeout("tcp", s.Vers, d.connexion)
	if err != nil {
		return r.refuser(c, a, 502, err)
	}
	defer service.Close()
	service.SetWriteDeadline(time.Now().Add(d.pause))
	if err := http1.EcrireTete(service, req.Methode+" "+req.Cible+" HTTP/1.1", versService(req, s.Site, ip, proto)); err != nil {
		return r.refuser(c, a, 502, err)
	}

	// Le corps part dans une autre goroutine, pour lire la réponse même si elle arrive avant la fin de l'envoi.
	// Le délai de réponse ne commence qu'une fois le corps parti. sync.Once : soit l'envoi se termine et règle ce
	// délai, soit la réponse est déjà là et plus personne ne doit y toucher, jamais les deux.
	var delaiReponse sync.Once
	envoi, guetFini := make(chan bilan, 1), make(chan struct{})
	service.SetReadDeadline(time.Now().Add(d.corps + s.Attente))
	if len(attendu) > 0 && req.Corps != 0 {
		// Le client demande la permission avant d'envoyer un gros corps. Les contrôles sont passés : on dit oui.
		c.SetWriteDeadline(time.Now().Add(d.pause))
		io.WriteString(c, "HTTP/1.1 100 Continue\r\n\r\n")
	}
	go func() {
		defer close(guetFini)
		defer secours()
		b := r.envoyer(service, c, br, req.Corps, s.CorpsMax)
		delaiReponse.Do(func() { service.SetReadDeadline(time.Now().Add(s.Attente)) })
		c.SetReadDeadline(time.Time{}) // avant « envoi » : ensuite, seul echange touche à ce délai
		envoi <- b
		if b.lire != nil || b.ecrire == nil && parti(br) {
			service.Close() // plus personne n'attend la réponse : débloquer sa lecture, et rendre la place du site
		}
	}()

	retour := bufio.NewReader(service)
	// Attendre le premier octet, puis redonner le même temps pour la tête entière. Seulement si l'octet est venu : un
	// tampon oublie son erreur une fois rendue, donc relire après un échec attendrait le service muet deux fois.
	var rep http1.Reponse
	_, err = retour.Peek(1)
	delaiReponse.Do(func() {})
	if err == nil {
		service.SetReadDeadline(time.Now().Add(s.Attente))
		rep, err = http1.LireReponse(retour, req.Methode)
	}
	if err != nil {
		// Si c'est le corps du client qui a tout arrêté, la faute est à lui : 400, 408 ou 413, pas 502.
		select {
		case b := <-envoi:
			if b.lire != nil {
				return r.refuser(c, a, codeClient(b.lire), b.lire)
			}
		default:
		}
		if errors.Is(err, net.ErrClosed) {
			a.Code = 499
			return false // fermé par nous, parce que le client est parti : ni panne du service, ni personne à prévenir
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return r.refuser(c, a, 504, err)
		}
		return r.refuser(c, a, 502, err)
	}

	a.Code = rep.Code
	fermer := slices.Contains(options(req.Entetes), "close")
	c.SetWriteDeadline(time.Now().Add(d.pause))
	if http1.EcrireTete(c, fmt.Sprintf("HTTP/1.1 %d %s", rep.Code, rep.Raison), versClient(rep, fermer)) != nil {
		return false
	}
	if !rep.SansCorps {
		var dst io.Writer = c
		if rep.Corps < 0 {
			dst = http1.EcrivainMorceaux{W: c}
		}
		errLire, errEcrire := copier(&compte{dst, &a.Taille}, http1.Corps(retour, rep.Corps),
			func() { service.SetReadDeadline(time.Now().Add(s.Silence)) },
			func() { c.SetWriteDeadline(time.Now().Add(d.pause)) })
		if errLire != nil && !errors.Is(errLire, net.ErrClosed) {
			// Trop tard pour un code d'erreur : la tête est partie. Fermer avant la fin annoncée est le seul signal
			// qui reste, et le client voit bien que le corps est incomplet.
			log.Printf("%s %q : réponse coupée, %v", ip, req.Hote, errLire)
		}
		if errLire != nil || errEcrire != nil {
			return false
		}
		if rep.Corps < 0 {
			if _, err := io.WriteString(c, http1.FinMorceaux); err != nil {
				return false
			}
		}
	}
	if fermer {
		return false
	}
	// Garder la connexion seulement si tout le corps a été lu : sinon, ses restes seraient lus comme une requête.
	select {
	case b := <-envoi:
		if b.lire != nil || b.ecrire != nil {
			return false
		}
		// Arrêter le guet avant de relire la connexion : deux goroutines ne peuvent pas partager br. Un délai déjà
		// passé débloque sa lecture, sans perdre les octets reçus.
		c.SetReadDeadline(time.Now())
		<-guetFini
		return true
	case <-time.After(100 * time.Millisecond):
		return false
	}
}

// parti attend que le client ferme sa connexion, et rend vrai dans ce cas. Vrai aussi quand echange arrête le guet :
// la réponse est alors finie, et fermer le service ne coupe plus rien.
// Sans lui, un client de notifications qui s'en va garderait sa place chez le site pendant tout Silence.
// Peek ne consomme rien : si le client envoie déjà sa requête suivante, elle reste dans br, et on guette la suite.
// shortcut: le guet s'arrête quand br est plein (4 Ko envoyés d'avance) ; la place est alors rendue par les délais.
func parti(br *bufio.Reader) bool {
	for {
		_, err := br.Peek(br.Buffered() + 1)
		if err != nil {
			return err != bufio.ErrBufferFull
		}
	}
}

// envoyer recopie le corps du client vers le service. n : sa taille, ou http1.Morceaux ; max : octets permis.
func (r *Relais) envoyer(service net.Conn, c *net.TCPConn, br *bufio.Reader, n, max int64) bilan {
	fin := time.Now().Add(r.delais.corps)
	var dst io.Writer = service
	if n < 0 {
		dst = http1.EcrivainMorceaux{W: service}
	}
	errLire, errEcrire := copier(dst, &plafond{http1.Corps(br, n), max},
		func() {
			// Deux limites : une pause trop longue, et une durée totale (un octet de temps en temps ne suffit pas).
			limite := time.Now().Add(r.delais.pause)
			if fin.Before(limite) {
				limite = fin
			}
			c.SetReadDeadline(limite)
		},
		func() { service.SetWriteDeadline(time.Now().Add(r.delais.pause)) })
	if errLire == nil && errEcrire == nil && n < 0 {
		_, errEcrire = io.WriteString(service, http1.FinMorceaux)
	}
	return bilan{errLire, errEcrire}
}

// copier recopie src dans dst, au fur et à mesure : rien n'attend dans un tampon (les notifications en direct en ont
// besoin). io.Copy ne dirait pas de quel côté vient l'erreur, ni ne laisserait régler un délai avant chaque étape.
func copier(dst io.Writer, src io.Reader, avantLire, avantEcrire func()) (errLire, errEcrire error) {
	tampon := make([]byte, 32<<10)
	for {
		avantLire()
		n, err := src.Read(tampon)
		if n > 0 {
			avantEcrire()
			if _, e := dst.Write(tampon[:n]); e != nil {
				return nil, e
			}
		}
		if err == io.EOF {
			return nil, nil
		}
		if err != nil {
			return err, nil
		}
	}
}

// plafond arrête un corps en morceaux trop grand : sa taille n'est pas annoncée, il faut compter.
type plafond struct {
	r     io.Reader
	reste int64
}

func (p *plafond) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if p.reste -= int64(n); p.reste < 0 {
		return 0, &http1.Erreur{Code: 413, Raison: "corps trop grand"}
	}
	return n, err
}

// compte additionne les octets écrits.
type compte struct {
	w io.Writer
	n *int64
}

func (c *compte) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	*c.n += int64(n)
	return n, err
}

// codeClient choisit le code quand la faute vient du client : celui de l'erreur, 408 s'il est trop lent, sinon 400.
func codeClient(err error) int {
	var e *http1.Erreur
	switch {
	case errors.As(err, &e):
		return e.Code
	case errors.Is(err, os.ErrDeadlineExceeded):
		return 408
	}
	return 400
}

// textes : les seuls mots que le client voit en cas d'erreur.
var textes = map[int]string{
	307: "Temporary Redirect",
	400: "Bad Request", 408: "Request Timeout", 413: "Content Too Large", 417: "Expectation Failed",
	421: "Misdirected Request", 431: "Request Header Fields Too Large", 501: "Not Implemented", 502: "Bad Gateway",
	503: "Service Unavailable", 504: "Gateway Timeout", 505: "HTTP Version Not Supported",
}

// refuser répond par un code d'erreur, et rien d'autre : la vraie cause (adresse du service, délai…) va seulement
// dans le journal. Rend toujours faux : après une erreur, on ne sait plus où commence la requête suivante.
func (r *Relais) refuser(c *net.TCPConn, a *Acces, code int, cause error) bool {
	log.Printf("%s %q : %d, %v", a.Client, a.Requete.Hote, code, cause) // %q : pas de faux retour à la ligne
	return r.repondre(c, a, code)
}

// repondre envoie une réponse écrite par portier lui-même, puis fait fermer la connexion (rend toujours faux).
func (r *Relais) repondre(c *net.TCPConn, a *Acces, code int, enPlus ...http1.Entete) bool {
	a.Code = code
	texte := fmt.Sprintf("%d %s", code, textes[code])
	corps := texte + "\n"
	e := http1.Entetes{{Nom: "Content-Type", Valeur: "text/plain; charset=utf-8"}, cadre(int64(len(corps))),
		{Nom: "Connection", Valeur: "close"}}
	e = append(e, enPlus...)
	c.SetWriteDeadline(time.Now().Add(r.delais.pause))
	if http1.EcrireTete(c, "HTTP/1.1 "+texte, e) == nil && a.Requete.Methode != "HEAD" {
		io.WriteString(&compte{c, &a.Taille}, corps)
	}
	return false
}
