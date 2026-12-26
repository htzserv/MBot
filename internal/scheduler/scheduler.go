package scheduler

import (
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"
	"sync"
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

	mu             sync.Mutex
	failStreak     map[int64]int
	lastBackupFail map[string]time.Time
}

func New(store *db.Store, bots *bot.Manager) *Runner {
	return &Runner{
		store:          store,
		bots:           bots,
		stopCh:         make(chan struct{}),
		failStreak:     map[int64]int{},
		lastBackupFail: map[string]time.Time{},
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
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("[scheduler] recovered fatal goroutine panic: %v", rec)
			}
		}()
		select {
		case <-time.After(30 * time.Second):
		case <-r.stopCh:
			return
		}
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		tickIdx := 0
		for {
			r.safeTick(tickIdx)
			tickIdx++
			select {
			case <-ticker.C:
			case <-r.stopCh:
				return
			}
		}
	}()
}

func (r *Runner) safeTick(tickIdx int) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("[scheduler] recovered tick #%d panic: %v", tickIdx, rec)
		}
	}()
	r.tick(tickIdx)
}

func tehranNow() time.Time {
	loc, err := time.LoadLocation("Asia/Tehran")
	if err != nil {
		loc = time.FixedZone("IRST", 3*3600+30*60)
	}
	return time.Now().In(loc)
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

// notifyServerUsers messages every customer with an active service on the server (optionally with the status page link).
func (r *Runner) notifyServerUsers(srv db.Server3XUI, st db.Settings, msg string) {
	if u := strings.TrimSpace(st.StatusPageURL); u != "" {
		msg += "\n\n📡 وضعیت زنده سرورها: " + html.EscapeString(u)
	}
	uids := r.store.ListActiveUserIDsByServer(srv.ID)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("[scheduler] notifyServerUsers panic: %v", rec)
			}
		}()
		for _, uid := range uids {
			select {
			case <-r.stopCh:
				return
			default:
			}
			r.bots.SendMessage(srv.BotID, uid, msg)
			select {
			case <-time.After(60 * time.Millisecond):
			case <-r.stopCh:
				return
			}
		}
	}()
}

func (r *Runner) checkServerHealth(srv db.Server3XUI) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("[scheduler] health check panic for server #%d: %v", srv.ID, rec)
		}
	}()
	st := r.store.GetBotSettings(srv.BotID)
	prev := srv.Status
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	cli.HTTP.Timeout = 15 * time.Second
	activeCli := cli
	_, perr := cli.ListInbounds()
	if perr != nil && st.SocksProxy != "" && netutil.IsProxyReachable(st.SocksProxy) {
		cliPx := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, st.SocksProxy)
		cliPx.HTTP.Timeout = 15 * time.Second
		if _, errPx := cliPx.ListInbounds(); errPx == nil {
			perr = nil
			activeCli = cliPx
		}
	}
	if perr != nil {
		r.mu.Lock()
		r.failStreak[srv.ID]++
		streak := r.failStreak[srv.ID]
		r.mu.Unlock()

		// Hysteresis: require 2 consecutive failures before marking offline & spamming outage notifications
		if streak < 2 && prev == "online" {
			return
		}
		_ = r.store.UpdateServerStatus(srv.ID, "offline", perr.Error())
		if st.AlertServerHealth && prev == "online" {
			alertMsg := fmt.Sprintf(
				"○ <b>هشدار قطع سرور 3X-UI:</b> %s\n▪ آدرس: <code>%s</code>\n▪ خطا: <code>%s</code>",
				html.EscapeString(srv.Name), html.EscapeString(srv.PanelURL), html.EscapeString(perr.Error()),
			)
			r.bots.NotifySuperAdmins(srv.BotID, alertMsg)
			r.bots.LogOpsTopic(srv.BotID, "errors", "❌ "+alertMsg)
		}
		if st.NotifyUsersServerEvents && prev == "online" {
			r.notifyServerUsers(srv, st, "⚠️ <b>اختلال موقت در سرور</b>\nسرور <b>"+html.EscapeString(srv.Name)+"</b> در حال حاضر دچار اختلال است. تیم فنی در حال بررسی است و پس از رفع مشکل به شما اطلاع می‌دهیم.")
		}
		return
	}

	r.mu.Lock()
	r.failStreak[srv.ID] = 0
	r.mu.Unlock()
	_ = r.store.UpdateServerStatus(srv.ID, "online", "")
	if st.AlertServerHealth && prev == "offline" {
		recMsg := fmt.Sprintf(
			"● <b>سرور 3X-UI مجدداً آنلاین شد:</b> %s\n▪ آدرس: <code>%s</code>",
			html.EscapeString(srv.Name), html.EscapeString(srv.PanelURL),
		)
		r.bots.NotifySuperAdmins(srv.BotID, recMsg)
		r.bots.LogOpsTopic(srv.BotID, "errors", "✓ "+recMsg)
	}
	if st.NotifyUsersServerEvents && prev == "offline" {
		r.notifyServerUsers(srv, st, "✅ <b>اختلال برطرف شد</b>\nسرور <b>"+html.EscapeString(srv.Name)+"</b> دوباره به‌صورت عادی در دسترس است. از صبوری شما سپاسگزاریم.")
	}
	if st.AlertExpiry24h {
		r.checkLowTrafficAlerts(srv, activeCli)
	}
}

func (r *Runner) tick(tickIdx int) {
	// 0. Transition expired active orders to 'expired' so active queries stay accurate and bounded
	if tickIdx%5 == 0 {
		if n, err := r.store.ExpireOldOrders(); err == nil && n > 0 {
			log.Printf("[scheduler] marked %d expired order(s) as expired", n)
		}
	}

	// 1. Periodic 3X-UI Server Health Check & Low-Traffic Alerts (every 5 minutes, parallel worker pool)
	if tickIdx%5 == 0 {
		srvs, err := r.store.ListServers(0, true)
		if err == nil {
			sem := make(chan struct{}, 4)
			var wg sync.WaitGroup
			for _, srv := range srvs {
				if !srv.Enabled {
					continue
				}
				sv := srv
				wg.Add(1)
				sem <- struct{}{}
				go func() {
					defer wg.Done()
					defer func() { <-sem }()
					r.checkServerHealth(sv)
				}()
			}
			wg.Wait()
		}
	}

	// 2. Daily 3-Day Expiry Countdown (1 message per day: 3 days, 2 days, 1 day left)
	now := time.Now().Unix()
	if ords, err := r.store.ListOrdersExpiringSoon(3 * 86400); err == nil {
		for _, o := range ords {
			select {
			case <-r.stopCh:
				return
			default:
			}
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
			r.bots.LogOpsTopic(o.BotID, "notices", fmt.Sprintf(
				"📝 <b>هشدار انقضا ارسال شد</b>\n────────────────────\n▪ کاربر: <code>%d</code> | کانفیگ: <code>%s</code>\n▪ زمان باقی‌مانده: %s",
				o.UserID, html.EscapeString(acct), remLine,
			))
			time.Sleep(35 * time.Millisecond)
		}
	}

	// 3. Scheduled Auto-Backup to Telegram (Bot Backup & Master Panel Backup sent SEPARATELY, with 15m failure backoff)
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
				if !r.inBackupBackoff(key) {
					lastTs, _ := strconv.ParseInt(r.store.GetSettingRaw(key), 10, 64)
					if lastTs == 0 {
						_ = r.store.SetSettingRaw(key, strconv.FormatInt(time.Now().Unix(), 10))
					} else if time.Since(time.Unix(lastTs, 0)) >= time.Duration(botMin)*time.Minute {
						if berr := r.bots.SendBotJSONBackup(bi.ID, formatBackupInterval(botMin)); berr != nil {
							log.Printf("[scheduler] bot #%d auto bot-backup failed: %v", bi.ID, berr)
							r.markBackupFail(key)
						} else {
							_ = r.store.SetSettingRaw(key, strconv.FormatInt(time.Now().Unix(), 10))
						}
					}
				}
			}

			// 3B. Full Master Panel System Backup (.zip: mbot.db + .secret.key + SSL/certs + assets + all bots JSON)
			if (bi.IsMaster || bi.ID == 1) && st.AutoPanelBackupMinutes > 0 {
				pKey := "last_auto_panel_backup"
				if !r.inBackupBackoff(pKey) {
					lastPTs, _ := strconv.ParseInt(r.store.GetSettingRaw(pKey), 10, 64)
					if lastPTs == 0 {
						_ = r.store.SetSettingRaw(pKey, strconv.FormatInt(time.Now().Unix(), 10))
					} else if time.Since(time.Unix(lastPTs, 0)) >= time.Duration(st.AutoPanelBackupMinutes)*time.Minute {
						if perr := r.bots.SendDatabaseBackup(bi.ID, formatBackupInterval(st.AutoPanelBackupMinutes)); perr != nil {
							log.Printf("[scheduler] master panel auto-backup failed: %v", perr)
							r.markBackupFail(pKey)
						} else {
							_ = r.store.SetSettingRaw(pKey, strconv.FormatInt(time.Now().Unix(), 10))
						}
					}
				}
			}

			// 4. Automated Nightly Report to Ops Group ("nightly" topic) once per calendar day (at 23:00+ Tehran time)
			r.maybeSendNightlyReport(bi, st)
		}
	}
}

func (r *Runner) inBackupBackoff(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.lastBackupFail[key]; ok && time.Since(t) < 15*time.Minute {
		return true
	}
	return false
}

func (r *Runner) markBackupFail(key string) {
	r.mu.Lock()
	r.lastBackupFail[key] = time.Now()
	r.mu.Unlock()
}

func (r *Runner) maybeSendNightlyReport(bi db.BotInstance, st db.Settings) {
	if st.OpsGroupChatID == 0 {
		return
	}
	now := tehranNow()
	if now.Hour() < 23 {
		return
	}
	today := now.Format("2006-01-02")
	nKey := fmt.Sprintf("last_nightly_report_bot_%d", bi.ID)
	if r.store.GetSettingRaw(nKey) == today {
		return
	}
	_ = r.store.SetSettingRaw(nKey, today)
	ds := r.store.GetDashboardStats(bi.ID)
	srvs, _ := r.store.ListServers(bi.ID, false)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🌙 <b>گزارش شبانه ربات «%s»</b> (%s)\n────────────────────\n", html.EscapeString(bi.Name), today))
	sb.WriteString(fmt.Sprintf("▪ کل کاربران: <b>%d</b> نفر\n", ds.UsersTotal))
	sb.WriteString(fmt.Sprintf("▪ سفارش‌های فعال: <b>%d</b>\n", ds.OrdersActive))
	sb.WriteString(fmt.Sprintf("▪ رسیدهای در انتظار تایید: <b>%d</b> | تیکت باز: <b>%d</b>\n", ds.PaymentsWait, ds.TicketsOpen))
	sb.WriteString(fmt.Sprintf("▪ مجموع فروش ثبت‌شده: <b>%d تومان</b>\n", ds.RevenueIRR))
	sb.WriteString(fmt.Sprintf("▪ وضعیت پنل‌ها/سرورها: <b>%d</b> آنلاین از <b>%d</b>\n", ds.ServersOnline, ds.ServersTotal))
	for _, sv := range srvs {
		icon := "🟢 آنلاین"
		if !sv.Enabled {
			icon = "⚪ غیرفعال"
		} else if sv.Status != "online" {
			icon = "🔴 آفلاین"
		}
		sb.WriteString(fmt.Sprintf("  • <b>%s</b>: %s\n", html.EscapeString(sv.Name), icon))
	}
	r.bots.LogOpsTopic(bi.ID, "nightly", sb.String())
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
			r.bots.LogOpsTopic(o.BotID, "notices", fmt.Sprintf(
				"📝 <b>هشدار اتمام کامل حجم ارسال شد</b>\n────────────────────\n▪ کاربر: <code>%d</code> | کانفیگ: <code>%s</code>\n▪ حجم کل: <b>%.1f GB</b>",
				o.UserID, html.EscapeString(acct), totalGB,
			))
			time.Sleep(35 * time.Millisecond)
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
			r.bots.LogOpsTopic(o.BotID, "notices", fmt.Sprintf(
				"📝 <b>هشدار کاهش حجم ارسال شد</b>\n────────────────────\n▪ کاربر: <code>%d</code> | کانفیگ: <code>%s</code>\n▪ باقی‌مانده: <b>%.2f GB</b> از <b>%.1f GB</b> (%.0f%%)",
				o.UserID, html.EscapeString(acct), remGB, totalGB, remPct,
			))
			time.Sleep(35 * time.Millisecond)
		}
	}
}
