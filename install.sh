#!/usr/bin/env bash
set -euo pipefail

REPO="${MBOT_REPO:-htzserv/MBot}"
DATA_DIR="${MBOT_DATA:-/var/lib/mbot}"
PORT_ARG="${1:-}"
PORT="${PORT_ARG:-${MBOT_PORT:-2083}}"

if ! [[ "$PORT" =~ ^[0-9]+$ ]] || [ "$PORT" -lt 1 ] || [ "$PORT" -gt 65535 ]; then
  echo "[MBot] Error: invalid port '${PORT}'. Usage: install.sh [PORT]" >&2
  exit 1
fi

SCRIPT_SRC="${BASH_SOURCE[0]:-}"
REPO_DIR=""
if [ -n "$SCRIPT_SRC" ] && [ -f "$SCRIPT_SRC" ]; then
  CAND_DIR="$(cd "$(dirname "$SCRIPT_SRC")" && pwd)"
  if [ -f "${CAND_DIR}/go.mod" ] && [ -f "${CAND_DIR}/main.go" ]; then
    REPO_DIR="$CAND_DIR"
  fi
fi

detect_arch() {
  local m
  m="$(uname -m)"
  case "$m" in
    x86_64|amd64) echo "amd64" ;;
    aarch64|arm64) echo "arm64" ;;
    *)
      echo "[MBot] Unsupported CPU architecture: ${m}" >&2
      exit 1
      ;;
  esac
}

download_file() {
  local url="$1" dst="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 --retry-delay 2 -o "$dst" "$url"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "$dst" "$url"
  else
    echo "[MBot] Error: curl or wget is required." >&2
    exit 1
  fi
}

mkdir -p "$DATA_DIR"
chmod 750 "$DATA_DIR"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

if [ -n "$REPO_DIR" ] && command -v go >/dev/null 2>&1; then
  VERSION_STR="$(tr -d '[:space:]' < "${REPO_DIR}/VERSION" 2>/dev/null || echo "0.7.2.37")"
  SHA_FULL="$(git -C "$REPO_DIR" rev-parse HEAD 2>/dev/null || echo "")"
  BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "[MBot] Building from source v${VERSION_STR}${SHA_FULL:+ (${SHA_FULL:0:7})}..."
  (
    cd "$REPO_DIR"
    if [ ! -f go.sum ]; then go mod tidy; else go mod download; fi
    CGO_ENABLED=0 go build -trimpath \
      -ldflags="-s -w -X github.com/htzserv/MBot/internal/version.Current=${VERSION_STR} -X github.com/htzserv/MBot/internal/version.Commit=${SHA_FULL} -X github.com/htzserv/MBot/internal/version.BuildTime=${BUILD_TIME}" \
      -o "${TMP_DIR}/mbot" .
  )
else
  ARCH="$(detect_arch)"
  ASSET="mbot-linux-${ARCH}"
  BASE_URL="https://github.com/${REPO}/releases/latest/download"
  echo "[MBot] Downloading latest release (${ASSET}) from ${REPO}..."
  if download_file "${BASE_URL}/build-info.json" "${TMP_DIR}/build-info.json" 2>/dev/null; then
    echo "[MBot] Release info: $(cat "${TMP_DIR}/build-info.json")"
  fi
  download_file "${BASE_URL}/${ASSET}" "${TMP_DIR}/mbot"
  if ! download_file "${BASE_URL}/${ASSET}.sha256" "${TMP_DIR}/mbot.sha256"; then
    echo "[MBot] Error: failed to download mandatory SHA256 checksum (${ASSET}.sha256)." >&2
    exit 1
  fi
  EXPECTED="$(awk '{print $1}' "${TMP_DIR}/mbot.sha256" | tr 'A-F' 'a-f')"
  if [ "${#EXPECTED}" -ne 64 ]; then
    echo "[MBot] Error: invalid SHA256 checksum file." >&2
    exit 1
  fi
  if command -v sha256sum >/dev/null 2>&1; then
    ACTUAL="$(sha256sum "${TMP_DIR}/mbot" | awk '{print $1}' | tr 'A-F' 'a-f')"
  elif command -v shasum >/dev/null 2>&1; then
    ACTUAL="$(shasum -a 256 "${TMP_DIR}/mbot" | awk '{print $1}' | tr 'A-F' 'a-f')"
  else
    echo "[MBot] Error: sha256sum or shasum is required to verify binary integrity." >&2
    exit 1
  fi
  if [ "$EXPECTED" != "$ACTUAL" ]; then
    echo "[MBot] Error: SHA256 mismatch (expected ${EXPECTED}, got ${ACTUAL})" >&2
    exit 1
  fi
  echo "[MBot] SHA256 verified."
fi

if [ ! -s "${TMP_DIR}/mbot" ]; then
  echo "[MBot] Error: downloaded/built binary is empty." >&2
  exit 1
fi

install -m 755 "${TMP_DIR}/mbot" /usr/local/bin/.mbot.new
mv -f /usr/local/bin/.mbot.new /usr/local/bin/mbot
echo "[MBot] Installed binary to /usr/local/bin/mbot"

if command -v systemctl >/dev/null 2>&1; then
  cat >/etc/systemd/system/mbot.service <<EOF
[Unit]
Description=MBot Control Service
After=network.target

[Service]
Type=simple
Environment=MBOT_DATA=${DATA_DIR}
Environment=MBOT_PORT=${PORT}
ExecStart=/usr/local/bin/mbot serve --port ${PORT} --data ${DATA_DIR}
Restart=always
RestartSec=3
LimitNOFILE=65536
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=read-only

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable mbot.service >/dev/null 2>&1 || true
  systemctl restart mbot.service
  echo "[MBot] systemd service started (mbot.service) on port ${PORT}."
else
  echo "[MBot] Run with: /usr/local/bin/mbot serve --port ${PORT} --data ${DATA_DIR}"
fi
