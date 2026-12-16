package scheduler

import (
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/htzserv/MBot/internal/bot"
	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/netutil"
	"github.com/htzserv/MBot/internal/xui"
)

type Runner struct {
	store  *db.Store
	bot    *bot.Bot
	stopCh chan struct{}
}

func New(store *db.Store, tgBot *bot.Bot) *Runner {
	return &Runner{
		store:  store,
		bot:    tgBot,
		stopCh: make(chan struct{}),
	}
}

func (r *Runner) Stop() {
	select {
	case <-r.stopCh:
	default:
		close(r.stopCh)
	}
}

func (r *Runner) Start() {
	go func() {
		// Initial wait so bot finishes connecting
		select {
		case <-time.After(30 * time.Second):
		case <-r.stopCh:
			return
		}
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			r.tick()
			select {
			case <-ticker.C:
			case <-r.stopCh:
				return
			}
		}
	}()
}

func (r *Runner) tick() {
	st := r.store.GetSettings()

	// 1. Periodic 3X-UI Server Health Check + Offline/Recovery Alerts
	srvs, err := r.store.ListServers(true)
	if err == nil {
		for _, srv := range srvs {
			if !srv.Enabled {
				continue
			}
			prev := srv.Status
			cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
			_, perr := cli.ListInbounds()
			if perr != nil && st.SocksProxy != "" && netutil.IsProxyReachable(st.SocksProxy) {
				cliPx := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, st.SocksProxy)
				if _, errPx := cliPx.ListInbounds(); errPx == nil {
					perr = nil
				}
			}
			if perr != nil {
				_ = r.store.UpdateServerStatus(srv.ID, "offline", perr.Error())
				if st.AlertServerHealth && prev == "online" {
					r.bot.NotifySuperAdmins(fmt.Sprintf(
						"○ <b>هشدار قطع سرور 3X-UI:</b> %s\n▪ آدرس: <code>%s</code>\n▪ خطا: <code>%s</code>",
						srv.Name, srv.PanelURL, perr.Error(),
					))
				}
			} else {
				_ = r.store.UpdateServerStatus(srv.ID, "online", "")
				if st.AlertServerHealth && prev == "offline" {
					r.bot.NotifySuperAdmins(fmt.Sprintf(
						"● <b>سرور 3X-UI مجدداً آنلاین شد:</b> %s\n▪ آدرس: <code>%s</code>",
						srv.Name, srv.PanelURL,
					))
				}
			}
		}
	}

	// 2. 24-Hour Service Expiry Reminders
	if st.AlertExpiry24h {
		if ords, err := r.store.ListOrdersExpiringSoon(24 * 3600); err == nil {
			for _, o := range ords {
				hrsLeft := int(time.Until(time.Unix(o.ExpiresAt, 0)).Hours())
				if hrsLeft < 1 {
					hrsLeft = 1
				}
				r.bot.SendMessage(o.UserID, fmt.Sprintf(
					"! <b>یادآوری تمدید سرویس</b>\n────────────────────\n▪ سرویس <b>%s</b> (کد <code>%s</code>) حدود <b>%d ساعت</b> دیگر منقضی می‌شود.\nبرای تمدید فوری، از منوی «سرویس‌های من» روی سفارش بزنید.",
					o.ProductName, o.OrderCode, hrsLeft,
				))
				_ = r.store.MarkOrderExpiryNotified(o.ID)
			}
		}
	}

	// 3. Scheduled Auto-Backup to Telegram
	if st.AutoBackupHours > 0 && st.BotEnabled && st.BotToken != "" {
		lastStr := r.store.GetSettingRaw("last_auto_backup_at")
		lastTs, _ := strconv.ParseInt(lastStr, 10, 64)
		if time.Since(time.Unix(lastTs, 0)) >= time.Duration(st.AutoBackupHours)*time.Hour {
			if err := r.bot.SendDatabaseBackup(fmt.Sprintf("Auto %dh", st.AutoBackupHours)); err != nil {
				log.Printf("[scheduler] auto-backup failed: %v", err)
			} else {
				_ = r.store.SetSettingRaw("last_auto_backup_at", strconv.FormatInt(time.Now().Unix(), 10))
			}
		}
	}
}
