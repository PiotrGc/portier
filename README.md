# portier

[![ci](https://github.com/PiotrGc/portier/actions/workflows/ci.yml/badge.svg)](https://github.com/PiotrGc/portier/actions/workflows/ci.yml)

Un reverse proxy en Go, écrit à la main : ma version de Caddy, pour comprendre ce qui se passe entre un navigateur et un service. Un seul port reçoit toutes les requêtes ; portier regarde le site et le chemin demandés, refuse ce qui est louche, et passe le reste au bon service.

HTTP/1.1 est lu et écrit **directement sur la socket**, sans `net/http` ni `httputil.ReverseProxy`. Aucune dépendance : seule la bibliothèque standard de Go est utilisée. (La page de métriques, à part, et les tests utilisent `net/http`.)

**Pourquoi à la main ?** Quand une requête annonce sa longueur de deux façons contradictoires, `net/http` en efface une et continue. La norme le permet, mais mon code ne verrait jamais cette tentative de « contrebande de requêtes ». Portier la refuse, et elle reste dans son journal.

```mermaid
flowchart LR
  nav["Navigateur"] --> P["portier<br/>127.0.0.1:8080"]
  P -- "notes.localhost" --> A["service A"]
  P -- "notes.localhost/grafana/" --> B["Grafana"]
  P -- "alertes.localhost" --> C["ntfy"]
  P -. "journal JSON" .-> S["sonde"]
  P -. "/metrics" .-> M["Prometheus"]
```

## Essayer

```sh
bash scripts/go.sh go build -o portier .     # Go tourne dans une image épinglée, rien à installer
./portier -config exemples/portier.json
curl http://notes.localhost:8080/            # les noms en .localhost mènent toujours à ce PC
```

## Configurer

```json
{
  "ecouter": "127.0.0.1:8080",
  "voisins": ["127.0.0.1"],
  "journal": "acces.log",
  "metriques": "127.0.0.1:9180",
  "sites": {
    "notes.localhost": {
      "vers": "127.0.0.1:9000",
      "sans_cookies": ["__Host-session"],
      "chemins": {
        "/grafana/": { "vers": "127.0.0.1:9002", "sans_basic": true, "sante": "/api/health" }
      }
    },
    "alertes.localhost": {
      "vers": "127.0.0.1:9001",
      "corps_max_ko": 64,
      "simultanees_max": 8,
      "attente_s": 5,
      "silence_s": 3600
    }
  }
}
```

| Clé d'un site | Rôle | Sans elle |
|---|---|---|
| `vers` | adresse du service | obligatoire |
| `corps_max_ko` | taille du corps d'une requête ; au-delà, 413 | 10 240 (10 Mo) |
| `simultanees_max` | requêtes en même temps ; au-delà, 2 s d'attente puis 503 | 64 |
| `attente_s` | temps du service pour commencer à répondre ; au-delà, 504 | 30 |
| `silence_s` | pause permise au milieu d'une réponse (à monter pour des notifications en direct) | 60 |

| `sante` | page demandée toutes les 10 s pour savoir si le service va bien (2xx ou 3xx attendu) | une simple connexion |
| `sans_cookies` | cookies d'un autre site du même nom, jamais transmis ; vaut aussi pour les `chemins` | aucun |
| `sans_basic` | ne pas transmettre `Authorization: Basic …` (un jeton `Bearer` passe) ; vaut aussi pour les `chemins` | transmis |
| `chemins` | d'autres services selon le début du chemin, avec les mêmes clés | aucun |

Un site s'écrit `nom` ou `nom:port` : le port demandé par le client compte d'abord. `/grafana` est renvoyé vers `/grafana/`.

`voisins` nomme les proxys placés devant portier, comme Tailscale. Eux seuls sont crus quand ils donnent l'adresse du client (`X-Forwarded-For`, la dernière seulement) et `https`. Avec `127.0.0.1`, tout programme de ce PC est cru : sans proxy devant, laisse la liste vide.

`ecouter` et `metriques` n'acceptent qu'une adresse de ce PC. Avec `"reseau_prive": true`, une IP privée passe aussi, pour un conteneur ; `0.0.0.0` est toujours refusé.

Une clé inconnue, un site en double ou une valeur absurde arrête le démarrage. Un changement demande un redémarrage.

## Voir ce qui se passe

`journal` nomme un fichier : une ligne JSON par requête, avec les clés du journal de Caddy, donc lisible par [sonde](https://github.com/PiotrGc/sonde) sans rien changer. Les requêtes refusées y sont aussi. Au-delà de 10 Mo, le fichier est renommé en `.1` et un neuf commence.

```json
{"level":"info","ts":1766253600.25,"logger":"http.log.access.portier","msg":"handled request","request":{"remote_ip":"127.0.0.1","client_ip":"192.0.2.9","proto":"HTTP/1.1","method":"GET","host":"notes.localhost","uri":"/a?q=REDACTED","headers":{"User-Agent":["curl/8"]}},"status":200,"size":12,"duration":0.0012}
```

Seul l'en-tête `User-Agent` est noté, et les valeurs après `?` sont cachées : aucun cookie, mot de passe ni jeton. Un secret placé dans le chemin lui-même resterait visible. Le code 499 veut dire « le client est parti avant la réponse ».

`metriques` sert `/metrics` pour Prometheus, sur ce PC seulement : `portier_requetes_total{site,code}`, `portier_octets_total{site}`, `portier_requete_seconds{site}`, `portier_service_debout{site}` et `portier_journal_lignes_perdues_total`. Les étiquettes viennent de la configuration, jamais d'une requête.

Le contrôle de santé informe, il ne coupe rien : une requête part toujours vers son service, même noté en panne.

## Docker

L'image `ghcr.io/piotrgc/portier` ne contient que le binaire (10 Mo), sans droits (`65534:65534`), et tourne avec un système de fichiers en lecture seule. La configuration se monte dans `/etc/portier/portier.json` :

```yaml
services:
  portier:
    image: ghcr.io/piotrgc/portier:v0.4.0
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    volumes: ["./portier.json:/etc/portier/portier.json:ro"]
    ports: ["127.0.0.1:8080:8080"]
    networks: { web: { ipv4_address: 10.214.80.77 } } # la même dans « ecouter », avec "reseau_prive": true
networks:
  web: { ipam: { config: [{ subnet: 10.214.80.0/24 }] } }
```

Prends une adresse loin des premières (`.2`, `.3`…) : Docker les donne aux autres conteneurs. Un journal demande en plus un volume où `65534` peut écrire.

## Les défenses

- **Contrebande de requêtes** : tout ce qui peut se lire de deux façons est refusé (`Content-Length` avec `Transfer-Encoding`, longueurs répétées, fins de ligne inexactes, deux `Host`…). Rien n'est « réparé ».
- **Fausses identités** : `X-Forwarded-*`, `Forwarded` et `X-Real-IP` du client sont effacés, même écrits avec des `_`, puis réécrits par portier. Seul un voisin déclaré est cru.
- **Chemins piégés** : dès qu'un site a des `chemins`, tout ce qui a deux lectures est refusé (`..`, `%2e%2e`, `%2f`, `//`, `\`, `..;`, double encodage). Portier choisit sur le chemin décodé et transmet l'original.
- **En-têtes de saut** : `Connection` et tout ce qu'il nomme, `Upgrade`, `TE`, `Proxy-*`… s'arrêtent à portier, dans les deux sens.
- **Destinations** : elles viennent de la configuration, jamais du client. Un hôte inconnu reçoit un 421, sans que le service soit contacté.
- **Temps et taille bornés** : 32 Ko d'en-têtes, corps limité par site, 256 clients, et un délai à chaque étape, pour le client comme pour le service.
- **Sites séparés** : un site lent ou plein garde ses propres places, les autres continuent. Un client qui part rend sa place aussitôt.
- **Service menteur** : une connexion neuve par requête. Des octets en trop sont jetés ; un corps trop court se voit chez le client.
- **Erreurs muettes** : le client voit « 502 Bad Gateway », la cause reste dans le journal.
- **Écoute locale** : `127.0.0.1` seulement, sans option pour faire autrement.

## Portier ou Caddy ?

**Caddy, pour presque tout le monde.** Portier sert à apprendre, et couvre ce dont mon homelab a besoin.

| | portier | Caddy |
|---|---|---|
| HTTPS et certificats automatiques | non | oui |
| HTTP/2, HTTP/3, WebSocket, compression | non | oui |
| Connexions gardées vers les services | non, une neuve par requête | oui |
| Répartition entre plusieurs copies, rechargement à chaud, modules | non | oui |
| Requête avec deux longueurs contradictoires | refusée | une longueur effacée, requête propre transmise (permis par la norme) |
| Sites, chemins, limites, en-têtes, journal, métriques, santé | l'essentiel | complet |
| Taille | environ 1 750 lignes de Go commentées, tests à part | un grand projet, éprouvé depuis des années |

**Vitesse**, mesurée le 31/12/2026 sur un Core i5-12400F, PC en usage : client, proxys et service sur la même machine, dans le même réseau Docker, 3 tours de 2,5 s, valeur du milieu.

| | direct | portier 0.4.0 | Caddy 2.11.9 |
|---|---|---|---|
| Petite page, 1 client (médiane) | 0,04 ms | 0,27 ms | 0,14 ms |
| Petite page, 32 clients | 154 800 req/s | 16 400 req/s | 49 900 req/s |
| Fichier de 3 Mo, 4 clients | 3 080 Mo/s | 1 960 Mo/s | 2 450 Mo/s |

Sur de petites requêtes, Caddy est donc environ trois fois plus rapide avec beaucoup de clients. Pour un usage personnel, la différence (0,13 ms) ne se voit pas.

## Vérifier

```sh
bash scripts/verifier.sh                         # format, vet, tests avec -race, Semgrep, Gitleaks
bash scripts/go.sh bash scripts/mutations.sh     # casse 122 règles exprès : un test doit s'en apercevoir
docker build -t portier:test . && bash scripts/test-image.sh portier:test
```

Les tests jouent des services lents, muets, qui coupent au milieu ou mentent sur la longueur. Trois fuzzings comparent la lecture de HTTP et des chemins à celle de la bibliothèque de Go.

## Limites

- Pas de HTTPS : portier va derrière un programme qui s'en charge (Tailscale, chez moi), ou reste sur `127.0.0.1`.
- Pas de WebSocket. Grafana marche, sauf « Grafana Live » : la page réessaie en boucle et chaque essai laisse une ligne 400 dans le journal (`GF_LIVE_MAX_CONNECTIONS=0` coupe cette fonction).
- HTTP/1.0 est refusé côté client.
- Un changement de configuration demande un redémarrage.
