# MBot (Go Edition) — v0.1.0

Lightweight, single-binary **Go + SQLite** Telegram shop & management system engineered for the **MControl** ecosystem.

## Core Features
- **Single Static Binary (AMD64 & ARM64):** ~20–40MB RAM, SQLite WAL + AES-256-GCM encrypted credentials, embedded web assets, zero external PHP/MySQL/Nginx dependencies.
- **3X-UI Focused + Smart 2-Step Server Wizard:** Enforces URL without trailing `/`, auto-authenticates to 3X-UI, parses a sample config or subscription link to extract `sub_base_url` and auto-match inbounds.
- **Multi-Product Catalog:**
  - `vpn_3xui` — Automated client provisioning on 3X-UI.
  - `digital_stock` — Instant auto-delivery of datacenter accounts, VPS credentials, licenses, or ready configs from encrypted stock.
  - `manual_service` — Custom VPS / MControl tunnel orders fulfilled by admin.
- **Focused Payments:**
  - **Card-to-Card** with 1-click approve/reject in Dashboard, Mobile Web App, and Telegram — plus an optional **Bank SMS Auto-Approve Webhook** (`POST /api/payments/sms-webhook`).
  - **Crypto Gateway (NOWPayments + Manual USDT)** with HMAC-SHA512 IPN verification and user wallet balance.
- **Dual UI:** MLicense NOC Desktop Dashboard (`/`) + MControl-style Mobile Web App PWA (`/app`).
- **Built-in Updater:** 1-click GitHub Releases update + manual binary/ZIP upload with ELF CPU-architecture guard (`amd64` / `arm64`) and atomic restart.
- **MControl Ecosystem Ready:** Optional SOCKS5 proxy routing (`127.0.0.1:10808`) for Telegram API, GitHub Updater, and Crypto API.

## Quick Build & Run
```bash
go mod tidy
go vet ./...
go test ./...
go build -o mbot .
./mbot -port 2083 -data ./data
```
