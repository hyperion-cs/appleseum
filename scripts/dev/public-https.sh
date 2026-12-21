#!/usr/bin/env bash
set -euo pipefail

HTTPS_PORT="${HTTPS_PORT:-8443}"
HTTP_PORT="${HTTP_PORT:-8080}"

die() { echo "error: $*" >&2; exit 1; }

usage() {
  cat <<'EOF'
Usage: scripts/dev/public-https.sh [--https-port PORT] [--http-port PORT]

Starts a local Docker nginx:alpine https reverse proxy for testing --public mode.
Supports Linux and macOS.

Options:
  --https-port PORT  https listen port on localhost (default: 8443, env: HTTPS_PORT)
  --http-port PORT   Upstream Appleseum http port on host (default: 8080, env: HTTP_PORT)
  -h, --help         Show this help

Example:
  ./scripts/dev/public-https.sh
  # Open https://localhost:8443 while Appleseum runs with:
  #   appleseum --snapshot --public
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --https-port|--http-port)
      [[ $# -ge 2 ]] || die "$1 requires a value"
      [[ "$1" == --https-port ]] && HTTPS_PORT="$2" || HTTP_PORT="$2"
      shift 2
      ;;
    --https-port=*) HTTPS_PORT="${1#*=}"; shift ;;
    --http-port=*)  HTTP_PORT="${1#*=}"; shift ;;
    -h|--help)      usage; exit 0 ;;
    *)              usage >&2; die "unknown option: $1" ;;
  esac
done

for spec in "https:$HTTPS_PORT" "http:$HTTP_PORT"; do
  val="${spec#*:}"
  [[ "$val" =~ ^[1-9][0-9]*$ ]] && (( val <= 65535 )) || die "invalid ${spec%%:*} port: $val (expected 1..65535)"
done

case "$(uname -s)" in
  Darwin) LISTEN_ADDR="0.0.0.0"; UPSTREAM="host.docker.internal:${HTTP_PORT}"; DOCKER_NET_ARGS=(-p "127.0.0.1:${HTTPS_PORT}:${HTTPS_PORT}") ;;
  Linux)  LISTEN_ADDR="127.0.0.1"; UPSTREAM="127.0.0.1:${HTTP_PORT}"; DOCKER_NET_ARGS=(--network host) ;;
  *)      die "unsupported OS: $(uname -s) (supported: Linux, macOS)" ;;
esac

command -v docker >/dev/null 2>&1 || die "docker is required in PATH"
docker info >/dev/null 2>&1 || die "docker daemon is not running"

if command -v mkcert >/dev/null 2>&1; then
  CERT_PROVIDER="mkcert"
elif command -v openssl >/dev/null 2>&1; then
  CERT_PROVIDER="openssl"
else
  die "mkcert or openssl is required to generate a localhost TLS certificate"
fi

CERT_DIR="${XDG_CACHE_HOME:-$HOME/.cache}/appleseum-dev-https"
CERT_FILE="${CERT_DIR}/cert.pem"
KEY_FILE="${CERT_DIR}/key.pem"
PROVIDER_FILE="${CERT_DIR}/provider"

ensure_cert() {
  mkdir -p "$CERT_DIR"
  chmod 700 "$CERT_DIR"
  if [[ -f "$CERT_FILE" && -f "$KEY_FILE" && -f "$PROVIDER_FILE" && "$(<"$PROVIDER_FILE")" == "$CERT_PROVIDER" ]]; then
    if ! command -v openssl >/dev/null 2>&1 || openssl x509 -checkend 86400 -noout -in "$CERT_FILE" >/dev/null 2>&1; then
      return
    fi
  fi
  echo "Generating localhost certificate with ${CERT_PROVIDER}..."
  if [[ "$CERT_PROVIDER" == "mkcert" ]]; then
    mkcert -cert-file "$CERT_FILE" -key-file "$KEY_FILE" localhost 127.0.0.1 >/dev/null
  else
    local err
    if ! err="$(openssl req -x509 -newkey rsa:2048 -nodes -keyout "$KEY_FILE" -out "$CERT_FILE" \
      -days 30 -subj /CN=localhost -addext "subjectAltName=DNS:localhost,IP:127.0.0.1" 2>&1 >/dev/null)"; then
      die "openssl failed: ${err}"
    fi
  fi
  chmod 600 "$KEY_FILE"
  chmod 644 "$CERT_FILE"
  printf '%s\n' "$CERT_PROVIDER" > "$PROVIDER_FILE"
}

ensure_cert

RUN_DIR="$(mktemp -d /tmp/appleseum-dev-https.XXXXXX)"
CONTAINER_NAME="appleseum-dev-https-$$"
cleanup() {
  docker rm -f "$CONTAINER_NAME" >/dev/null 2>&1 || true
  rm -rf "$RUN_DIR"
}
trap cleanup EXIT

cat <<EOF > "${RUN_DIR}/nginx.conf"
events {}
http {
  access_log off;
  server {
    listen ${LISTEN_ADDR}:${HTTPS_PORT} ssl;
    ssl_certificate /certs/cert.pem;
    ssl_certificate_key /certs/key.pem;
    client_max_body_size 0;
    location / {
      proxy_pass http://${UPSTREAM};
      proxy_http_version 1.1;
      proxy_set_header Host \$http_host;
      proxy_buffering off;
      proxy_request_buffering off;
      proxy_read_timeout 3600s;
    }
  }
}
EOF

echo "Public https proxy: https://localhost:${HTTPS_PORT} -> http://127.0.0.1:${HTTP_PORT} (${CERT_PROVIDER})"
echo "Press Ctrl+C to stop."

docker run --rm --init --name "$CONTAINER_NAME" \
  "${DOCKER_NET_ARGS[@]}" \
  -v "${RUN_DIR}/nginx.conf:/etc/nginx/nginx.conf:ro" \
  -v "${CERT_DIR}:/certs:ro" \
  nginx:alpine
