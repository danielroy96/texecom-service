# syntax=docker/dockerfile:1
# texecom-service: Texecom alarm -> MQTT for Home Assistant, plus the panel gateway API.
# CI builds it and pushes ghcr.io/danielroy96/texecom-service; Komodo runs it on the lab VM
# (lab repo: stacks/texecom). Config is mounted at /config/config.yml; secrets come from env.

FROM golang:1.27.4-alpine3.24 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/texecom-service ./cmd/texecom-service \
 && mkdir -p /out/data

# Static binary on distroless: no shell, no package manager, runs as an unprivileged user.
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/texecom-service /texecom-service
# data_dir: the event log archive and config snapshots. Owned by the nonroot user, so a named
# volume mounted here starts out writable.
COPY --from=build --chown=65532:65532 /out/data /data
# The gateway API (only when GATEWAY_TOKEN is set)
EXPOSE 8710
ENTRYPOINT ["/texecom-service"]
