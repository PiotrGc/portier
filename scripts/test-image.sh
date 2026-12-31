#!/usr/bin/env bash
# Tests de l'image Docker de portier : elle est petite et durcie, elle relaie vers un vrai service (Prometheus) trouvé par
# son nom, refuse ce qu'il faut, compte, écrit son journal et s'arrête proprement. Sans Internet : le réseau est isolé.
# Lancé par la CI après la construction de l'image, et à la main sous Linux avec Docker :
#   docker build -t portier:test . && bash scripts/test-image.sh portier:test
# Chaque test affiche OK ou ÉCHEC. Le code de sortie est le nombre d'échecs : 0 veut dire que tout passe.
set -u
cd "$(dirname "$0")/.." || exit 1

image=${1:-portier:test}
# Il joue le service, et prête wget et promtool. Épinglée par digest, comme dans racine.
outils=prom/prometheus:v3.16.0@sha256:e04987641b57704f408e31f6373ba4138ecf27cb4a165d24aabb6c38fddd0f06
nom=test-portier
ip=10.214.77.77 # loin des premières adresses, que Docker donne aux autres conteneurs
echecs=0

# verifier NOM CODE : affiche le résultat d'un test (CODE = le $? du test, 0 = réussi) et compte les échecs.
# Attention : aucun $(…) dans les arguments, il remettrait $? à 0 avant qu'on le lise.
verifier() {
  if [ "$2" = "0" ]; then echo "OK     $1"; else echo "ÉCHEC  $1"; echecs=$((echecs + 1)); fi
}
nettoyer() { docker rm -fv "$nom" "$nom-service" >/dev/null 2>&1; docker network rm "$nom" >/dev/null 2>&1; }
trap nettoyer EXIT
nettoyer
tmp=$(mktemp -d) || exit 1 # quelques Ko, laissés dans /tmp
mkdir "$tmp/config" "$tmp/journal" && chmod 755 "$tmp" "$tmp/config" && chmod 777 "$tmp/journal" # écrit par nobody
cat >"$tmp/config/portier.json" <<JSON
{
  "ecouter": "$ip:8080", "reseau_prive": true, "metriques": "$ip:9180", "journal": "/journal/acces.log",
  "sites": {
    "a.test": { "vers": "$nom-service:9090", "sante": "/-/healthy", "chemins": { "/eteint/": { "vers": "$nom-service:1" } } }
  }
}
JSON
sed "s/$ip:8080/0.0.0.0:8080/" "$tmp/config/portier.json" >"$tmp/config/partout.json"

# demander HÔTE CHEMIN : la réponse complète, tête comprise, vue d'un autre conteneur du réseau.
demander() { docker run --rm --network "$nom" --entrypoint wget "$outils" -S -O- --header "Host: $1" "http://$ip:8080$2" 2>&1; }

taille=$(docker image inspect --format '{{.Size}}' "$image")
[ "$taille" -lt 15000000 ]
verifier "image de moins de 15 Mo ($((taille / 1000000)) Mo)" $?
utilisateur=$(docker image inspect --format '{{.Config.User}}' "$image")
[ "$utilisateur" = "65534:65534" ]
verifier "utilisateur de l'image : 65534:65534 (trouvé : $utilisateur)" $?
[ "$(docker run --rm --network none "$image" -version)" = "$(sed -n 's/^const version = "\(.*\)"$/portier \1/p' main.go)" ]
verifier "elle donne la version de main.go" $?
sortie=$(docker run --rm --network none -v "$tmp/config:/etc/portier:ro" "$image" -config /etc/portier/partout.json 2>&1)
[ $? = 1 ] && grep -q "ecouter" <<<"$sortie"
verifier "écouter partout (0.0.0.0) est refusé, même avec reseau_prive" $?

docker network create --internal --subnet 10.214.77.0/24 "$nom" >/dev/null || exit 1
docker run -d --name "$nom-service" --network "$nom" "$outils" >/dev/null
docker run -d --name "$nom" --network "$nom" --ip "$ip" --read-only --cap-drop ALL --security-opt no-new-privileges \
  --memory 64m -v "$tmp/config:/etc/portier:ro" -v "$tmp/journal:/journal" "$image" >/dev/null
for _ in $(seq 20); do sleep 0.5; demander a.test /-/healthy | grep -q "200 OK" && break; done

demander a.test /-/healthy | grep -q "Healthy"
verifier "le service, trouvé par son nom, répond à travers portier" $?
demander pirate.test / | grep -q " 421 "
verifier "hôte inconnu refusé (421)" $?
demander a.test /eteint/x | grep -q " 502 "
verifier "service éteint : 502" $?
demander a.test "/eteint/%2e%2e/?jeton=S3CRET" | grep -q " 400 "
verifier "chemin piégé refusé (400)" $?

# Le contrôle de santé passe toutes les 10 s : la page est relue jusqu'à ce qu'il ait vu le service.
for _ in $(seq 15); do
  docker run --rm --network "$nom" --entrypoint wget "$outils" -qO- "http://$ip:9180/metrics" >"$tmp/page"
  grep -qxF 'portier_service_debout{site="a.test"} 1' "$tmp/page" && break
  sleep 1
done
grep -qxF 'portier_service_debout{site="a.test"} 1' "$tmp/page" && grep -qxF 'portier_service_debout{site="a.test/eteint/"} 0' "$tmp/page"
verifier "la santé distingue le service debout et l'éteint" $?
grep -qxF 'portier_requetes_total{site="a.test/eteint/",code="5xx"} 1' "$tmp/page"
verifier "les requêtes sont comptées" $?
docker run --rm -i --network none --entrypoint promtool "$outils" check metrics <"$tmp/page" >/dev/null 2>&1
verifier "promtool check metrics : page valide" $?

# Le journal est en 0600, à « nobody » : lu depuis un conteneur du même compte.
docker run --rm --network none -u 65534:65534 -v "$tmp/journal:/journal:ro" --entrypoint cat "$outils" /journal/acces.log >"$tmp/lignes"
grep -q '"uri":"/eteint/%2e%2e/?jeton=REDACTED".*"status":400' "$tmp/lignes" && ! grep -q S3CRET "$tmp/lignes"
verifier "l'attaque est dans le journal, sans le jeton" $?

debut=$(date +%s%N)
docker stop "$nom" >/dev/null
duree_ms=$((($(date +%s%N) - debut) / 1000000))
[ "$(docker inspect --format '{{.State.ExitCode}}' "$nom")" = 0 ] && [ "$duree_ms" -lt 5000 ]
verifier "docker stop : arrêt propre, en ${duree_ms} ms" $?

echo
echo "$echecs échec(s)."
exit "$echecs"
