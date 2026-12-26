package bot

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/fulfill"
	"github.com/htzserv/MBot/internal/xui"
)

type inlineLiveMatch struct {
	Server db.Server3XUI
	Record *xui.LiveClientRecord
	SubURL string
	InbIDs []int
}

func (b *Bot) setPendingBind(uid int64, tok string) {
	b.mu.Lock()
	if b.pendingBinds == nil {
		b.pendingBinds = map[int64]string{}
	}
	if strings.TrimSpace(tok) == "" {
		delete(b.pendingBinds, uid)
	} else {
		b.pendingBinds[uid] = strings.TrimSpace(tok)
	}
	b.mu.Unlock()
}

func (b *Bot) popPendingBind(uid int64) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pendingBinds == nil {
		return ""
	}
	tok := b.pendingBinds[uid]
	delete(b.pendingBinds, uid)
	return tok
}

func extractRichInlineTerms(raw string) ([]string, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, ""
	}
	var terms []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		l := strings.ToLower(s)
		if !seen[l] {
			seen[l] = true
			terms = append(terms, s)
		}
	}

	subURLs, cfgs := xui.ParseSampleBlock(raw)
	pastedSubURL := ""
	for _, su := range subURLs {
		if pastedSubURL == "" {
			pastedSubURL = su
		}
		if sid := extractSubIDFromURL(su); sid != "" {
			add(sid)
		}
		add(su)
	}
	for _, cfg := range cfgs {
		if cfg.UUID != "" {
			add(cfg.UUID)
		}
		if cfg.Remark != "" {
			appendRemarkTokens(add, cfg.Remark)
		}
	}
	for _, t := range extractInlineSearchTerms(raw) {
		add(t)
	}
	return terms, pastedSubURL
}

func (b *Bot) findLiveClientsForInline(st db.Settings, op *db.AdminBotOperator, terms []string, pastedSubURL string) []inlineLiveMatch {
	srvs, err := b.store.ListServers(b.botID, true)
	if err != nil || len(srvs) == 0 {
		return nil
	}
	px := b.activeProxy(st)
	var allowed []db.Server3XUI
	for _, srv := range srvs {
		if !srv.Enabled {
			continue
		}
		if op != nil && !op.SuperAdmin && op.AssignedServerID > 0 && srv.ID != op.AssignedServerID {
			continue
		}
		allowed = append(allowed, srv)
	}
	if len(allowed) == 0 {
		return nil
	}

	searchAcross := func(searchTerms []string) []inlineLiveMatch {
		if len(searchTerms) == 0 {
			return nil
		}
		resCh := make(chan inlineLiveMatch, len(allowed))
		var wg sync.WaitGroup
		for _, srv := range allowed {
			srvCopy := srv
			wg.Add(1)
			go func() {
				defer wg.Done()
				cli := xui.NewClientWithMode(srvCopy.PanelURL, srvCopy.AuthMode, srvCopy.Username, srvCopy.Password, srvCopy.APIToken, "")
				var rec *xui.LiveClientRecord
				for _, term := range searchTerms {
					if r, rerr := cli.FindClientLive(term); rerr == nil && r != nil {
						rec = r
						break
					}
				}
				if rec == nil && px != "" {
					cliPx := xui.NewClientWithMode(srvCopy.PanelURL, srvCopy.AuthMode, srvCopy.Username, srvCopy.Password, srvCopy.APIToken, px)
					for _, term := range searchTerms {
						if r, rerr := cliPx.FindClientLive(term); rerr == nil && r != nil {
							rec = r
							break
						}
					}
				}
				if rec != nil {
					subBase := strings.TrimRight(srvCopy.SubBaseURL, "/")
					if subBase == "" {
						subBase = strings.TrimRight(srvCopy.PanelURL, "/") + "/sub"
					}
					subURL := ""
					if rec.SubID != "" {
						subURL = subBase + "/" + rec.SubID
					}
					inbIDs := rec.InboundIDs
					if len(inbIDs) == 0 {
						inbIDs = fulfill.ParseInboundIDs("", srvCopy.InboundsJSON)
					}
					resCh <- inlineLiveMatch{
						Server: srvCopy,
						Record: rec,
						SubURL: subURL,
						InbIDs: inbIDs,
					}
				}
			}()
		}
		doneCh := make(chan struct{})
		go func() {
			wg.Wait()
			close(doneCh)
		}()
		select {
		case <-doneCh:
		case <-time.After(4500 * time.Millisecond):
		}
		var out []inlineLiveMatch
		for {
			select {
			case m := <-resCh:
				out = append(out, m)
			default:
				return out
			}
		}
	}

	found := searchAcross(terms)
	if len(found) == 0 && pastedSubURL != "" {
		body := xui.FetchSubscriptionBodySafe(pastedSubURL, px)
		if body == "" && px != "" {
			body = xui.FetchSubscriptionBodySafe(pastedSubURL, "")
		}
		if body != "" {
			_, subCfgs := xui.ParseSampleBlock(body)
			seen := map[string]bool{}
			for _, t := range terms {
				seen[strings.ToLower(t)] = true
			}
			var extra []string
			addExtra := func(s string) {
				s = strings.TrimSpace(s)
				if s == "" || seen[strings.ToLower(s)] {
					return
				}
				seen[strings.ToLower(s)] = true
				extra = append(extra, s)
			}
			for _, sc := range subCfgs {
				if sc.UUID != "" {
					addExtra(sc.UUID)
				}
				if sc.Remark != "" {
					appendRemarkTokens(addExtra, sc.Remark)
				}
			}
			if len(extra) > 0 {
				found = searchAcross(extra)
			}
		}
	}
	return found
}

func shortHashID(s string) string {
	h := sha1.Sum([]byte(s))
	return hex.EncodeToString(h[:6])
}

func (b *Bot) buildStaffInlineBindResults(st db.Settings, uid int64, admOp *db.AdminBotOperator, matches []db.Order, liveMatches []inlineLiveMatch) []map[string]any {
	var createdByAdminID int64
	if admOp != nil {
		createdByAdminID = admOp.ID
	}
	bindBtnLbl := b.btRaw(st, "inline_bind_btn")
	if bindBtnLbl == "" {
		bindBtnLbl = "🔗 اتصال سرویس به حساب من"
	}
	results := make([]map[string]any, 0, (len(matches)+len(liveMatches))*2)

	for _, o := range matches {
		label := strings.TrimSpace(o.ClientEmail)
		if label == "" {
			label = strings.TrimSpace(o.Username)
		}
		if label == "" {
			label = o.OrderCode
		}
		statusTxt := o.Status
		switch o.Status {
		case "active":
			statusTxt = "فعال ●"
		case "delivered":
			statusTxt = "تحویل‌شده ✓"
		case "pending":
			statusTxt = "در انتظار"
		case "failed":
			statusTxt = "خطا ✕"
		}
		srvName := "—"
		if o.ServerID > 0 {
			if srv, serr := b.store.GetServer(o.ServerID, false); serr == nil && srv != nil {
				srvName = srv.Name
			}
		}
		expTxt := "نامحدود"
		if o.ExpiresAt > 0 {
			expTxt = time.Unix(o.ExpiresAt, 0).Format("2006-01-02")
		}
		usageTxt := "—"
		desc := fmt.Sprintf("کد: %s | وضعیت: %s", o.OrderCode, statusTxt)
		if o.SubID != "" {
			desc += " | Sub: " + o.SubID
		}

		// Primary: 1-click Bind Article
		prodName := strings.TrimSpace(o.ProductName)
		if prodName == "" {
			prodName = "سرویس متصل‌شده"
		}
		bt, berr := b.store.GetOrCreateServiceBindToken(&db.ServiceBindToken{
			BotID:            b.botID,
			OrderID:          o.ID,
			ServerID:         o.ServerID,
			ClientEmail:      o.ClientEmail,
			ClientUUID:       o.ClientUUID,
			SubID:            o.SubID,
			SubURL:           o.SubURL,
			ExpiresAtService: o.ExpiresAt,
			ProductName:      prodName,
			CreatedByTGID:    uid,
			CreatedByAdminID: createdByAdminID,
		})
		if berr == nil && bt != nil {
			bindURL := b.botDeepLink("bind_" + bt.Token)
			cardTxt := b.bt(st, nil, "inline_bind_card",
				"{service}", esc(label),
				"{status}", esc(statusTxt),
				"{server}", esc(srvName),
				"{usage}", esc(usageTxt),
				"{expiry}", esc(expTxt),
			)
			bindItem := map[string]any{
				"type":        "article",
				"id":          fmt.Sprintf("bind-ord-%d", o.ID),
				"title":       "🔗 اتصال به ربات: " + label,
				"description": "ارسال دکمه اتصال برای مشتری | " + desc,
				"input_message_content": map[string]any{
					"message_text": cardTxt,
					"parse_mode":   "HTML",
				},
			}
			if bindURL != "" {
				bindItem["reply_markup"] = map[string]any{
					"inline_keyboard": [][]map[string]any{
						{{"text": bindBtnLbl, "url": bindURL}},
					},
				}
			}
			results = append(results, bindItem)
		}

		// Secondary: Info card
		msgLines := []string{
			fmt.Sprintf("👤 <b>کاربر:</b> <code>%s</code>", esc(label)),
			fmt.Sprintf("📦 <b>سفارش:</b> <code>%s</code> (%s)", esc(o.OrderCode), esc(o.Status)),
		}
		if o.UserID > 0 {
			msgLines = append(msgLines, fmt.Sprintf("🆔 <b>شناسه:</b> <code>%d</code>", o.UserID))
		}
		if o.SubURL != "" {
			msgLines = append(msgLines, fmt.Sprintf("🔗 <b>ساب:</b> <code>%s</code>", esc(o.SubURL)))
		}
		if o.ExpiresAt > 0 {
			msgLines = append(msgLines, fmt.Sprintf("⏳ <b>انقضا:</b> %s", expTxt))
		}
		results = append(results, map[string]any{
			"type":        "article",
			"id":          fmt.Sprintf("info-ord-%d", o.ID),
			"title":       "📄 اطلاعات: " + label,
			"description": desc,
			"input_message_content": map[string]any{
				"message_text": strings.Join(msgLines, "\n"),
				"parse_mode":   "HTML",
			},
		})
	}

	for _, lm := range liveMatches {
		rec := lm.Record
		srv := lm.Server
		lbl := strings.TrimSpace(rec.Email)
		if lbl == "" {
			lbl = rec.SubID
		}
		if lbl == "" {
			lbl = rec.UUID
		}
		statusTxt := "غیرفعال"
		if rec.Enable {
			statusTxt = "فعال ●"
		}
		usedGB := float64(rec.Up+rec.Down) / (1024 * 1024 * 1024)
		usageTxt := fmt.Sprintf("%.2f GB / نامحدود", usedGB)
		if rec.Total > 0 {
			totGB := float64(rec.Total) / (1024 * 1024 * 1024)
			usageTxt = fmt.Sprintf("%.2f / %.2f GB", usedGB, totGB)
		}
		var expUnix int64
		expTxt := "نامحدود"
		if rec.ExpiryTime > 0 {
			expUnix = rec.ExpiryTime / 1000
			expTxt = time.Unix(expUnix, 0).Format("2006-01-02")
		}
		desc := fmt.Sprintf("سرور: %s | %s | %s", srv.Name, statusTxt, usageTxt)
		hID := shortHashID(fmt.Sprintf("%d:%s:%s", srv.ID, lbl, rec.UUID))

		prodName := "سرویس " + srv.Name
		if lbl != "" {
			prodName = lbl
		}
		bt, berr := b.store.GetOrCreateServiceBindToken(&db.ServiceBindToken{
			BotID:            b.botID,
			OrderID:          0,
			ServerID:         srv.ID,
			ClientEmail:      rec.Email,
			ClientUUID:       rec.UUID,
			SubID:            rec.SubID,
			SubURL:           lm.SubURL,
			ExpiresAtService: expUnix,
			ProductName:      prodName,
			CreatedByTGID:    uid,
			CreatedByAdminID: createdByAdminID,
		})
		if berr == nil && bt != nil {
			bindURL := b.botDeepLink("bind_" + bt.Token)
			cardTxt := b.bt(st, nil, "inline_bind_card",
				"{service}", esc(lbl),
				"{status}", esc(statusTxt),
				"{server}", esc(srv.Name),
				"{usage}", esc(usageTxt),
				"{expiry}", esc(expTxt),
			)
			bindItem := map[string]any{
				"type":        "article",
				"id":          fmt.Sprintf("bind-live-%d-%s", srv.ID, hID),
				"title":       "🔗 اتصال به ربات: " + lbl,
				"description": "ارسال دکمه اتصال برای مشتری | " + desc,
				"input_message_content": map[string]any{
					"message_text": cardTxt,
					"parse_mode":   "HTML",
				},
			}
			if bindURL != "" {
				bindItem["reply_markup"] = map[string]any{
					"inline_keyboard": [][]map[string]any{
						{{"text": bindBtnLbl, "url": bindURL}},
					},
				}
			}
			results = append(results, bindItem)
		}

		msgLines := []string{
			fmt.Sprintf("👤 <b>کاربر:</b> <code>%s</code>", esc(lbl)),
			fmt.Sprintf("🖥 <b>سرور:</b> %s (%s)", esc(srv.Name), esc(statusTxt)),
			fmt.Sprintf("📊 <b>مصرف:</b> %s", esc(usageTxt)),
		}
		if rec.UUID != "" {
			msgLines = append(msgLines, fmt.Sprintf("🔑 <b>UUID:</b> <code>%s</code>", esc(rec.UUID)))
		}
		if lm.SubURL != "" {
			msgLines = append(msgLines, fmt.Sprintf("🔗 <b>ساب:</b> <code>%s</code>", esc(lm.SubURL)))
		}
		if rec.ExpiryTime > 0 {
			msgLines = append(msgLines, fmt.Sprintf("⏳ <b>انقضا:</b> %s", expTxt))
		}
		results = append(results, map[string]any{
			"type":        "article",
			"id":          fmt.Sprintf("info-live-%d-%s", srv.ID, hID),
			"title":       "📄 اطلاعات: " + lbl,
			"description": desc,
			"input_message_content": map[string]any{
				"message_text": strings.Join(msgLines, "\n"),
				"parse_mode":   "HTML",
			},
		})
	}
	return results
}

func (b *Bot) completeServiceBind(token string, u *db.User, msgID int64, bindTok string, st db.Settings, isAdm bool) {
	backBtn := b.btRaw(st, "back_to_menu_btn")
	if backBtn == "" {
		backBtn = "‹ منوی اصلی"
	}
	bt, err := b.store.GetServiceBindToken(b.botID, bindTok)
	if err != nil || bt == nil {
		b.render(token, u.ID, msgID, b.bt(st, u, "bind_invalid"), [][]map[string]string{{btn(backBtn, "mb:home")}})
		return
	}
	svcLabel := strings.TrimSpace(bt.ClientEmail)
	if svcLabel == "" {
		svcLabel = strings.TrimSpace(bt.ProductName)
	}
	if svcLabel == "" {
		svcLabel = bt.SubID
	}

	// Admin preview check: NEVER burn the customer's bind link when sender tests it!
	if bt.CreatedByTGID > 0 && bt.CreatedByTGID == u.ID {
		backCB := "mb:home"
		if _, ok := b.resolveAdminOperator(u.ID, st); ok && db.BoolVal(st.AdminBotEnabled, true) {
			backCB = "ab:home"
		}
		b.render(token, u.ID, msgID, b.bt(st, u, "bind_owner_preview", "{service}", esc(svcLabel)), [][]map[string]string{{btn(backBtn, backCB)}})
		return
	}

	if bt.ClaimedByTGID == u.ID && bt.ClaimedOrderID > 0 {
		b.showOrderDetail(token, u.ID, msgID, bt.ClaimedOrderID, true)
		return
	}
	if bt.ClaimedByTGID > 0 && bt.ClaimedByTGID != u.ID {
		b.render(token, u.ID, msgID, b.bt(st, u, "bind_already_used"), [][]map[string]string{{btn(backBtn, "mb:home")}})
		return
	}
	if bt.TokenExpiresAt > 0 && time.Now().Unix() > bt.TokenExpiresAt {
		b.render(token, u.ID, msgID, b.bt(st, u, "bind_expired"), [][]map[string]string{{btn(backBtn, "mb:home")}})
		return
	}

	// Claim token atomically first to prevent concurrent hijacking or duplicate order creation.
	claimed, _ := b.store.ClaimServiceBindToken(b.botID, bt.Token, u.ID, 0)
	if !claimed {
		if latest, lerr := b.store.GetServiceBindToken(b.botID, bt.Token); lerr == nil && latest != nil && latest.ClaimedByTGID == u.ID && latest.ClaimedOrderID > 0 {
			b.showOrderDetail(token, u.ID, msgID, latest.ClaimedOrderID, true)
			return
		}
		b.render(token, u.ID, msgID, b.bt(st, u, "bind_already_used"), [][]map[string]string{{btn(backBtn, "mb:home")}})
		return
	}

	var boundOrderID int64
	if bt.OrderID > 0 {
		existingOrd, gerr := b.store.GetOrder(bt.OrderID)
		if gerr != nil || existingOrd == nil || existingOrd.BotID != b.botID {
			b.store.ReleaseServiceBindToken(b.botID, bt.Token, u.ID)
			b.render(token, u.ID, msgID, b.bt(st, u, "bind_invalid"), [][]map[string]string{{btn(backBtn, "mb:home")}})
			return
		}
		if existingOrd.UserID > 0 && existingOrd.UserID != u.ID && existingOrd.UserID != bt.CreatedByTGID {
			b.store.ReleaseServiceBindToken(b.botID, bt.Token, u.ID)
			b.render(token, u.ID, msgID, b.bt(st, u, "bind_already_used"), [][]map[string]string{{btn(backBtn, "mb:home")}})
			return
		}
		if err := b.store.ReassignOrderOwner(b.botID, bt.OrderID, u.ID); err == nil {
			boundOrderID = bt.OrderID
		} else {
			b.store.ReleaseServiceBindToken(b.botID, bt.Token, u.ID)
			b.render(token, u.ID, msgID, b.bt(st, u, "bind_invalid"), [][]map[string]string{{btn(backBtn, "mb:home")}})
			return
		}
	}
	if boundOrderID == 0 && bt.ClientEmail != "" {
		if existing, ferr := b.store.FindOrderByServerEmail(b.botID, bt.ServerID, bt.ClientEmail); ferr == nil && existing != nil {
			if existing.UserID != 0 && existing.UserID != u.ID && existing.UserID != bt.CreatedByTGID {
				b.store.ReleaseServiceBindToken(b.botID, bt.Token, u.ID)
				b.render(token, u.ID, msgID, b.bt(st, u, "bind_already_used"), [][]map[string]string{{btn(backBtn, "mb:home")}})
				return
			}
			if err := b.store.UpdateOrderLiveSync(b.botID, existing.ID, u.ID, bt.ClientUUID, bt.SubID, bt.SubURL, bt.ExpiresAtService, "active"); err == nil {
				boundOrderID = existing.ID
			} else {
				b.store.ReleaseServiceBindToken(b.botID, bt.Token, u.ID)
				b.render(token, u.ID, msgID, b.bt(st, u, "bind_invalid"), [][]map[string]string{{btn(backBtn, "mb:home")}})
				return
			}
		}
	}
	if boundOrderID == 0 {
		prodName := strings.TrimSpace(bt.ProductName)
		if prodName == "" {
			prodName = "سرویس VPN متصل‌شده"
		}
		newOrd := &db.Order{
			BotID:            b.botID,
			OrderCode:        randCode("LNK-"),
			UserID:           u.ID,
			ProductID:        0,
			ProductName:      prodName,
			ProductKind:      "vpn_3xui",
			ServerID:         bt.ServerID,
			AmountIRR:        0,
			AmountUSD:        "0",
			Status:           "active",
			ClientEmail:      bt.ClientEmail,
			ClientUUID:       bt.ClientUUID,
			SubID:            bt.SubID,
			SubURL:           bt.SubURL,
			DeliveredData:    "Bound via inline link",
			ExpiresAt:        bt.ExpiresAtService,
			CreatedByAdminID: bt.CreatedByAdminID,
		}
		oid, cerr := b.store.CreateOrder(newOrd)
		if cerr != nil {
			b.store.ReleaseServiceBindToken(b.botID, bt.Token, u.ID)
			b.render(token, u.ID, msgID, b.bt(st, u, "bind_invalid"), [][]map[string]string{{btn(backBtn, "mb:home")}})
			return
		}
		boundOrderID = oid
	}
	_ = b.store.SetServiceBindTokenOrder(b.botID, bt.Token, u.ID, boundOrderID)

	if !u.LangChosen {
		lang := st.Language
		if lang != "en" {
			lang = "fa"
		}
		_ = b.store.SetUserLang(b.botID, u.ID, lang)
		u.LangChosen = true
		u.Lang = lang
	}

	b.LogOpsTopic("services", fmt.Sprintf(
		"🔗 <b>سرویس به کاربر متصل شد (اینلاین @)</b>\n────────────────────\n▪ کاربر: <b>%s</b> (<code>%d</code>)\n▪ سرویس: <code>%s</code>\n▪ سفارش: <code>#%d</code>",
		esc(u.FullName), u.ID, esc(svcLabel), boundOrderID,
	))

	b.sendKB(token, u.ID, b.bt(st, u, "bind_success", "{service}", esc(svcLabel)), nil)
	b.showOrderDetail(token, u.ID, 0, boundOrderID, true)
	_ = isAdm
}
