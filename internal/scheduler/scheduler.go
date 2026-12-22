package scheduler

import (
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"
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
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		tickIdx := 0
		for {
			r.tick(tickIdx)
			tickIdx++
			select {
			case <-ticker.C:
			case <-r.stopCh:
				return
			}
		}
	}()
}

func formatBackupInterval(mins int) string {
	if mins < 60 {
		return fmt.Sprintf("Auto %dm", mins)
	}
	if mins%60 == 0 {
		return fmt.Sprintf("Auto %dh", mins/60)
	}
	return fmt.Sprintf("Auto %dm", mins)
}

func (r *Runner) tick(tickIdx int) {
	// 1. Periodic 3X-UI Server Health Check & Low-Traffic Alerts (every 5 minutes)
	if tickIdx%5 == 0 {
		srvs, err := r.store.ListServers(0, true)
		if err == nil {
			for _, srv := range srvs {
				if !srv.Enabled {
					continue
				}
				st := r.store.GetBotSettings(srv.BotID)
				prev := srv.Status
				cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
				activeCli := cli
				_, perr := cli.ListInbounds()
				if perr != nil && st.SocksProxy != "" && netutil.IsProxyReachable(st.SocksProxy) {
					cliPx := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, st.SocksProxy)
					if _, errPx := cliPx.ListInbounds(); errPx == nil {
						perr = nil
						activeCli = cliPx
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
					if st.AlertExpiry24h {
						r.checkLowTrafficAlerts(srv, activeCli)
					}
				}
			}
		}
	}

	// 2. Daily 3-Day Expiry Countdown (1 message per day: 3 days, 2 days, 1 day left)
	now := time.Now().Unix()
	if ords, err := r.store.ListOrdersExpiringSoon(3 * 86400); err == nil {
		for _, o := range ords {
			st := r.store.GetBotSettings(o.BotID)
			if !st.AlertExpiry24h || o.UserID <= 0 {
				continue
			}
			remSec := o.ExpiresAt - now
			if remSec <= 0 {
				continue
			}
			daysLeft := int((remSec + 86399) / 86400) // 3 (48-72h), 2 (24-48h), 1 (0-24h)
			if daysLeft < 1 {
				daysLeft = 1
			}
			if daysLeft > 3 {
				continue
			}
			if o.ExpiryNotifiedDay > 0 && daysLeft >= o.ExpiryNotifiedDay {
				continue
			}
			remLine := fmt.Sprintf("<b>%d روز</b>", daysLeft)
			if daysLeft == 1 {
				hrsLeft := int(remSec / 3600)
				if hrsLeft < 1 {
					hrsLeft = 1
				}
				remLine = fmt.Sprintf("کمتر از <b>۱ روز (%d ساعت)</b>", hrsLeft)
			}
			acct := o.ClientEmail
			if acct == "" {
				acct = o.OrderCode
			}
			r.bots.SendMessage(o.BotID, o.UserID, fmt.Sprintf(
				"⏳ <b>یادآوری اعتبار سرویس</b>\n"+
					"────────────────────\n"+
					"▪ سرویس: <b>%s</b> (<code>%s</code>)\n"+
					"▪ زمان باقی‌مانده: %s\n\n"+
					"برای جلوگیری از قطعی، از بخش <b>«سرویس‌های من»</b> اقدام به تمدید یا افزودن زمان کنید.",
				html.EscapeString(o.ProductName), html.EscapeString(acct), remLine,
			))
			_ = r.store.MarkOrderExpiryDayNotified(o.ID, daysLeft)
		}
	}

	// 3. Scheduled Auto-Backup to Telegram (Bot Backup & Master Panel Backup sent SEPARATELY, from 30m+)
	if botsList, berr := r.store.ListBots(false); berr == nil {
		for _, bi := range botsList {
			st := r.store.GetBotSettings(bi.ID)
			if !st.BotEnabled || st.BotToken == "" {
				continue
			}

			// 3A. Isolated Per-Bot Backup (.zip)
			botMin := st.AutoBackupMinutes
			if botMin <= 0 && st.AutoBackupHours > 0 {
				botMin = st.AutoBackupHours * 60
			}
			if botMin > 0 {
				key := fmt.Sprintf("last_auto_bot_backup_%d", bi.ID)
				lastTs, _ := strconv.ParseInt(r.store.GetSettingRaw(key), 10, 64)
				if lastTs == 0 {
					_ = r.store.SetSettingRaw(key, strconv.FormatInt(time.Now().Unix(), 10))
				} else if time.Since(time.Unix(lastTs, 0)) >= time.Duration(botMin)*time.Minute {
					if berr := r.bots.SendBotJSONBackup(bi.ID, formatBackupInterval(botMin)); berr != nil {
						log.Printf("[scheduler] bot #%d auto bot-backup failed: %v", bi.ID, berr)
					} else {
						_ = r.store.SetSettingRaw(key, strconv.FormatInt(time.Now().Unix(), 10))
					}
				}
			}

			// 3B. Full Master Panel System Backup (.zip: mbot.db + .secret.key + SSL/certs + assets + all bots JSON)
			if (bi.IsMaster || bi.ID == 1) && st.AutoPanelBackupMinutes > 0 {
				pKey := "last_auto_panel_backup"
				lastPTs, _ := strconv.ParseInt(r.store.GetSettingRaw(pKey), 10, 64)
				if lastPTs == 0 {
					_ = r.store.SetSettingRaw(pKey, strconv.FormatInt(time.Now().Unix(), 10))
				} else if time.Since(time.Unix(lastPTs, 0)) >= time.Duration(st.AutoPanelBackupMinutes)*time.Minute {
					if perr := r.bots.SendDatabaseBackup(bi.ID, formatBackupInterval(st.AutoPanelBackupMinutes)); perr != nil {
						log.Printf("[scheduler] master panel auto-backup failed: %v", perr)
					} else {
						_ = r.store.SetSettingRaw(pKey, strconv.FormatInt(time.Now().Unix(), 10))
					}
				}
			}
		}
	}
}

func (r *Runner) checkLowTrafficAlerts(srv db.Server3XUI, cli *xui.Client) {
	ords, err := r.store.ListActiveVPNOrdersByServer(srv.ID)
	if err != nil || len(ords) == 0 {
		return
	}
	live, err := cli.ListAllClientsLive()
	if err != nil || len(live) == 0 {
		return
	}
	byEmail := make(map[string]xui.LiveClientRecord, len(live))
	bySub := make(map[string]xui.LiveClientRecord, len(live))
	byUUID := make(map[string]xui.LiveClientRecord, len(live))
	for _, c := range live {
		if em := strings.ToLower(strings.TrimSpace(c.Email)); em != "" {
			byEmail[em] = c
		}
		if sid := strings.ToLower(strings.TrimSpace(c.SubID)); sid != "" {
			bySub[sid] = c
		}
		if uid := strings.ToLower(strings.TrimSpace(c.UUID)); uid != "" {
			byUUID[uid] = c
		}
	}
	const oneGB = int64(1024 * 1024 * 1024)
	for _, o := range ords {
		var rec xui.LiveClientRecord
		var found bool
		if em := strings.ToLower(strings.TrimSpace(o.ClientEmail)); em != "" {
			rec, found = byEmail[em]
		}
		if !found && strings.TrimSpace(o.SubID) != "" {
			rec, found = bySub[strings.ToLower(strings.TrimSpace(o.SubID))]
		}
		if !found && strings.TrimSpace(o.ClientUUID) != "" {
			rec, found = byUUID[strings.ToLower(strings.TrimSpace(o.ClientUUID))]
		}
		if !found || rec.Total <= 0 {
			continue
		}
		used := rec.Up + rec.Down
		rem := rec.Total - used
		remPct := float64(rem) / float64(rec.Total) * 100
		totalGB := float64(rec.Total) / float64(oneGB)

		// Auto-reset alert flag if admin/client recharged volume directly on 3X-UI
		if o.TrafficNotified > 0 && remPct > 22 && rem > (oneGB*3/2) {
			_ = r.store.SetOrderTrafficNotified(o.ID, 0)
			continue
		}
		acct := o.ClientEmail
		if acct == "" {
			acct = o.OrderCode
		}
		if rem <= 0 && o.TrafficNotified < 2 {
			r.bots.SendMessage(o.BotID, o.UserID, fmt.Sprintf(
				"⚠️ <b>حجم سرویس شما به پایان رسید!</b>\n"+
					"────────────────────\n"+
					"▪ سرویس: <b>%s</b> (<code>%s</code>)\n"+
					"▪ حجم کل مصرف‌شده: <b>%.1f GB</b>\n\n"+
					"برای ادامه استفاده، از بخش <b>«سرویس‌های من»</b> حجم اضافه بخرید یا سرویس را تمدید کنید.",
				html.EscapeString(o.ProductName), html.EscapeString(acct), totalGB,
			))
			_ = r.store.SetOrderTrafficNotified(o.ID, 2)
		} else if rem > 0 && (remPct <= 15 || rem <= oneGB) && o.TrafficNotified < 1 {
			remGB := float64(rem) / float64(oneGB)
			r.bots.SendMessage(o.BotID, o.UserID, fmt.Sprintf(
				"⚠️ <b>حجم سرویس شما رو به اتمام است!</b>\n"+
					"────────────────────\n"+
					"▪ سرویس: <b>%s</b> (<code>%s</code>)\n"+
					"▪ حجم باقی‌مانده: <b>%.2f GB</b> از <b>%.1f GB</b> (%.0f%%)\n\n"+
					"برای جلوگیری از قطعی، از بخش <b>«سرویس‌های من»</b> حجم اضافه تهیه یا سرویس را تمدید کنید.",
				html.EscapeString(o.ProductName), html.EscapeString(acct), remGB, totalGB, remPct,
			))
			_ = r.store.SetOrderTrafficNotified(o.ID, 1)
		}
	}
}
