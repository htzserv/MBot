#!/usr/bin/env bash
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DATA_DIR="${MBOT_DATA:-/var/lib/mbot}"
PORT="${MBOT_PORT:-2083}"
VERSION_STR="$(tr -d '[:space:]' < "${REPO_DIR}/VERSION" 2>/dev/null || echo "0.7.2.10")"

echo "[MBot] Installing v${VERSION_STR}..."
mkdir -p "$DATA_DIR"
chmod 750 "$DATA_DIR"

if command -v go >/dev/null 2>&1; then
  (
    cd "$REPO_DIR"
    go mod tidy
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X github.com/htzserv/MBot/internal/version.Current=${VERSION_STR}" -o /usr/local/bin/mbot .
  )
  chmod 755 /usr/local/bin/mbot
  echo "[MBot] Installed binary to /usr/local/bin/mbot"
else
  echo "[MBot] Go toolchain not found; install Go 1.22+ or place prebuilt binary at /usr/local/bin/mbot"
fi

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

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable mbot.service
  echo "[MBot] systemd service configured (mbot.service). Start with: systemctl restart mbot.service"
fi
