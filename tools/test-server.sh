#!/bin/bash
# Runs the server program's tests against a disposable identity engine.
# Needs docker, openssl, python3, Go, REVIEW_TEST_DATABASE_URL for a disposable
# PostgreSQL server, and REVIEW_TEST_IDENTITY_SOURCE, a checkout of
# GoreeCloud/identity. The engine is the upstream release that GoreeCloud
# Identity imports; Identity tests its own build with the same login check.
set -euo pipefail
: "${REVIEW_TEST_DATABASE_URL:?}" "${REVIEW_TEST_IDENTITY_SOURCE:?}"
ENGINE=quay.io/keycloak/keycloak:26.8.4@sha256:2fb894a2f22d48cecaf538fa7c552e6cbd8958dbd4f39f5c2718fbdf37778b17
work=$(mktemp -d)
name=review-identity-test-$$
trap 'docker rm -f "$name" > /dev/null 2>&1 || true; rm -rf "$work"' EXIT
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=localhost -addext 'subjectAltName=DNS:localhost' \
  -keyout "$work/tls.key" -out "$work/tls.crt" 2> /dev/null
# The engine runs as another user; both files last only for this run.
chmod 755 "$work"
chmod 644 "$work/tls.key" "$work/tls.crt"
password=$(openssl rand -hex 24)
(umask 077; printf 'KC_BOOTSTRAP_ADMIN_USERNAME=test-admin\nKC_BOOTSTRAP_ADMIN_PASSWORD=%s\n' "$password" > "$work/engine.env")
docker run -d --name "$name" --memory 2g -p 127.0.0.1::8443 --env-file "$work/engine.env" \
  -v "$work/tls.crt:/tls/tls.crt:ro" -v "$work/tls.key:/tls/tls.key:ro" "$ENGINE" \
  start-dev --https-certificate-file=/tls/tls.crt --https-certificate-key-file=/tls/tls.key > /dev/null
port=$(docker port "$name" 8443/tcp | head -1 | sed 's/.*://')
for _ in $(seq 120); do
  curl -fsS --cacert "$work/tls.crt" "https://localhost:$port/realms/master" > /dev/null 2>&1 && ready=1 && break
  sleep 1
done
[ "${ready:-}" ] || { docker logs --tail 30 "$name"; echo "The engine did not start." >&2; exit 1; }
export REVIEW_TEST_IDENTITY_URL="https://localhost:$port" REVIEW_TEST_IDENTITY_CA="$work/tls.crt" REVIEW_TEST_IDENTITY_PASSWORD="$password"
cd "$(dirname "$0")/../cmd/gc-review-server"
go vet ./...
go test -count=1 -v "$@" ./...
