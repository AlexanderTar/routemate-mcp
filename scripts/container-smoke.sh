#!/bin/sh
# Container smoke: boot the image the way Railway does — a named volume at
# /data with the image default ROUTEMATE_DB — and check the health probe.
# The volume is seeded root-owned and non-empty first, because that is what
# Railway mounts; a fresh empty volume would let Docker copy the image's
# /data ownership in and hide the permission bug. The container runs as
# --user 0, standing in for the RAILWAY_RUN_UID=0 service variable the
# runbook prescribes. Only /healthz gates the result: /readyz reaches the
# live backend, so it stays informational and never fails CI on backend
# weather.
set -eu

image="${1:?usage: container-smoke.sh IMAGE}"
port="${SMOKE_PORT:-18080}"
key="0123456789abcdef0123456789abcdef"
vol="routemate-smoke-$$"

docker volume create "${vol}" >/dev/null
# Seed the volume the way Railway leaves it: non-empty and root-owned, so
# no image ownership is copied in at mount time. The golang image is the
# Dockerfile's own build stage, so it is already present after docker build.
docker run --rm -v "${vol}:/data" golang:1.27.1-bookworm \
  sh -c 'mkdir -p /data/lost+found && chown -R 0:0 /data && chmod 700 /data' >/dev/null
cid=$(docker run -d --rm --user 0 -p "127.0.0.1:${port}:8080" \
  -v "${vol}:/data" \
  -e PORT=8080 \
  -e "ROUTEMATE_BASE_URL=http://127.0.0.1:${port}" \
  -e "TFL_APP_KEY=${key}" \
  -e ROUTEMATE_FIREBASE_PROJECT=smoke \
  -e ROUTEMATE_FIREBASE_API_KEY=smoke \
  -e ROUTEMATE_RESEND_API_KEY=smoke \
  -e ROUTEMATE_RESEND_FROM=smoke@example.com \
  -e ROUTEMATE_STRIPE_SECRET_KEY=sk_test_smoke \
  -e ROUTEMATE_STRIPE_WEBHOOK_SECRET=whsec_smoke \
  -e "ROUTEMATE_TOKEN_KEY=${key}" \
  "${image}")
trap 'docker rm -f "${cid}" >/dev/null 2>&1; docker volume rm "${vol}" >/dev/null 2>&1' EXIT INT TERM

tries=0
until curl -fsS "http://127.0.0.1:${port}/healthz" >/dev/null 2>&1; do
  tries=$((tries + 1))
  if [ "${tries}" -ge 30 ]; then
    echo "smoke: /healthz never answered" >&2
    docker logs "${cid}" >&2 || true
    exit 1
  fi
  sleep 1
done
curl -fsS "http://127.0.0.1:${port}/healthz"
echo
curl -fsS -o /dev/null -w "readyz: %{http_code}\n" "http://127.0.0.1:${port}/readyz" || true
echo "smoke: ${image} ok"
