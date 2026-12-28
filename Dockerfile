FROM golang:1.27.5-alpine AS build
WORKDIR /femme
COPY go.mod go.sum ./
RUN go mod download
COPY openapi openapi
COPY cmd cmd
COPY internal internal
# Without cgo it is a static program, which needs no other files.
RUN CGO_ENABLED=0 go build -trimpath -o /femme/femme ./cmd/femme

FROM alpine:3
COPY --from=build /femme/femme /femme
# A new volume takes the owner of the directory it is mounted on.
RUN mkdir /data && chown 65534:65534 /data
ENV FEMME_SPOTIFY_STATE=/data/state.json
USER 65534:65534
ENV FEMME_LISTEN=0.0.0.0:5882
EXPOSE 5882
# femme has no handler for SIGTERM, so there is nothing to wait for.
STOPSIGNAL SIGKILL
# FEMME_COMMAND picks the part to run where a host cannot pass arguments. An argument wins over it.
ENTRYPOINT ["/bin/sh", "-c", "exec /femme \"${1:-${FEMME_COMMAND:-serve}}\"", "femme"]
