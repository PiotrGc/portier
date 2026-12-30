# portier

[![ci](https://github.com/PiotrGc/portier/actions/workflows/ci.yml/badge.svg)](https://github.com/PiotrGc/portier/actions/workflows/ci.yml)

Un reverse proxy en Go, écrit à la main pour comprendre ce que fait Caddy. Il reçoit les requêtes, vérifie le nom de site demandé et les passe au bon service. HTTP est lu et écrit directement sur la socket, sans `net/http` : seules la page de métriques et les tests s'en servent.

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
        "/grafana/": { "vers": "127.0.0.1:9002", "sans_basic": true }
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

| `sans_cookies` | cookies d'un autre site du même nom, jamais transmis ; vaut aussi pour les `chemins` | aucun |
| `sans_basic` | ne pas transmettre `Authorization: Basic …` (un jeton `Bearer` passe) ; vaut aussi pour les `chemins` | transmis |
| `chemins` | d'autres services selon le début du chemin, avec les mêmes clés | aucun |

Un site s'écrit `nom` ou `nom:port` : le port demandé par le client compte d'abord. `/grafana` est renvoyé vers `/grafana/`.

`voisins` nomme les proxys placés devant portier, comme Tailscale. Eux seuls sont crus quand ils donnent l'adresse du client (`X-Forwarded-For`, la dernière seulement) et `https`. Avec `127.0.0.1`, tout programme de ce PC est cru : sans proxy devant, laisse la liste vide.

Une clé inconnue, un site en double ou une valeur absurde arrête le démarrage. Un changement demande un redémarrage.

## Voir ce qui se passe

`journal` nomme un fichier : une ligne JSON par requête, avec les clés du journal de Caddy, donc lisible par [sonde](https://github.com/PiotrGc/sonde) sans rien changer. Les requêtes refusées y sont aussi. Au-delà de 10 Mo, le fichier est renommé en `.1` et un neuf commence.

```json
{"level":"info","ts":1766253600.25,"logger":"http.log.access.portier","msg":"handled request","request":{"remote_ip":"127.0.0.1","client_ip":"192.0.2.9","proto":"HTTP/1.1","method":"GET","host":"notes.localhost","uri":"/a?q=REDACTED","headers":{"User-Agent":["curl/8"]}},"status":200,"size":12,"duration":0.0012}
```

Seul l'en-tête `User-Agent` est noté, et les valeurs après `?` sont cachées : aucun cookie, mot de passe ni jeton. Un secret placé dans le chemin lui-même resterait visible. Le code 499 veut dire « le client est parti avant la réponse ».

`metriques` sert `/metrics` pour Prometheus, sur ce PC seulement : `portier_requetes_total{site,code}`, `portier_octets_total{site}`, `portier_requete_seconds{site}` et `portier_journal_lignes_perdues_total`. Les étiquettes viennent de la configuration, jamais d'une requête.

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

## Vérifier

```sh
bash scripts/verifier.sh                         # format, vet, tests avec -race, Semgrep, Gitleaks
bash scripts/go.sh bash scripts/mutations.sh     # casse chaque règle exprès : un test doit s'en apercevoir
```

## Limites

Pas de HTTPS, de HTTP/2, de HTTP/1.0 côté client ni de WebSocket. Une connexion est ouverte vers le service à chaque requête, ce qui est plus lent qu'une réserve de connexions.
