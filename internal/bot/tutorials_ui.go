package bot

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
)

var tutorialCats = []struct {
	Key   string
	Label string
}{
	{"android", "🤖 اندروید"},
	{"ios", "🍎 آیفون"},
	{"windows", "🪟 ویندوز"},
	{"mac", "💻 مک"},
	{"linux", "🐧 لینوکس"},
	{"general", "📚 عمومی"},
}

func tutorialCatLabel(key string) string {
	for _, c := range tutorialCats {
		if c.Key == key {
			return c.Label
		}
	}
	return "📚 عمومی"
}

func extractTutorialMediaFileID(msg map[string]any) (fileID, mediaType string) {
	if arr, ok := msg["photo"].([]any); ok && len(arr) > 0 {
		if best, ok := arr[len(arr)-1].(map[string]any); ok {
			if fid, _ := best["file_id"].(string); strings.TrimSpace(fid) != "" {
				return strings.TrimSpace(fid), "photo"
			}
		}
	}
	if vid, ok := msg["video"].(map[string]any); ok {
		if fid, _ := vid["file_id"].(string); strings.TrimSpace(fid) != "" {
			return strings.TrimSpace(fid), "video"
		}
	}
	if doc, ok := msg["document"].(map[string]any); ok {
		if fid, _ := doc["file_id"].(string); strings.TrimSpace(fid) != "" {
			return strings.TrimSpace(fid), "document"
		}
	}
	return "", ""
}

func (b *Bot) sendTutorialItemTo(token string, chatID int64, t *db.Tutorial, kb [][]map[string]string) bool {
	if t == nil {
		return false
	}
	body := fmt.Sprintf("<b>📚 %s</b>\n────────────────────\n%s", esc(t.Title), t.Body)
	markup := map[string]any{"inline_keyboard": marshalKeyboard(kb)}
	if t.MediaFileID != "" && (t.MediaType == "photo" || t.MediaType == "video" || t.MediaType == "document") {
		method := "sendDocument"
		field := "document"
		switch t.MediaType {
		case "photo":
			method = "sendPhoto"
			field = "photo"
		case "video":
			method = "sendVideo"
			field = "video"
		}
		capTxt := body
		overflow := ""
		if len([]rune(capTxt)) > 980 {
			capTxt = fmt.Sprintf("<b>📚 %s</b>", esc(t.Title))
			overflow = body
		}
		p := map[string]any{
			"chat_id":      chatID,
			field:          t.MediaFileID,
			"caption":      capTxt,
			"parse_mode":   "HTML",
			"reply_markup": markup,
		}
		_, _, err := b.tgAPI(token, method, p, 20*time.Second)
		if err != nil {
			if noEmo, hadEmo := stripCustomEmojisOnly(kb); hadEmo {
				p["reply_markup"] = map[string]any{"inline_keyboard": marshalKeyboard(noEmo)}
				_, _, err = b.tgAPI(token, method, p, 20*time.Second)
			}
			if err != nil {
				if plain, had := stripKBStyles(kb); had {
					p["reply_markup"] = map[string]any{"inline_keyboard": marshalKeyboard(plain)}
					_, _, err = b.tgAPI(token, method, p, 20*time.Second)
				}
			}
			if err != nil {
				if plainCap, hadTag := stripTGEmojiTags(capTxt); hadTag {
					p["caption"] = plainCap
					_, _, err = b.tgAPI(token, method, p, 20*time.Second)
				}
			}
			if err != nil && strings.Contains(strings.ToLower(err.Error()), "parse") {
				delete(p, "parse_mode")
				p["caption"] = fmt.Sprintf("📚 %s\n────────────────────\n%s", t.Title, t.Body)
				_, _, err = b.tgAPI(token, method, p, 20*time.Second)
			}
		}
		if err == nil {
			if overflow != "" {
				b.sendKB(token, chatID, overflow, kb)
			}
			return true
		}
	}
	return b.sendKB(token, chatID, body, kb) > 0
}

// ── Client Bot: «📚 آموزش» ──

func (b *Bot) showClientTutorialsHome(token string, u *db.User, msgID int64, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	tuts, _ := b.store.ListTutorials(b.botID, "", true)
	counts := map[string]int{}
	for _, t := range tuts {
		counts[t.Category]++
	}
	catLbl := func(key, base string) string {
		if n := counts[key]; n > 0 {
			return fmt.Sprintf("%s (%d)", base, n)
		}
		return base
	}
	kb := [][]map[string]string{
		{btnE(st, "tut_android", catLbl("android", "🤖 اندروید (Android)"), "mb:tut:android"), btnE(st, "tut_ios", catLbl("ios", "🍎 آیفون (iOS)"), "mb:tut:ios")},
		{btnE(st, "tut_windows", catLbl("windows", "🪟 ویندوز (Windows)"), "mb:tut:windows"), btnE(st, "tut_mac", catLbl("mac", "💻 مک (macOS)"), "mb:tut:mac")},
	}
	if counts["linux"] > 0 || counts["general"] > 0 {
		var row []map[string]string
		if counts["linux"] > 0 {
			row = append(row, btnE(st, "tut_linux", catLbl("linux", "🐧 لینوکس"), "mb:tut:linux"))
		}
		if counts["general"] > 0 {
			row = append(row, btnE(st, "tut_general", catLbl("general", "📚 آموزش‌های عمومی"), "mb:tut:general"))
		}
		kb = append(kb, row)
	}
	if db.BoolVal(st.QuickAppEnabled, true) {
		kb = append(kb, []map[string]string{btnSE(st, "order_quickapp", "📲 افزودن سریع سرورها به برنامه", "mb:quickapp:menu", "primary", colOn)})
	}
	kb = append(kb, []map[string]string{btnE(st, "back_menu", b.btRaw(st, "back_to_menu_btn"), "mb:home")})
	b.render(token, u.ID, msgID, b.expandVars(st.HelpText, u, st), kb)
}

func (b *Bot) showClientTutorialCategory(token string, u *db.User, msgID int64, osName string, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	tuts, _ := b.store.ListTutorials(b.botID, osName, true)
	if len(tuts) == 1 && tuts[0].MediaFileID != "" {
		b.showClientTutorialItem(token, u, msgID, tuts[0].ID, st)
		return
	}
	if len(tuts) > 0 {
		var kb [][]map[string]string
		for _, t := range tuts {
			ce := strings.TrimSpace(t.CustomEmojiID)
			ic := "📄 "
			if t.MediaType == "video" {
				ic = "🎬 "
			} else if t.MediaType == "photo" {
				ic = "🖼️ "
			}
			lbl := ic + truncateRunes(t.Title, 44)
			if ce != "" {
				lbl = truncateRunes(t.Title, 44)
			}
			m := btn(lbl, fmt.Sprintf("mb:tutid:%d", t.ID))
			if ce != "" {
				m["icon_custom_emoji_id"] = ce
			}
			kb = append(kb, []map[string]string{m})
		}
		if db.BoolVal(st.QuickAppEnabled, true) {
			kb = append(kb, []map[string]string{btnSE(st, "order_quickapp", "📲 افزودن سریع سرویس من به برنامه", "mb:quickapp:menu", "primary", colOn)})
		}
		kb = append(kb, []map[string]string{btnE(st, "back", "‹ دسته‌بندی آموزش‌ها", "mb:help"), btnE(st, "back_menu", b.btRaw(st, "back_to_menu_btn"), "mb:home")})
		b.render(token, u.ID, msgID,
			fmt.Sprintf("<b>%s — لیست آموزش‌ها</b>\n────────────────────\nآموزش مورد نظر را انتخاب کنید:", tutorialCatLabel(osName)), kb)
		return
	}
	// Fallback to legacy single-text OS tutorial fields so existing installs lose nothing.
	txt := st.HelpText
	switch osName {
	case "android":
		if strings.TrimSpace(st.TutorialAndroid) != "" {
			txt = st.TutorialAndroid
		}
	case "ios":
		if strings.TrimSpace(st.TutorialIOS) != "" {
			txt = st.TutorialIOS
		}
	case "windows":
		if strings.TrimSpace(st.TutorialWindows) != "" {
			txt = st.TutorialWindows
		}
	case "mac":
		if strings.TrimSpace(st.TutorialMac) != "" {
			txt = st.TutorialMac
		}
	}
	tkb := [][]map[string]string{}
	if db.BoolVal(st.QuickAppEnabled, true) {
		tkb = append(tkb, []map[string]string{btnSE(st, "order_quickapp", "📲 افزودن سریع سرویس من به برنامه", "mb:quickapp:menu", "primary", colOn)})
	}
	tkb = append(tkb, []map[string]string{btnE(st, "back", "‹ انتخاب سیستم‌عامل دیگر", "mb:help"), btnE(st, "back_menu", b.btRaw(st, "back_to_menu_btn"), "mb:home")})
	b.render(token, u.ID, msgID, b.expandVars(txt, u, st), tkb)
}

func (b *Bot) showClientTutorialItem(token string, u *db.User, msgID, tutID int64, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	t, err := b.store.GetTutorial(tutID)
	if err != nil || t == nil || t.BotID != b.botID || !t.Enabled {
		b.showClientTutorialsHome(token, u, msgID, st)
		return
	}
	tCopy := *t
	tCopy.Body = b.expandVars(t.Body, u, st)
	var kb [][]map[string]string
	if strings.TrimSpace(t.VideoURL) != "" {
		lbl := strings.TrimSpace(t.ButtonLabel)
		if lbl == "" {
			lbl = "🔗 مشاهده / دانلود آموزش"
		}
		um := ubtnS(lbl, strings.TrimSpace(t.VideoURL), "primary", colOn)
		if ce := strings.TrimSpace(t.CustomEmojiID); ce != "" {
			um["icon_custom_emoji_id"] = ce
		}
		kb = append(kb, []map[string]string{um})
	}
	if db.BoolVal(st.QuickAppEnabled, true) {
		kb = append(kb, []map[string]string{btnSE(st, "order_quickapp", "📲 افزودن سریع سرویس به برنامه", "mb:quickapp:menu", "success", colOn)})
	}
	kb = append(kb, []map[string]string{
		btnE(st, "back", "‹ بازگشت", "mb:tut:"+t.Category),
		btnE(st, "back_menu", b.btRaw(st, "back_to_menu_btn"), "mb:home"),
	})
	if tCopy.MediaFileID != "" {
		b.sendTutorialItemTo(token, u.ID, &tCopy, kb)
		return
	}
	b.render(token, u.ID, msgID, fmt.Sprintf("<b>📚 %s</b>\n────────────────────\n%s", esc(tCopy.Title), tCopy.Body), kb)
}

// ── Admin Bot: «📚 مدیریت آموزش‌ها» ──

func (b *Bot) handleAdminTutorialsCallback(token string, u *db.User, msgID int64, data string, op *db.AdminBotOperator, st db.Settings) bool {
	if data != "ab:tut" && !strings.HasPrefix(data, "ab:tut:") {
		return false
	}
	uid := u.ID
	if op == nil || (!op.SuperAdmin && !op.CanOrders && !op.CanUsers) {
		b.render(token, uid, msgID, "✕ دسترسی مدیریت آموزش‌ها برای شما فعال نیست.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		return true
	}
	colOn := db.BoolVal(st.ColoredButtons, true)
	switch {
	case data == "ab:tut":
		b.showAdminTutorialsList(token, uid, msgID, st)
	case data == "ab:tut:new":
		var kb [][]map[string]string
		for i := 0; i < len(tutorialCats); i += 2 {
			row := []map[string]string{btn(tutorialCats[i].Label, "ab:tut:cat:"+tutorialCats[i].Key)}
			if i+1 < len(tutorialCats) {
				row = append(row, btn(tutorialCats[i+1].Label, "ab:tut:cat:"+tutorialCats[i+1].Key))
			}
			kb = append(kb, row)
		}
		kb = append(kb, []map[string]string{btn("× انصراف", "ab:tut")})
		b.render(token, uid, msgID, "<b>➕ افزودن آموزش جدید (۱/۳ — دسته‌بندی)</b>\n────────────────────\nدسته‌بندی یا سیستم‌عامل این آموزش را انتخاب کنید:", kb)
	case strings.HasPrefix(data, "ab:tut:cat:"):
		cat := strings.TrimPrefix(data, "ab:tut:cat:")
		b.setAdminWiz(uid, &adminWizard{Step: "adm_tut_title", TutCat: cat, MenuMsgID: msgID})
		b.render(token, uid, msgID,
			fmt.Sprintf("<b>➕ افزودن آموزش (%s — ۲/۳ — عنوان)</b>\n────────────────────\nعنوان کوتاه و واضح آموزش را بنویسید (مثلاً <code>آموزش اتصال با v2rayNG</code>):", tutorialCatLabel(cat)),
			[][]map[string]string{{btn("× انصراف", "ab:tut")}})
	case strings.HasPrefix(data, "ab:tut:v:"):
		tid, _ := strconv.ParseInt(strings.TrimPrefix(data, "ab:tut:v:"), 10, 64)
		b.showAdminTutorialDetail(token, uid, msgID, tid, st)
	case strings.HasPrefix(data, "ab:tut:prev:"):
		tid, _ := strconv.ParseInt(strings.TrimPrefix(data, "ab:tut:prev:"), 10, 64)
		if t, err := b.store.GetTutorial(tid); err == nil && t.BotID == b.botID {
			var kb [][]map[string]string
			if strings.TrimSpace(t.VideoURL) != "" {
				lbl := strings.TrimSpace(t.ButtonLabel)
				if lbl == "" {
					lbl = "🔗 مشاهده / دانلود"
				}
				kb = append(kb, []map[string]string{ubtnS(lbl, t.VideoURL, "primary", colOn)})
			}
			kb = append(kb, []map[string]string{btn("‹ بازگشت به آموزش", fmt.Sprintf("ab:tut:v:%d", t.ID))})
			b.sendTutorialItemTo(token, uid, t, kb)
		}
	case strings.HasPrefix(data, "ab:tut:tog:"):
		tid, _ := strconv.ParseInt(strings.TrimPrefix(data, "ab:tut:tog:"), 10, 64)
		_, _ = b.store.ToggleTutorial(b.botID, tid)
		b.showAdminTutorialDetail(token, uid, msgID, tid, st)
	case strings.HasPrefix(data, "ab:tut:edbody:"):
		tid, _ := strconv.ParseInt(strings.TrimPrefix(data, "ab:tut:edbody:"), 10, 64)
		b.setAdminWiz(uid, &adminWizard{Step: "adm_tut_edit_body", TutID: tid, MenuMsgID: msgID})
		b.render(token, uid, msgID,
			"<b>✏️ ویرایش متن / ویدیو / تصویر آموزش</b>\n────────────────────\nمتن جدید، یا یک <b>ویدیو / تصویر / فایل</b> همراه کپشن را مستقیماً در همین چت بفرستید:",
			[][]map[string]string{{btn("× انصراف", fmt.Sprintf("ab:tut:v:%d", tid))}})
	case strings.HasPrefix(data, "ab:tut:del:"):
		tid, _ := strconv.ParseInt(strings.TrimPrefix(data, "ab:tut:del:"), 10, 64)
		_ = b.store.DeleteTutorial(b.botID, tid)
		b.showAdminTutorialsList(token, uid, msgID, st)
	}
	return true
}

func (b *Bot) showAdminTutorialsList(token string, uid, msgID int64, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	tuts, _ := b.store.ListTutorials(b.botID, "", false)
	lines := []string{
		fmt.Sprintf("▪ تعداد کل آموزش‌ها: <b>%d</b>", len(tuts)),
		"<i>آموزش‌های فعال هم در ربات کلاینت (بخش آموزش) و هم در پنل و وب‌اپ نمایش داده می‌شوند. می‌توانید ویدیو یا عکس آموزش را مستقیماً اینجا ارسال کنید!</i>",
	}
	kb := [][]map[string]string{
		{btnS("➕ افزودن آموزش جدید", "ab:tut:new", "success", colOn)},
	}
	for _, t := range tuts {
		mark := "●"
		if !t.Enabled {
			mark = "○"
		}
		med := ""
		if t.MediaType == "video" {
			med = " 🎬"
		} else if t.MediaType == "photo" {
			med = " 🖼️"
		} else if t.MediaType == "document" {
			med = " 📄"
		}
		kb = append(kb, []map[string]string{
			btn(fmt.Sprintf("%s [%s]%s %s", mark, tutorialCatLabel(t.Category), med, truncateRunes(t.Title, 30)), fmt.Sprintf("ab:tut:v:%d", t.ID)),
		})
	}
	kb = append(kb, []map[string]string{btn("‹ منوی ربات ادمین", "ab:home")})
	b.render(token, uid, msgID, b.formatCard(st, "مدیریت آموزش‌ها", lines), kb)
}

func (b *Bot) showAdminTutorialDetail(token string, uid, msgID, tutID int64, st db.Settings) {
	t, err := b.store.GetTutorial(tutID)
	if err != nil || t == nil || t.BotID != b.botID {
		b.showAdminTutorialsList(token, uid, msgID, st)
		return
	}
	colOn := db.BoolVal(st.ColoredButtons, true)
	medDesc := "متنی"
	if t.MediaType != "" {
		medDesc = t.MediaType + " (ذخیره‌شده در تلگرام)"
	}
	linkDesc := "ندارد"
	if t.VideoURL != "" {
		linkDesc = t.VideoURL
	}
	lines := []string{
		fmt.Sprintf("▪ عنوان: <b>%s</b>", esc(t.Title)),
		fmt.Sprintf("▪ دسته: <b>%s</b> | وضعیت: <b>%s</b>", tutorialCatLabel(t.Category), boolBadge(t.Enabled)),
		fmt.Sprintf("▪ نوع رسانه: <code>%s</code>", esc(medDesc)),
		fmt.Sprintf("▪ لینک/دکمه: <code>%s</code>", esc(truncateRunes(linkDesc, 60))),
		fmt.Sprintf("▪ خلاصه متن: <i>%s</i>", esc(truncateRunes(t.Body, 160))),
	}
	kb := [][]map[string]string{
		{btnS("👁 پیش‌نمایش واقعی", fmt.Sprintf("ab:tut:prev:%d", t.ID), "primary", colOn), btn(boolBadge(t.Enabled), fmt.Sprintf("ab:tut:tog:%d", t.ID))},
		{btn("✏️ تغییر متن / ویدیو / عکس", fmt.Sprintf("ab:tut:edbody:%d", t.ID))},
		{btnS("🗑 حذف آموزش", fmt.Sprintf("ab:tut:del:%d", t.ID), "danger", colOn), btn("‹ لیست آموزش‌ها", "ab:tut")},
	}
	b.render(token, uid, msgID, b.formatCard(st, fmt.Sprintf("آموزش #%d", t.ID), lines), kb)
}

func (b *Bot) handleAdminTutorialWizardInput(token string, u *db.User, w *adminWizard, text, caption, fileID, mediaType string, st db.Settings) {
	uid := u.ID
	colOn := db.BoolVal(st.ColoredButtons, true)
	switch w.Step {
	case "adm_tut_title":
		title := strings.TrimSpace(text)
		if title == "" {
			b.render(token, uid, w.MenuMsgID, "✕ عنوان نمی‌تواند خالی باشد. دوباره ارسال کنید:", [][]map[string]string{{btn("× انصراف", "ab:tut")}})
			return
		}
		w.TutTitle = title
		w.Step = "adm_tut_body"
		b.setAdminWiz(uid, w)
		b.render(token, uid, w.MenuMsgID,
			"<b>➕ افزودن آموزش (۳/۳ — محتوا یا رسانه)</b>\n────────────────────\nالان یکی از این‌ها را بفرستید:\n▪ یک <b>متن آموزشی</b>\n▪ یا یک <b>ویدیو / تصویر / فایل</b> همراه با توضیحات (کپشن)!",
			[][]map[string]string{{btn("× انصراف", "ab:tut")}})

	case "adm_tut_body":
		body := strings.TrimSpace(text)
		if fileID != "" {
			body = strings.TrimSpace(caption)
		}
		if body == "" && fileID == "" {
			b.render(token, uid, w.MenuMsgID, "✕ لطفاً متن یا یک ویدیو/تصویر/فایل ارسال کنید:", [][]map[string]string{{btn("× انصراف", "ab:tut")}})
			return
		}
		t := &db.Tutorial{
			BotID:       b.botID,
			Title:       w.TutTitle,
			Category:    w.TutCat,
			Body:        body,
			MediaType:   mediaType,
			MediaFileID: fileID,
			Enabled:     true,
		}
		tid, err := b.store.CreateTutorial(t)
		b.setAdminWiz(uid, nil)
		if err != nil {
			b.render(token, uid, w.MenuMsgID, "✕ خطا در ذخیره: <code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ لیست آموزش‌ها", "ab:tut")}})
			return
		}
		b.render(token, uid, w.MenuMsgID,
			fmt.Sprintf("✓ آموزش <b>%s</b> ثبت شد و الان در ربات کلاینت، پنل و وب‌اپ فعال است!", esc(t.Title)),
			[][]map[string]string{
				{btnS("👁 مشاهده / مدیریت", fmt.Sprintf("ab:tut:v:%d", tid), "primary", colOn)},
				{btn("‹ لیست آموزش‌ها", "ab:tut")},
			})

	case "adm_tut_edit_body":
		existing, err := b.store.GetTutorial(w.TutID)
		b.setAdminWiz(uid, nil)
		if err != nil || existing == nil || existing.BotID != b.botID {
			b.showAdminTutorialsList(token, uid, w.MenuMsgID, st)
			return
		}
		if fileID != "" {
			existing.MediaFileID = fileID
			existing.MediaType = mediaType
			if strings.TrimSpace(caption) != "" {
				existing.Body = strings.TrimSpace(caption)
			}
		} else if strings.TrimSpace(text) != "" {
			existing.Body = strings.TrimSpace(text)
			existing.MediaFileID = ""
			existing.MediaType = ""
		}
		_ = b.store.UpdateTutorial(existing)
		b.showAdminTutorialDetail(token, uid, w.MenuMsgID, existing.ID, st)
	}
}
