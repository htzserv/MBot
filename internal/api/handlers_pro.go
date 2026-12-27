package api

import (
	"encoding/csv"
	"fmt"
	"html"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
)

func (s *Server) handleAnalytics(w http.ResponseWriter, r *http.Request) {
	days := 7
	if d, err := strconv.Atoi(r.URL.Query().Get("days")); err == nil && d >= 7 && d <= 30 {
		days = d
	}
	sum := s.store.GetAnalytics(s.resolveBotID(r), days)
	writeJSON(w, 200, map[string]any{"ok": true, "analytics": sum})
}

func (s *Server) handleListAuditLogs(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListAuditLogs(s.resolveBotID(r), 100)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "logs": list})
}

func (s *Server) handleListGiftCards(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	list, err := s.store.ListGiftCards(botID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	cats, _ := s.store.ListCategories(botID, false)
	prods, _ := s.store.ListProducts(botID, 0, false)
	writeJSON(w, 200, map[string]any{"ok": true, "cards": list, "categories": cats, "products": prods})
}

func (s *Server) handleCreateGiftCards(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AmountIRR        int64  `json:"amount_irr"`
		Count            int    `json:"count"`
		Note             string `json:"note"`
		CardTitle        string `json:"card_title"`
		TargetUserID     int64  `json:"target_user_id"`
		TargetCategoryID int64  `json:"target_category_id"`
		TargetProductID  int64  `json:"target_product_id"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	botID := s.resolveBotID(r)
	cards, err := s.store.CreateGiftCardsEx(botID, db.GiftCardCreateInput{
		AmountIRR:        req.AmountIRR,
		Count:            req.Count,
		Note:             req.Note,
		CardTitle:        req.CardTitle,
		TargetUserID:     req.TargetUserID,
		TargetCategoryID: req.TargetCategoryID,
		TargetProductID:  req.TargetProductID,
	})
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "giftcard.create", fmt.Sprintf("%d x %d T (uid=%d cat=%d prod=%d)", len(cards), req.AmountIRR, req.TargetUserID, req.TargetCategoryID, req.TargetProductID), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "cards": cards, "message": fmt.Sprintf("%d کارت هدیه ساخته شد.", len(cards))})
}

func (s *Server) handleSendGiftCardPhoto(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	botID := s.resolveBotID(r)
	g, err := s.store.GetGiftCard(botID, id)
	if err != nil || g == nil {
		fail(w, 404, "کارت هدیه یافت نشد")
		return
	}
	if err := r.ParseMultipartForm(12 << 20); err != nil {
		fail(w, 400, "فرمت فایل نامعتبر است")
		return
	}
	f, _, err := r.FormFile("photo")
	if err != nil {
		fail(w, 400, "تصویر کارت هدیه ارسال نشده است")
		return
	}
	defer f.Close()
	imgBytes, err := io.ReadAll(io.LimitReader(f, 10<<20))
	if err != nil || len(imgBytes) < 100 {
		fail(w, 400, "تصویر کارت هدیه نامعتبر است")
		return
	}
	chatID, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("chat_id")), 10, 64)
	if chatID == 0 {
		chatID = g.TargetUserID
	}
	caption := strings.TrimSpace(r.FormValue("caption"))
	if caption == "" {
		st := s.store.GetBotSettings(botID)
		brand := strings.TrimSpace(st.BrandName)
		if brand == "" {
			brand = "DEDPROXY"
		}
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("🎁 <b>کارت هدیه %s</b>\n────────────────────\n", html.EscapeString(brand)))
		sb.WriteString(fmt.Sprintf("▪ کد هدیه: <code>%s</code>\n", html.EscapeString(g.Code)))
		sb.WriteString(fmt.Sprintf("▪ مبلغ: <b>%d تومان</b>\n", g.AmountIRR))
		if g.Note != "" {
			sb.WriteString(fmt.Sprintf("▪ مناسبت / دلیل: <b>%s</b>\n", html.EscapeString(g.Note)))
		}
		if g.TargetProductID > 0 {
			if p, perr := s.store.GetProduct(g.TargetProductID); perr == nil && p != nil {
				sb.WriteString(fmt.Sprintf("▪ قابل استفاده برای محصول: <b>%s</b>\n", html.EscapeString(p.Name)))
			}
		} else if g.TargetCategoryID > 0 {
			if cats, cerr := s.store.ListCategories(botID, false); cerr == nil {
				for _, c := range cats {
					if c.ID == g.TargetCategoryID {
						sb.WriteString(fmt.Sprintf("▪ قابل استفاده برای دسته‌بندی: <b>%s</b>\n", html.EscapeString(c.Name)))
						break
					}
				}
			}
		}
		sb.WriteString("\nبرای فعال‌سازی روی دکمه زیر بزنید 👇")
		caption = sb.String()
	}
	if err := s.bots.SendGiftCardPhoto(botID, chatID, "giftcard-"+g.Code+".png", imgBytes, caption, g.Code); err != nil {
		fail(w, 502, "خطا در ارسال تلگرام: "+err.Error())
		return
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "giftcard.send", fmt.Sprintf("code=%s -> chat=%d", g.Code, chatID), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "کارت هدیه با موفقیت در تلگرام ارسال شد!"})
}

func (s *Server) handleDeleteGiftCard(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	_ = s.store.DeleteGiftCard(s.resolveBotID(r), id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func csvSafe(v string) string {
	trimmed := strings.TrimLeft(v, " \t\r\n")
	if len(v) > 0 && (v[0] == '=' || v[0] == '+' || v[0] == '-' || v[0] == '@' || v[0] == '\t' || v[0] == '\r' || v[0] == '\n') {
		return "'" + v
	}
	if len(trimmed) > 0 && (trimmed[0] == '=' || trimmed[0] == '+' || trimmed[0] == '-' || trimmed[0] == '@') {
		return "'" + v
	}
	return v
}

func (s *Server) handleExportOrdersCSV(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	ords, err := s.store.ListOrders(botID, 0, 10000)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=mbot-bot%d-orders-%s.csv", botID, time.Now().Format("20060102")))
	// UTF-8 BOM for clean Persian rendering in Microsoft Excel
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"OrderCode", "UserID", "Username", "Product", "Kind", "AmountIRR", "Status", "ClientEmail", "SubURL", "CreatedAt"})
	for _, o := range ords {
		_ = cw.Write([]string{
			csvSafe(o.OrderCode), strconv.FormatInt(o.UserID, 10), csvSafe(o.Username), csvSafe(o.ProductName), o.ProductKind,
			strconv.FormatInt(o.AmountIRR, 10), o.Status, csvSafe(o.ClientEmail), csvSafe(o.SubURL),
			time.Unix(o.CreatedAt, 0).Format("2006-01-02 15:04:05"),
		})
	}
	cw.Flush()
}

func (s *Server) handleExportUsersCSV(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	users, _, err := s.store.ListUsers(botID, "", 10000, 0)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=mbot-bot%d-users-%s.csv", botID, time.Now().Format("20060102")))
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"UserID", "FullName", "Username", "Group", "BalanceIRR", "Orders", "Blocked", "JoinedAt"})
	for _, u := range users {
		blk := "no"
		if u.Blocked {
			blk = "yes"
		}
		_ = cw.Write([]string{
			strconv.FormatInt(u.ID, 10), csvSafe(u.FullName), csvSafe(u.Username), csvSafe(u.GroupName),
			strconv.FormatInt(u.BalanceIRR, 10), strconv.Itoa(u.OrderCount), blk,
			time.Unix(u.CreatedAt, 0).Format("2006-01-02 15:04:05"),
		})
	}
	cw.Flush()
}
