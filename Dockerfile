# RouteMate on Railway: one service from this Dockerfile. The build is
# static (modernc SQLite is pure Go), so the runtime is distroless and
# runs as nonroot by default. Secrets arrive as service variables, never
# in the image.
# Railway volumes are ext4 block volumes mounted root-owned: a non-root
# process cannot write them. Railway therefore runs this service as root
# via RAILWAY_RUN_UID=0 (set in the runbook), still distroless with no
# shell. The chown below only covers the empty-volume copy-up case for
# local runs; it does not make a root-owned Railway volume writable.
FROM golang:1.27.4-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/routemate ./cmd/routemate
RUN mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/routemate /routemate
COPY --from=build --chown=65532:65532 /out/data /data
EXPOSE 8080
ENV PORT=8080 ROUTEMATE_DB=/data/routemate.db
USER nonroot:nonroot
ENTRYPOINT ["/routemate", "serve", "--hosted"]
