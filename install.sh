#!/usr/bin/env bash
set -euo pipefail

REPO="${MBOT_REPO:-htzserv/MBot}"
PORT="2083"
DATA_DIR="/var/lib/mbot"
BIN="/usr/local/bin/mbot"
SERVICE="/etc/systemd/system/mbot.service"

if [[ "$(id -u)" -ne 0 ]]; then
  echo "Run as root: curl -fsSL https://raw.githubusercontent.com/htzserv/MBot/main/install.sh | sudo bash" >&2
  exit 1
fi

case "$(uname -m)" in
  aarch64|arm64) ARCH="arm64" ;;
  *)             ARCH="amd64" ;;
esac

# Clear screen immediately
printf "\033[H\033[2J\033[3J"

VER="v0.7.0.11"
IP="detecting..."

draw_ui() {
  local pct="$1"
  local step="$2"
  local filled=$(( pct * 30 / 100 ))
  local empty=$(( 30 - filled ))
  local bar_fill bar_empty
  bar_fill=$(printf "%${filled}s" "" | tr ' ' '#')
  bar_empty=$(printf "%${empty}s" "" | tr ' ' '-')

  printf "\033[H\033[2J\033[3J"
  printf "\033[1;97m╔══════════════════════════════════════════════════╗\033[0m\n"
  printf "\033[1;97m║            MBot Installer (%-10s)           ║\033[0m\n" "${VER}"
  printf "\033[1;97m╚══════════════════════════════════════════════════╝\033[0m\n"
  printf "\033[97m  Version   : %s\033[0m\n" "${VER}"
  printf "\033[97m  Server IP : %s\033[0m\n" "${IP}"
  printf "\033[97m  Arch/Port : linux/%s | Port %s\033[0m\n\n" "${ARCH}" "${PORT}"
  printf "\033[1;36m  [%s%s] %3d%%\033[0m\n" "${bar_fill}" "${bar_empty}" "${pct}"
  printf "\033[97m  %s\033[0m\n" "${step}"
}

draw_ui 10 "Detecting server IP & latest release..."
IP=$(curl -fsSL -4 --max-time 4 https://api.ipify.org 2>/dev/null || hostname -I | awk '{print $1}')
IP="${IP:-127.0.0.1}"
LATEST_VER=$(curl -fsSL --max-time 5 "https://api.github.com/repos/${REPO}/releases/latest" 2>/dev/null | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n1 || true)
if [[ -n "${LATEST_VER}" ]]; then
  VER="${LATEST_VER}"
fi

draw_ui 25 "Preparing directories & stopping old instance..."
mkdir -p "$DATA_DIR" /usr/local/bin
systemctl stop mbot.service >/dev/null 2>&1 || true

draw_ui 45 "Downloading MBot ${VER} (linux/${ARCH})..."
DL_URL="https://github.com/${REPO}/releases/latest/download/mbot-linux-${ARCH}"
TMP_BIN="${BIN}.new"
curl -fsSL "$DL_URL" -o "$TMP_BIN"
chmod 755 "$TMP_BIN"
mv -f "$TMP_BIN" "$BIN"

draw_ui 65 "Installing CLI shortcut & systemd service on port ${PORT}..."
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

draw_ui 80 "Opening firewall port ${PORT}/tcp (if active)..."
if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -qi "Status: active"; then
  ufw allow "${PORT}/tcp" >/dev/null 2>&1 || true
fi
if command -v firewall-cmd >/dev/null 2>&1 && systemctl is-active --quiet firewalld 2>/dev/null; then
  firewall-cmd --permanent --add-port="${PORT}/tcp" >/dev/null 2>&1 || true
  firewall-cmd --reload >/dev/null 2>&1 || true
fi

draw_ui 90 "Starting mbot.service & verifying panel..."
systemctl daemon-reload
systemctl enable mbot.service >/dev/null 2>&1
systemctl restart mbot.service

# Wait up to 10s for panel to actually respond on 127.0.0.1:2083
SCHEME="http"
if [[ -f "${DATA_DIR}/tls.crt" && -f "${DATA_DIR}/tls.key" ]]; then
  SCHEME="https"
fi
PANEL_UP=0
for _ in $(seq 1 10); do
  if curl -fsSk --max-time 2 "${SCHEME}://127.0.0.1:${PORT}/api/meta" >/dev/null 2>&1; then
    PANEL_UP=1
    break
  fi
  sleep 1
done

INST_VER=$("$BIN" -version 2>/dev/null | awk '{print $2}' || echo "${VER}")
VER="${INST_VER}"

if [[ "$PANEL_UP" -eq 1 ]]; then
  draw_ui 100 "Installation completed successfully!"
  echo ""
  printf "\033[1;32m  [OK] MBot is running and reachable on port %s!\033[0m\n\n" "${PORT}"
  printf "\033[97m  Version               : %s\033[0m\n" "${INST_VER}"
  printf "\033[97m  Server IP             : %s\033[0m\n" "${IP}"
  printf "\033[97m  Web Dashboard         : %s://%s:%s/\033[0m\n" "${SCHEME}" "${IP}" "${PORT}"
  printf "\033[97m  Mobile Web App (PWA)  : %s://%s:%s/app\033[0m\n" "${SCHEME}" "${IP}" "${PORT}"
  printf "\033[97m  Interactive CLI Menu  : sudo mbot\033[0m\n\n"
else
  draw_ui 100 "Installed, but panel did not respond on port ${PORT}!"
  echo ""
  printf "\033[1;31m  [WARN] mbot.service did not respond on %s://127.0.0.1:%s/api/meta\033[0m\n" "${SCHEME}" "${PORT}"
  printf "\033[97m  Recent service logs:\033[0m\n"
  journalctl -u mbot.service -n 15 --no-pager || true
  echo ""
fi
