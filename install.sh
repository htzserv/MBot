#!/usr/bin/env bash
set -euo pipefail

REPO="${MBOT_REPO:-htzserv/MBot}"
PORT="${1:-2083}"
DATA_DIR="/var/lib/mbot"
BIN="/usr/local/bin/mbot"
SERVICE="/etc/systemd/system/mbot.service"

if [[ "$(id -u)" -ne 0 ]]; then
  echo "Run as root: sudo bash install.sh [port]" >&2
  exit 1
fi

case "$(uname -m)" in
  aarch64|arm64) ARCH="arm64" ;;
  *)             ARCH="amd64" ;;
esac

echo "[MBot] Detected architecture: linux/${ARCH}"
mkdir -p "$DATA_DIR" /usr/local/bin

DL_URL="https://github.com/${REPO}/releases/latest/download/mbot-linux-${ARCH}"
TMP_BIN="${BIN}.new"
echo "[MBot] Downloading from ${DL_URL} ..."
curl -fsSL "$DL_URL" -o "$TMP_BIN"
chmod 755 "$TMP_BIN"
mv -f "$TMP_BIN" "$BIN"

cat > /usr/local/bin/mbot-cli <<'CLIWRAP'
#!/usr/bin/env bash
exec /usr/local/bin/mbot menu "$@"
CLIWRAP
chmod 755 /usr/local/bin/mbot-cli

cat > "$SERVICE" <<EOF
[Unit]
Description=MBot — Lightweight Go VPN & Digital Shop Bot + NOC Dashboard
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=${BIN} -port ${PORT} -data ${DATA_DIR}
Restart=always
RestartSec=3
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable mbot.service
systemctl restart mbot.service
IP=$(curl -fsSL -4 --max-time 4 https://api.ipify.org 2>/dev/null || hostname -I | awk '{print $1}')
echo ""
echo "[MBot] Installed & running!"
echo "  Desktop NOC Dashboard : http://${IP}:${PORT}/"
echo "  Mobile Web App (PWA)  : http://${IP}:${PORT}/app"
echo "  Interactive CLI Menu  : sudo mbot  (or: mbot-cli / mbot menu)"
