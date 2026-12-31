#!/usr/bin/env bash
# Tests de mutation à la main : on casse exprès une règle, et au moins un test doit échouer. Une mutation
# qui « survit » montre un test qui manque. Même méthode que le dépôt racine, en parallèle.
# Chaque mutation travaille sur sa propre COPIE du code : les fichiers du dépôt ne sont jamais modifiés.
# Lancer depuis la racine du dépôt :  bash scripts/go.sh bash scripts/mutations.sh [V0.0]
# Avec un nom de version, seules ses mutations tournent.
# Chaque mutation compile, change un résultat, et son motif n'apparaît qu'une fois dans le fichier.
# Le code de sortie est le nombre de mutations qui survivent ou ne compilent pas.
set -u
seule=${1:-} partie="" numero=0
dossier=$(mktemp -d) || exit 1

# une NOM FICHIER ANCIEN NOUVEAU PAQUET COPIE : applique la mutation dans sa copie, et écrit le verdict.
une() {
  mkdir "$6" && cp -r go.mod ./*.go exemples internal "$6" && cd "$6" || return
  n=$(grep -cF -- "$3" "$2")
  if [ "$n" != "1" ]; then echo "MOTIF INTROUVABLE ($n fois) : $1"; return; fi
  # Remplacement littéral, sans regex : les motifs passent par l'environnement (awk -v interpréterait les \).
  cp "$2" "$6.orig"
  A="$3" B="$4" awk '{ a = ENVIRON["A"]; b = ENVIRON["B"]; i = index($0, a); if (i) $0 = substr($0, 1, i-1) b substr($0, i+length(a)); print }' "$6.orig" > "$2"
  if cmp -s "$2" "$6.orig"; then echo "PAS APPLIQUÉE : $1"; return; fi
  # Une mutation qui ne compile pas ne prouve rien : signalée, pas comptée comme détectée.
  if ! go test -count=1 -run '^$' "$5" >/dev/null 2>&1; then echo "NE COMPILE PAS : $1"
  # -timeout : une mutation peut créer une boucle sans fin. Le test échoue alors, donc elle est détectée.
  elif go test -count=1 -failfast -timeout 30s "$5" >/dev/null 2>&1; then echo "SURVIT     : $1"
  else echo "DÉTECTÉE   : $1"; fi
}

# muter NOM FICHIER ANCIEN NOUVEAU PAQUET : en arrière-plan, six à la fois.
muter() {
  if [ -n "$seule" ] && [ "$seule" != "$partie" ]; then return; fi
  while [ "$(jobs -rp | wc -l)" -ge 6 ]; do wait -n; done
  numero=$((numero + 1))
  ( une "$@" "$dossier/$numero" ) > "$dossier/$numero.verdict" 2>&1 &
}

# ---------- V0.0 : relayer vers un service ----------
partie=V0.0
P=./internal/http1/
F=internal/http1/tete.go
muter "longueur et morceaux acceptés ensemble" $F 'case len(te) > 0 && len(cl) > 0:' 'case false:' $P
muter "deux longueurs acceptées" $F 'case len(cl) > 1:' 'case false:' $P
muter "longueur signée acceptée" $F 'strconv.ParseUint(cl[0], 10, 63)' 'strconv.ParseInt(cl[0], 10, 64)' $P
muter "encodage inconnu accepté" $F 'len(te) == 1 && !strings.EqualFold(te[0], "chunked")' 'false' $P
muter "deux Host acceptés" $F 'if len(hotes) != 1 {' 'if len(hotes) < 1 {' $P
muter "HTTP/1.0 accepté" $F 'if p[2] != "HTTP/1.1" {' 'if p[2] != "HTTP/1.1" && p[2] != "HTTP/1.0" {' $P
muter "tunnel accepté" $F 'if p[0] == "CONNECT" {' 'if false {' $P
muter "cible absolue acceptée" $F 'if !strings.HasPrefix(cible, "/") {' 'if false {' $P
muter "dièse accepté" $F "|| c == '#'" '' $P
muter "espace dans un nom d'en-tête" $F 'if !ok || !jeton(nom) {' 'if !ok || nom == "" {' $P
muter "LF seul accepté" $F "case b == '\\n' && apresCR:" "case b == '\\n':" $P
muter "CR seul accepté" $F '|| apresCR || b' '|| b' $P
muter "caractères de contrôle acceptés" $F "|| b < ' ' && b != '\\t' && b != '\\r'" '' $P
muter "tête sans limite" $F 'if *reste--; *reste < 0 {' 'if false {' $P
muter "en-têtes sans limite de nombre" $F 'if len(e) == maxEntetes {' 'if false {' $P
muter "morceaux en HTTP/1.0" $F 'if version == "HTTP/1.0" && r.Corps == Morceaux {' 'if false {' $P
muter "corps attendu après HEAD" $F 'methode == "HEAD" || ' '' $P
F=internal/http1/corps.go
muter "corps coupé pris pour une fin (taille)" $F 'f.reste -= int64(n)' 'f.reste -= int64(n); if err != nil { return n, err }' $P
muter "corps coupé pris pour une fin (morceaux)" $F 'm.reste -= int64(n)' 'm.reste -= int64(n); if err != nil { return n, err }' $P
muter "morceau plus long qu'annoncé" $F 'finDeLigne := 2' 'finDeLigne := 200' $P
muter "extension sans limite" $F 'budget := tailleLigneMorceau' 'budget := 100*tailleLigneMorceau' $P
muter "en-têtes de fin pas lus" $F 'if _, err := lireEntetes(m.br, &budget); err != nil {' 'if false {' $P
P=./internal/relais/
F=internal/relais/entetes.go
muter "en-têtes nommés par Connection gardés" $F 'retirer[nom] = true' '_ = nom' $P
muter "Upgrade transmis" $F '"upgrade": true' '"upgrade": false' $P
muter "Proxy-Authorization transmis" $F '"proxy-authorization": true' '"proxy-authorization": false' $P
muter "TE transmis" $F '"te": true' '"te": false' $P
muter "X-Forwarded du client cru" $F 'strings.HasPrefix(c, "x-forwarded-")' 'false' $P
muter "Forwarded du client cru" $F 'c == "forwarded"' 'false' $P
muter "X-Real-IP du client cru" $F 'c == "x-real-ip"' 'false' $P
muter "tirets bas pas reconnus" $F 'strings.ReplaceAll(strings.ToLower(nom), "_", "-")' 'strings.ToLower(nom)' $P
F=internal/relais/relais.go
muter "hôte inconnu accepté" $F 'if !connu {' 'if !connu && s.Vers == "x" {' $P
muter "corps annoncé trop grand" $F 'if req.Corps > s.CorpsMax {' 'if false {' $P
muter "morceaux sans limite" $F 'p.reste < 0 {' 'false {' $P
muter "tête du client sans délai" $F 'c.SetReadDeadline(time.Now().Add(r.delais.tete))' '' $P
muter "pas de durée totale pour le corps" $F 'if fin.Before(limite) {' 'if false {' $P
muter "service muet attendu sans fin" $F 'delaiReponse.Do(func() { service.SetReadDeadline(time.Now().Add(s.Attente)) })' '' $P
muter "silence au milieu sans fin" $F 'service.SetReadDeadline(time.Now().Add(s.Silence))' 'service.SetReadDeadline(time.Time{})' $P
muter "client qui ne lit pas gardé" $F 'func() { c.SetWriteDeadline(time.Now().Add(d.pause)) })' 'func() { c.SetWriteDeadline(time.Time{}) })' $P
muter "refus du corps retardé" $F 'if b.lire != nil || b.ecrire == nil' 'if b.ecrire == nil' $P
muter "réponse coupée finie proprement" $F 'if errLire != nil || errEcrire != nil {' 'if errEcrire != nil {' $P
muter "restes du corps lus comme une requête" $F 'if b.lire != nil || b.ecrire != nil {' 'if b.lire != nil && b.ecrire != nil {' $P
muter "connexion gardée sans attendre la fin du corps" $F 'case <-time.After(100 * time.Millisecond):' 'case <-time.After(0): return true' $P
muter "cause envoyée au client" $F 'return r.repondre(c, a, code)' 'return r.repondre(c, a, code, http1.Entete{Nom: "X-Cause", Valeur: cause.Error()})' $P
muter "Expect inconnu accepté" $F 'return r.refuser(c, a, 417,' '_ = append([]any{}, 417,' $P
muter "clients sans limite" $F 'make(chan struct{}, r.places)' 'make(chan struct{}, 100*r.places)' $P
muter "client inactif retarde l'arrêt" $F 'annuler := context.AfterFunc(ctx, func() { c.SetReadDeadline(time.Now()) })' 'annuler := func() {}' $P
muter "écoute sur tout le réseau" config.go 'ip.IsLoopback() ||' 'ip.IsValid() ||' .

# ---------- V0.1 : plusieurs services ----------
partie=V0.1
P=./internal/relais/
F=internal/relais/relais.go
muter "site sans limite de requêtes" internal/relais/route.go 'make(chan struct{}, s.Simultanees)' 'make(chan struct{}, 100*s.Simultanees)' $P
muter "place jamais rendue" $F 'defer func() { <-s.places }()' '' $P
muter "limite de corps du site ignorée (morceaux)" $F '&plafond{http1.Corps(br, n), max}' '&plafond{http1.Corps(br, n), 1<<40}' $P
muter "délai du site ignoré" $F 'delaiReponse.Do(func() { service.SetReadDeadline(time.Now().Add(s.Attente)) })' 'delaiReponse.Do(func() { service.SetReadDeadline(time.Now().Add(d.pause)) })' $P
muter "service muet attendu deux fois" $F 'if err == nil {' 'if true {' $P
partie=V0.1.1
muter "départ du client pas vu" $F 'b.ecrire == nil && parti(br)' 'b.ecrire == nil && false' $P
muter "requête entamée cache le départ" $F 'br.Peek(br.Buffered() + 1)' 'br.Peek(1); if err == nil { return false }' $P
partie=V0.1
P=.
F=config.go
muter "clé inconnue ignorée" $F 'json.RejectUnknownMembers(true)' 'json.RejectUnknownMembers(false)' $P
muter "aucun site accepté" $F 'if len(f.Sites) == 0 {' 'if false {' $P
muter "nom de site pas vérifié" $F 'if !nomDeSite.MatchString(nom) {' 'if false {' $P
muter "port zéro accepté" $F '|| n == 0' '|| n == 70000' $P
muter "service sans adresse accepté" $F ' || hote == ""' ' || hote == "x"' $P
muter "portier vers lui-même" $F 'if s.Vers == ecouter {' 'if false {' $P
muter "limites négatives acceptées" $F '*x.valeur < 0 || ' '' $P
muter "limites énormes acceptées" $F ' || *x.valeur > x.max' '' $P
muter "Ko pris pour des octets" $F 'int64(s.CorpsMaxKo) << 10' 'int64(s.CorpsMaxKo)' $P

# ---------- V0.2 : chemins, cookies, voisin de confiance ----------
partie=V0.2
P=./internal/relais/
F=internal/relais/route.go
muter "faux port accepté" $F 'avecPort && err != nil' 'avecPort && err == nil && false' $P
muter "majuscules dans Host refusées" $F 'hote = strings.ToLower(hote)' '_ = strings.ToLower(hote)' $P
muter "port du site ignoré" $F 'r.sites[hote]; ok {' 'r.sites[hote]; ok && false {' $P
muter "chemin court essayé d'abord" $F 'return len(b.debut) - len(a.debut)' 'return len(a.debut) - len(b.debut)' $P
muter "choix sur le chemin brut" $F 'strings.HasPrefix(lu, c.debut)' 'strings.HasPrefix(brut, c.debut)' $P
muter "chemin ambigu accepté" $F 'lu, err := cheminSur(brut)' 'lu, err := brut, error(nil)' $P
muter "barre cachée acceptée" $F 'strings.Contains(strings.ToLower(brut), "%2f") || ' '' $P
muter "antislash accepté" $F 'strings.Contains(lu, `\`) || ' '' $P
muter "double barre acceptée" $F ' || strings.Contains(lu, "//")' '' $P
muter "double encodage accepté" $F 'if strings.Contains(deuxFois, x) {' 'if strings.Contains(deuxFois, x) && x == "" {' $P
muter "point-virgule pas coupé" $F 'partie, _, _ = strings.Cut(partie, ";")' '' $P
muter "point seul accepté" $F 'partie == "." || ' '' $P
muter "deux points acceptés" $F ' || partie == ".."' '' $P
muter "contrôle encodé accepté" $F "if c < ' ' || c == 0x7f {" "if c < ' ' && c == 0x7f {" $P
muter "question perdue au renvoi" $F 'question = "?" + question' '_ = question' $P
F=internal/relais/entetes.go
muter "tout le monde est un voisin" $F 'return p.Contains(connecte)' 'return true' $P
muter "première adresse crue" $F 'dernier[strings.LastIndex(dernier, ",")+1:]' 'strings.Split(dernier, ",")[0]' $P
muter "premier en-tête cru" $F 'v[len(v)-1]' 'v[0]' $P
muter "zone acceptée" $F ' && a.Zone() == ""' '' $P
muter "proto quelconque transmis" $F 'len(v) == 1 && v[0] == "https"' 'len(v) == 1' $P
muter "mot de passe transmis" $F 's.SansBasic && c == "authorization"' 'false && c == "authorization"' $P
muter "jeton Bearer retiré" $F 'return strings.EqualFold(genre, "Basic")' 'return genre != ""' $P
muter "Basic en majuscules seulement" $F 'strings.EqualFold(genre, "Basic")' 'genre == "Basic"' $P
muter "cookie avec espace transmis" $F 'slices.Contains(noms, strings.TrimSpace(nom))' 'slices.Contains(noms, nom)' $P
muter "cookies pas triés" $F 'e = sansCookies(e, s.SansCookies)' '' $P
P=.
F=config.go
muter "cookie oublié sur un chemin" $F 'append(sous.SansCookies, s.SansCookies...)' 'append(sous.SansCookies, s.SansCookies[:0]...)' $P
muter "mot de passe oublié sur un chemin" $F 'sous.SansBasic = sous.SansBasic || s.SansBasic' '' $P
muter "chemin mal écrit accepté" $F 'if !debutDeChemin.MatchString(debut) {' 'if false {' $P
muter "chemins imbriqués ignorés" $F 'if len(sous.Chemins) > 0 {' 'if false {' $P
muter "nom de cookie pas vérifié" $F 'if !nomDeCookie.MatchString(c) {' 'if false {' $P

# ---------- V0.3 : journal et métriques ----------
partie=V0.3
P=./internal/relais/
F=internal/relais/relais.go
muter "client parti noté comme panne" $F 'a.Code = 499' 'a.Code = 502' $P
muter "code du service pas noté" $F 'a.Code = rep.Code' '' $P
muter "octets pas comptés" $F '*c.n += int64(n)' '' $P
muter "site refusé noté sans son chemin" internal/relais/route.go 'nouveauSite(nom+debut, sous)' 'nouveauSite(nom, sous)' $P
muter "cible refusée pas notée" internal/http1/tete.go 'return r, &Erreur{400, "cible mal formée"}' 'return Requete{}, &Erreur{400, "cible mal formée"}' $P
P=.
F=journal.go
muter "valeurs de l'adresse visibles" $F 'morceaux[i] = nom + "=REDACTED"' '_ = nom' $P
muter "jeton fini par = visible" $F 'strings.Trim(valeur, "=") != ""' 'strings.Trim(valeur, "=") != "x"' $P
muter "long jeton pris pour un nom" $F 'nomDeChamp.MatchString(nom)' 'nom != ""' $P
muter "morceau sans égal visible" $F 'morceaux[i] = "REDACTED"' 'morceaux[i] = m' $P
muter "ligne énorme" $F 's[:min(len(s), maxTexte)]' 's' $P
muter "octets non UTF-8 gardés" $F 'strings.ToValidUTF8(s[:min(len(s), maxTexte)], "\uFFFD")' 's[:min(len(s), maxTexte)]' $P
muter "journal lisible par tous" $F '0o600' '0o644' $P
muter "journal sans limite" $F 'if j.taille+n <= j.max {' 'if true {' $P
muter "ligne coupée pas terminée" $F "fin[0] != '\n' {" 'false {' $P
muter "lignes perdues pas comptées" $F 'j.perdues.Add(1)' '' $P
muter "faux fichier accepté" $F '!info.Mode().IsRegular()' 'false' $P
# Le verrou du journal n’est pas ici : sans lui, le test échoue une fois sur deux. C’est -race (verifier.sh) qui le garde.
F=metriques.go
muter "code inventé fait paniquer" $F 'min(a.Code/100, 5)' 'a.Code/100' $P
muter "paniers pas cumulés" $F 'cumul += c.paniers[i]' 'cumul = c.paniers[i]' $P
muter "chemin sans compteur" $F 'm.sites[nom+debut] = &compteur{}' '_ = debut' $P
muter "métriques ouvertes au réseau" config.go '(!ecouteSure(f.Metriques, f.ReseauPrive) || f.Metriques == f.Ecouter)' 'f.Metriques == f.Ecouter' $P

# ---------- V0.4 : conteneur et santé ----------
partie=V0.4
P=.
F=config.go
muter "IP privée sans l'option" $F 'prive && ip.IsPrivate()' 'ip.IsPrivate()' $P
muter "partout avec l'option" $F 'prive && ip.IsPrivate()' 'prive' $P
muter "page de santé pas vérifiée" $F 's.Sante != "" && !pageDeSante.MatchString(s.Sante)' 'false' $P
P=./internal/relais/
F=internal/relais/sante.go
muter "service en erreur noté debout" $F 'rep.Code > 399' 'rep.Code > 599' $P
muter "santé sans délai" $F 'c.SetDeadline(time.Now().Add(delai))' '' $P
muter "page de santé jamais demandée" $F '|| s.Sante == ""' '|| true' $P
muter "état jamais mis à jour" $F 's.debout.Swap(err == nil)' 's.debout.Swap(true)' $P
muter "chemins pas surveillés" $F 'f(c.site)' '_ = c' $P
muter "un seul contrôle" $F 'case <-time.After(r.delais.sante):' 'case <-time.After(time.Hour):' $P

wait
cat "$dossier"/*.verdict
problemes=$(cat "$dossier"/*.verdict | grep -vc '^DÉTECTÉE')
echo "Mutations à revoir : $problemes"
exit "$problemes"
