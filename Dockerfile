# Image Docker de portier, en deux étapes : l'image officielle de Go compile un binaire statique, puis l'image finale part
# de « scratch » (vide) et ne contient que ce binaire.
# Construite, testée et publiée par la CI (.github/workflows/ci.yml) ; à la main : docker build -t portier .

# La même version de Go que go.mod, épinglée par son empreinte (digest).
FROM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/portier .

FROM scratch
COPY --from=build /out/portier /portier
# 65534 = « nobody », sans aucun droit. En nombre : « scratch » n'a pas de /etc/passwd.
USER 65534:65534
ENTRYPOINT ["/portier"]
# La configuration dépend de la machine : elle se monte ici, en lecture seule (voir le README).
CMD ["-config", "/etc/portier/portier.json"]
