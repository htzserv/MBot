package api

import (
	"net/http"
	"strings"

	"github.com/htzserv/MBot/internal/db"
)

func (s *Server) handleListCategories(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListCategories(s.resolveBotID(r), false)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "categories": list})
}

func (s *Server) handleCreateCategory(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name          string `json:"name"`
		Description   string `json:"description"`
		CustomEmojiID string `json:"custom_emoji_id"`
		SortOrder     int    `json:"sort_order"`
		Enabled       *bool  `json:"enabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	c := db.Category{
		BotID:         s.resolveBotID(r),
		Name:          strings.TrimSpace(req.Name),
		Description:   req.Description,
		CustomEmojiID: strings.TrimSpace(req.CustomEmojiID),
		SortOrder:     req.SortOrder,
		Enabled:       db.BoolVal(req.Enabled, true),
	}
	if c.Name == "" {
		fail(w, 400, "category name is required")
		return
	}
	id, err := s.store.AddCategory(&c)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleUpdateCategory(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Name          string `json:"name"`
		Description   string `json:"description"`
		CustomEmojiID string `json:"custom_emoji_id"`
		SortOrder     int    `json:"sort_order"`
		Enabled       *bool  `json:"enabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		fail(w, 400, "category name is required")
		return
	}
	c := db.Category{
		ID:            id,
		BotID:         s.resolveBotID(r),
		Name:          name,
		Description:   req.Description,
		CustomEmojiID: strings.TrimSpace(req.CustomEmojiID),
		SortOrder:     req.SortOrder,
		Enabled:       db.BoolVal(req.Enabled, true),
	}
	if err := s.store.UpdateCategory(&c); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleDeleteCategory(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	_ = s.store.DeleteCategory(s.resolveBotID(r), id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleListProducts(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListProducts(s.resolveBotID(r), 0, false)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "products": list})
}

func (s *Server) validateProductRefs(botID, serverID, categoryID, groupID int64) string {
	if serverID > 0 {
		if sv, err := s.store.GetServer(serverID, false); err != nil || sv.BotID != botID {
			return "invalid server_id for this bot"
		}
	}
	if categoryID > 0 {
		cats, _ := s.store.ListCategories(botID, false)
		ok := false
		for _, c := range cats {
			if c.ID == categoryID {
				ok = true
				break
			}
		}
		if !ok {
			return "invalid category_id for this bot"
		}
	}
	if groupID > 0 {
		grps, _ := s.store.ListUserGroups(botID)
		ok := false
		for _, g := range grps {
			if g.ID == groupID {
				ok = true
				break
			}
		}
		if !ok {
			return "invalid group_id for this bot"
		}
	}
	return ""
}

func (s *Server) handleCreateProduct(w http.ResponseWriter, r *http.Request) {
	var req struct {
		db.Product
		Enabled *bool `json:"enabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	p := req.Product
	p.BotID = s.resolveBotID(r)
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		fail(w, 400, "product name is required")
		return
	}
	if p.Kind != "vpn_3xui" && p.Kind != "digital_stock" && p.Kind != "manual_service" && p.Kind != "mlicense" {
		p.Kind = "vpn_3xui"
	}
	if p.PriceIRR < 0 {
		fail(w, 400, "price cannot be negative")
		return
	}
	if msg := s.validateProductRefs(p.BotID, p.ServerID, p.CategoryID, p.GroupID); msg != "" {
		fail(w, 400, msg)
		return
	}
	if p.PriceUSD == "" {
		p.PriceUSD = "0"
	}
	p.Enabled = db.BoolVal(req.Enabled, true)
	id, err := s.store.AddProduct(&p)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleUpdateProduct(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	botID := s.resolveBotID(r)
	existing, err := s.store.GetProduct(id)
	if err != nil || existing.BotID != botID {
		fail(w, 404, "product not found")
		return
	}
	// Decode on top of existing product so omitted optional fields (e.g. mlicense_plan_json, custom_emoji_id, sort_order) are preserved.
	p := *existing
	if !readJSON(w, r, &p) {
		return
	}
	p.ID = id
	p.BotID = botID
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		fail(w, 400, "product name is required")
		return
	}
	if p.Kind != "vpn_3xui" && p.Kind != "digital_stock" && p.Kind != "manual_service" && p.Kind != "mlicense" {
		p.Kind = "vpn_3xui"
	}
	if p.PriceIRR < 0 {
		fail(w, 400, "price cannot be negative")
		return
	}
	if msg := s.validateProductRefs(p.BotID, p.ServerID, p.CategoryID, p.GroupID); msg != "" {
		fail(w, 400, msg)
		return
	}
	if err := s.store.UpdateProduct(&p); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleDeleteProduct(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	_ = s.store.DeleteProduct(s.resolveBotID(r), id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleListStock(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if p, err := s.store.GetProduct(id); err != nil || p.BotID != s.resolveBotID(r) {
		fail(w, 404, "product not found")
		return
	}
	items, err := s.store.ListStockItems(id)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "items": items})
}

func (s *Server) handleAddStock(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if p, err := s.store.GetProduct(id); err != nil || p.BotID != s.resolveBotID(r) {
		fail(w, 404, "product not found")
		return
	}
	var req struct {
		RawLines string `json:"raw_lines"`
		Note     string `json:"note"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	lines := strings.Split(req.RawLines, "\n")
	added, err := s.store.AddStockItemsBulk(id, lines, strings.TrimSpace(req.Note))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "added": added})
}

func (s *Server) handleDeleteStock(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	_ = s.store.DeleteStockItem(s.resolveBotID(r), id)
	writeJSON(w, 200, map[string]any{"ok": true})
}
