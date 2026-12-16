<div align="center">

<p>
  <b>🇺🇸 English</b> &nbsp;•&nbsp;
  <a href="README.fa.md">🇮🇷 فارسی</a>
</p>

<h1>MBot (v0.2.3)</h1>

<p>
  <b>Lightweight Single-Binary Go VPN &amp; Digital Store Bot + MLicense NOC Dashboard &amp; Mobile Web App (PWA)</b><br/>
  Built natively for <b>3X-UI</b>, <b>Digital Stock (Datacenter Accounts / VPS / Licenses)</b>, and the <b>MControl Ecosystem</b><br/>
  (Linux Ubuntu / Debian / RHEL · <code>amd64</code> &amp; <code>arm64</code>)
</p>

<p>
  <a href="https://github.com/htzserv/MBot/releases/latest"><img src="https://img.shields.io/github/v/release/htzserv/MBot?style=for-the-badge&label=RELEASE&color=0284c7" alt="Release" /></a>
  <a href="https://github.com/htzserv/MBot/releases"><img src="https://img.shields.io/github/downloads/htzserv/MBot/total?style=for-the-badge&logo=github&label=DOWNLOADS&color=0ea5e9" alt="Downloads" /></a>
  <img src="https://img.shields.io/badge/GO-1.22%2B-00ADD8?style=for-the-badge&logo=go&logoColor=white" alt="Go 1.22+" />
  <img src="https://img.shields.io/badge/ARCH-AMD64_%7C_ARM64-10b981?style=for-the-badge&logo=linux&logoColor=white" alt="AMD64 | ARM64" />
  <img src="https://img.shields.io/badge/STORAGE-SQLITE_WAL_%2B_AES256-6366f1?style=for-the-badge&logo=sqlite&logoColor=white" alt="SQLite WAL + AES-256-GCM" />
</p>

</div>

---

## Quick Install (One-Line)

Installs the matching `amd64` or `arm64` static binary to `/usr/local/bin/mbot`, creates `/var/lib/mbot`, and registers `mbot.service` under `systemd`:

```bash
curl -fsSL https://raw.githubusercontent.com/htzserv/MBot/main/install.sh | sudo bash -s -- 2083
```

> Replace `2083` with any custom port you prefer.

After installation finishes, open your browser:

| Interface | URL |
| :--- | :--- |
| **Desktop NOC Dashboard (MLicense Style)** | `http://<SERVER-IP>:2083/` |
| **Mobile Web App (MControl PWA Style)** | `http://<SERVER-IP>:2083/app` |

---

## Direct Binary & ZIP Downloads

| Architecture | Direct Binary | ZIP Package (for Web Updater) | SHA-256 |
| :--- | :--- | :--- | :--- |
| **Linux AMD64 (`x86_64`)** | [mbot-linux-amd64](https://github.com/htzserv/MBot/releases/latest/download/mbot-linux-amd64) | [mbot-linux-amd64.zip](https://github.com/htzserv/MBot/releases/latest/download/mbot-linux-amd64.zip) | [sha256](https://github.com/htzserv/MBot/releases/latest/download/mbot-linux-amd64.sha256) |
| **Linux ARM64 (`aarch64`)** | [mbot-linux-arm64](https://github.com/htzserv/MBot/releases/latest/download/mbot-linux-arm64) | [mbot-linux-arm64.zip](https://github.com/htzserv/MBot/releases/latest/download/mbot-linux-arm64.zip) | [sha256](https://github.com/htzserv/MBot/releases/latest/download/mbot-linux-arm64.sha256) |

### Manual Install from Binary

```bash
ARCH=$(case "$(uname -m)" in aarch64|arm64) echo arm64 ;; *) echo amd64 ;; esac)
sudo curl -fsSL "https://github.com/htzserv/MBot/releases/latest/download/mbot-linux-${ARCH}" -o /usr/local/bin/mbot
sudo chmod 755 /usr/local/bin/mbot
sudo mkdir -p /var/lib/mbot
sudo /usr/local/bin/mbot -port 2083 -data /var/lib/mbot
```

---

## Core Features

* **Single Static Binary (~20–40 MB RAM):** Written in Go with embedded web UIs (`embed.FS`), SQLite WAL storage, and AES-256-GCM encryption for credentials and stock items. No PHP, MySQL, Nginx, or external Cron required.
* **3X-UI Native + Smart 2-Step Server Wizard:**
  1. **Step 1:** Enter Panel URL (strictly without trailing `/`, with live validator), Username, and Password / Secret API to authenticate and fetch live inbounds.
  2. **Step 2:** Paste any sample config (`vless://`, `vmess://`, `trojan://`, `ss://`, `hy2://`) or subscription link — MBot extracts `sub_base_url` automatically and matches the right inbounds.
* **Multi-Product Catalog:**
  * `vpn_3xui` — Automated client provisioning on 3X-UI with traffic limit, expiry days, IP limit, and instant subscription link delivery.
  * `digital_stock` — Instant automated delivery of datacenter accounts, licenses, ready VPS logins, or configs from encrypted stock.
  * `manual_service` — Custom VPS / MControl tunnel orders with 1-click admin delivery to Telegram.
* **Focused Payments (Card-to-Card + Crypto):**
  * **Card-to-Card:** Receipt submission in Telegram, 1-click Approve / Reject in Telegram, Desktop Dashboard, and Mobile Web App — plus optional **Bank SMS Auto-Approve Webhook** (`POST /api/payments/sms-webhook`, header `X-SMS-Key`).
  * **Crypto Gateway:** Hosted **NOWPayments** checkout with HMAC-SHA512 IPN verification (`POST /api/payments/nowpayments-ipn`), manual **USDT (TRC20 / TON)** wallet fallback, and internal user wallet balance.
* **Built-in Self-Updater (MControl Style):**
  * **1-Click GitHub Update:** Pulls the latest release matching your CPU (`amd64` / `arm64`), checks SHA-256, replaces the binary atomically, and restarts cleanly via `systemd`.
  * **Manual ZIP / Binary Upload:** Upload a `.zip` or raw Linux binary directly in the Dashboard or Web App with strict ELF CPU-architecture validation.
* **MControl Ecosystem Ready:** Built-in SOCKS5 proxy support (`127.0.0.1:10808`) to route Telegram Bot API, Crypto API, and GitHub Updater through MControl Xray Outbound on Iran servers.

---

## Service Management (`systemd`)

```bash
# Check status & version
systemctl status mbot
mbot -version

# Live logs
journalctl -u mbot -f -n 50

# Restart / Stop
systemctl restart mbot
systemctl stop mbot

# Backup database & encryption key (keep BOTH files together)
cp /var/lib/mbot/mbot.db /var/lib/mbot/.secret.key /root/
```

### CLI Flags & Environment Variables

| Flag | Env Variable | Default | Description |
| :--- | :--- | :--- | :--- |
| `-port` | `MBOT_PORT` | `2083` | HTTP listen port for Dashboard, Web App & API |
| `-data` | `MBOT_DATA` | `/var/lib/mbot` | Directory for `mbot.db` and `.secret.key` |
| `-version` | — | `false` | Print MBot version and exit |

---

## Build from Source

```bash
git clone https://github.com/htzserv/MBot.git
cd MBot
go mod tidy
go vet ./...
go test -race ./...
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o mbot .
./mbot -port 2083 -data ./data
```

## Uninstall

```bash
sudo systemctl disable --now mbot.service
sudo rm -f /etc/systemd/system/mbot.service /usr/local/bin/mbot
sudo systemctl daemon-reload
# Optional: remove database & settings
# sudo rm -rf /var/lib/mbot
```
