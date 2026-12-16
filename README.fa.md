<div align="center">

<p>
  <a href="README.md">🇺🇸 English</a> &nbsp;•&nbsp;
  <b>🇮🇷 فارسی</b>
</p>

<h1>MBot (نسخه v0.2.2)</h1>

<p dir="rtl">
  <b>ربات سبک و تک‌باینری فروش VPN و کالاهای دیجیتال با زبان Go + داشبورد MLicense NOC و وب‌اپ موبایل (PWA)</b><br/>
  طراحی‌شده اختصاصی برای <b>3X-UI</b>، <b>انبار دیجیتال (اکانت دیتاسنتر / VPS / لایسنس)</b> و <b>اکوسیستم MControl</b><br/>
  (لینوکس Ubuntu / Debian / RHEL · معماری <code>amd64</code> و <code>arm64</code>)
</p>

<p dir="ltr" align="center">
  <a href="https://github.com/htzserv/MBot/releases/latest"><img src="https://img.shields.io/github/v/release/htzserv/MBot?style=for-the-badge&label=RELEASE&color=0284c7" alt="Release" /></a>
  <a href="https://github.com/htzserv/MBot/releases"><img src="https://img.shields.io/github/downloads/htzserv/MBot/total?style=for-the-badge&logo=github&label=DOWNLOADS&color=0ea5e9" alt="Downloads" /></a>
  <img src="https://img.shields.io/badge/GO-1.22%2B-00ADD8?style=for-the-badge&logo=go&logoColor=white" alt="Go 1.22+" />
  <img src="https://img.shields.io/badge/ARCH-AMD64_%7C_ARM64-10b981?style=for-the-badge&logo=linux&logoColor=white" alt="AMD64 | ARM64" />
  <img src="https://img.shields.io/badge/STORAGE-SQLITE_WAL_%2B_AES256-6366f1?style=for-the-badge&logo=sqlite&logoColor=white" alt="SQLite WAL + AES-256-GCM" />
</p>

</div>

---

<div dir="rtl">

## نصب سریع (تک‌خطی)

این دستور به‌صورت خودکار معماری CPU سرور (`amd64` یا `arm64`) را تشخیص می‌دهد، آخرین نسخه MBot را در مسیر `/usr/local/bin/mbot` نصب می‌کند، پوشه دیتابیس `/var/lib/mbot` را می‌سازد و سرویس `mbot.service` را فعال می‌کند:

</div>

```bash
curl -fsSL https://raw.githubusercontent.com/htzserv/MBot/main/install.sh | sudo bash -s -- 2083
```

<div dir="rtl">

> برای تغییر پورت پیش‌فرض، عدد `2083` در انتهای دستور را به پورت دلخواه تغییر دهید.

پس از اتمام نصب، از مرورگر وارد پنل شوید و در صفحه اول نام کاربری و رمز عبور ادمین را بسازید:

| رابط کاربری | آدرس دسترسی |
| :--- | :--- |
| **داشبورد دسکتاپ (سبک MLicense NOC)** | `http://<SERVER-IP>:2083/` |
| **وب‌اپ موبایل (PWA شبیه MControl)** | `http://<SERVER-IP>:2083/app` |

---

## دانلود مستقیم فایل‌ها (GitHub Releases)

| معماری سرور | باینری مستقیم | فایل ZIP (برای آپدیت دستی در داشبورد) | هش SHA-256 |
| :--- | :--- | :--- | :--- |
| **لینوکس AMD64 (`x86_64`)** | [mbot-linux-amd64](https://github.com/htzserv/MBot/releases/latest/download/mbot-linux-amd64) | [mbot-linux-amd64.zip](https://github.com/htzserv/MBot/releases/latest/download/mbot-linux-amd64.zip) | [sha256](https://github.com/htzserv/MBot/releases/latest/download/mbot-linux-amd64.sha256) |
| **لینوکس ARM64 (`aarch64`)** | [mbot-linux-arm64](https://github.com/htzserv/MBot/releases/latest/download/mbot-linux-arm64) | [mbot-linux-arm64.zip](https://github.com/htzserv/MBot/releases/latest/download/mbot-linux-arm64.zip) | [sha256](https://github.com/htzserv/MBot/releases/latest/download/mbot-linux-arm64.sha256) |

### نصب دستی بدون اسکریپت

</div>

```bash
ARCH=$(case "$(uname -m)" in aarch64|arm64) echo arm64 ;; *) echo amd64 ;; esac)
sudo curl -fsSL "https://github.com/htzserv/MBot/releases/latest/download/mbot-linux-${ARCH}" -o /usr/local/bin/mbot
sudo chmod 755 /usr/local/bin/mbot
sudo mkdir -p /var/lib/mbot
sudo /usr/local/bin/mbot -port 2083 -data /var/lib/mbot
```

<div dir="rtl">

---

## امکانات کلیدی نسخه `v0.2.2`

* **تک‌باینری بسیار سبک (Go + SQLite WAL):** مصرف رم حدود ۲۰ تا ۴۰ مگابایت، بدون نیاز به PHP، MySQL، Nginx یا Cron بیرونی؛ تمام رمزهای سرورها، تنظیمات و آیتم‌های انبار دیجیتال با **AES-256-GCM** رمزنگاری می‌شوند.
* **پشتیبانی اختصاصی از 3X-UI + ویزارد هوشمند ۲ مرحله‌ای افزودن سرور:**
  1. **مرحله ۱:** ورود آدرس پنل (بدون `/` در انتها با هشدار زنده)، نام کاربری و رمز عبور / Secret API ← اتصال خودکار به 3X-UI و دریافت لیست اینباندها.
  2. **مرحله ۲:** قرار دادن یک کانفیگ نمونه (`vless://`، `vmess://`، `trojan://`، `ss://`، `hy2://`) یا لینک ساب ← استخراج خودکار آدرس پایه ساب (`sub_base_url`) و تطبیق هوشمند اینباندها.
* **فروشگاه چندمحصولی:**
  * **`vpn_3xui`:** ساخت خودکار کلاینت روی اینباندهای انتخاب‌شده 3X-UI (حجم، مدت، محدودیت IP) و ارسال فوری لینک اشتراک.
  * **`digital_stock`:** فروش خودکار **اکانت دیتاسنتر، لایسنس، سرور آماده یا فایل کانفیگ** از انبار رمزنگاری‌شده با تحویل آنی پس از پرداخت.
  * **`manual_service`:** سفارش‌های سفارشی (VPS یا تانل MControl) با دکمه تحویل دستی در داشبورد و ارسال مستقیم به تلگرام خریدار.
* **روش‌های پرداخت متمرکز (کارت‌به‌کارت + درگاه ارزی):**
  * **کارت‌به‌کارت:** ارسال رسید در ربات و تایید/رد تک‌کلیکی از تلگرام ادمین، داشبورد دسکتاپ یا وب‌اپ + وب‌هوک اختیاری تایید خودکار پیامک بانکی (`POST /api/payments/sms-webhook` با هدر `X-SMS-Key`).
  * **درگاه ارزی:** اتصال به **NOWPayments** با تایید امضای HMAC-SHA512 (`POST /api/payments/nowpayments-ipn`) + ولت دستی **USDT (TRC20 / TON)** + کیف پول داخلی کاربر.
* **آپدیتر داخلی (شبیه MControl):**
  * **آپدیت مستقیم از گیت‌هاب:** بررسی آخرین ریلیز، دانلود نسخه متناسب با CPU سرور، کنترل SHA-256 و ریستارت خودکار.
  * **آپدیت با آپلود فایل ZIP یا باینری:** آپلود مستقیم از داشبورد یا وب‌اپ همراه با **محافظ ELF** جهت جلوگیری از نصب باینری با معماری اشتباه.
* **هماهنگ با اکوسیستم MControl:** پشتیبانی بومی از پروکسی **SOCKS5 (`127.0.0.1:10808`)** برای عبور ترافیک تلگرام، درگاه ارزی و آپدیتر گیت‌هاب از اوتباند Xray پنل MControl روی سرورهای ایران.

---

## دستورات مدیریت سرویس (`systemd`)

</div>

```bash
# مشاهده وضعیت و نسخه
systemctl status mbot
mbot -version

# مشاهده لاگ زنده
journalctl -u mbot -f -n 50

# ریستارت یا توقف سرویس
systemctl restart mbot
systemctl stop mbot

# بکاپ دستی دیتابیس و کلید رمزنگاری (هر دو فایل با هم نگهداری شوند)
cp /var/lib/mbot/mbot.db /var/lib/mbot/.secret.key /root/
```

<div dir="rtl">

### پارامترها و متغیرهای محیطی

| پارامتر | متغیر محیطی | مقدار پیش‌فرض | توضیح |
| :--- | :--- | :--- | :--- |
| `-port` | `MBOT_PORT` | `2083` | پورت HTTP داشبورد، وب‌اپ و API |
| `-data` | `MBOT_DATA` | `/var/lib/mbot` | مسیر ذخیره دیتابیس `mbot.db` و کلید `.secret.key` |
| `-version` | — | `false` | نمایش نسخه فعلی و خروج |

---

## بیلد دستی از سورس

</div>

```bash
git clone https://github.com/htzserv/MBot.git
cd MBot
go mod tidy
go vet ./...
go test -race ./...
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o mbot .
./mbot -port 2083 -data ./data
```

<div dir="rtl">

## حذف کامل (Uninstall)

</div>

```bash
sudo systemctl disable --now mbot.service
sudo rm -f /etc/systemd/system/mbot.service /usr/local/bin/mbot
sudo systemctl daemon-reload
# اختیاری: حذف کامل دیتابیس و تنظیمات
# sudo rm -rf /var/lib/mbot
```

</div>
