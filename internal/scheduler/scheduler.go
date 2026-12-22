package scheduler

import (
	"fmt"
	"html"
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
	bots   *bot.Manager
	stopCh chan struct{}
}

func New(store *db.Store, bots *bot.Manager) *Runner {
	return &Runner{
		store:  store,
		bots:   bots,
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
	// 1. Periodic 3X-UI Server Health Check across all bots (alerts go to each server's own bot!)
	srvs, err := r.store.ListServers(0, true)
	if err == nil {
		for _, srv := range srvs {
			if !srv.Enabled {
				continue
			}
			st := r.store.GetBotSettings(srv.BotID)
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
					r.bots.NotifySuperAdmins(srv.BotID, fmt.Sprintf(
						"○ <b>هشدار قطع سرور 3X-UI:</b> %s\n▪ آدرس: <code>%s</code>\n▪ خطا: <code>%s</code>",
						html.EscapeString(srv.Name), html.EscapeString(srv.PanelURL), html.EscapeString(perr.Error()),
					))
				}
			} else {
				_ = r.store.UpdateServerStatus(srv.ID, "online", "")
				if st.AlertServerHealth && prev == "offline" {
					r.bots.NotifySuperAdmins(srv.BotID, fmt.Sprintf(
						"● <b>سرور 3X-UI مجدداً آنلاین شد:</b> %s\n▪ آدرس: <code>%s</code>",
						html.EscapeString(srv.Name), html.EscapeString(srv.PanelURL),
					))
				}
			}
		}
	}

	// 2. 24-Hour Service Expiry Reminders (routed via each order's own bot)
	if ords, err := r.store.ListOrdersExpiringSoon(24 * 3600); err == nil {
		for _, o := range ords {
			st := r.store.GetBotSettings(o.BotID)
			if !st.AlertExpiry24h {
				continue
			}
			hrsLeft := int(time.Until(time.Unix(o.ExpiresAt, 0)).Hours())
			if hrsLeft < 1 {
				hrsLeft = 1
			}
			r.bots.SendMessage(o.BotID, o.UserID, fmt.Sprintf(
				"! <b>یادآوری تمدید سرویس</b>\n────────────────────\n▪ سرویس <b>%s</b> (کد <code>%s</code>) حدود <b>%d ساعت</b> دیگر منقضی می‌شود.\nبرای تمدید فوری، از منوی «سرویس‌های من» روی سفارش بزنید.",
				html.EscapeString(o.ProductName), html.EscapeString(o.OrderCode), hrsLeft,
			))
			_ = r.store.MarkOrderExpiryNotified(o.ID)
		}
	}

	// 3. Scheduled Auto-Backup to Telegram (independent per bot)
	if botsList, berr := r.store.ListBots(false); berr == nil {
		for _, bi := range botsList {
			st := r.store.GetBotSettings(bi.ID)
			if st.AutoBackupHours <= 0 || !st.BotEnabled || st.BotToken == "" {
				continue
			}
			key := fmt.Sprintf("last_auto_backup_bot_%d", bi.ID)
			lastStr := r.store.GetSettingRaw(key)
			lastTs, _ := strconv.ParseInt(lastStr, 10, 64)
			if lastTs == 0 {
				_ = r.store.SetSettingRaw(key, strconv.FormatInt(time.Now().Unix(), 10))
				continue
			}
			if time.Since(time.Unix(lastTs, 0)) >= time.Duration(st.AutoBackupHours)*time.Hour {
				var berr error
				reason := fmt.Sprintf("Auto %dh", st.AutoBackupHours)
				if bi.IsMaster || bi.ID == 1 {
					berr = r.bots.SendDatabaseBackup(bi.ID, reason)
				} else {
					berr = r.bots.SendBotJSONBackup(bi.ID, reason)
				}
				if berr != nil {
					log.Printf("[scheduler] bot #%d auto-backup failed: %v", bi.ID, berr)
				} else {
					_ = r.store.SetSettingRaw(key, strconv.FormatInt(time.Now().Unix(), 10))
				}
			}
		}
	}
}
