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
	var c db.Category
	if !readJSON(w, r, &c) {
		return
	}
	c.BotID = s.resolveBotID(r)
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		fail(w, 400, "category name is required")
		return
	}
	c.Enabled = true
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

func (s *Server) handleCreateProduct(w http.ResponseWriter, r *http.Request) {
	var p db.Product
	if !readJSON(w, r, &p) {
		return
	}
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
	if p.ServerID > 0 {
		if sv, err := s.store.GetServer(p.ServerID, false); err != nil || sv.BotID != p.BotID {
			fail(w, 400, "invalid server_id for this bot")
			return
		}
	}
	if p.PriceUSD == "" {
		p.PriceUSD = "0"
	}
	p.Enabled = true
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
	var p db.Product
	if !readJSON(w, r, &p) {
		return
	}
	p.ID = id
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
	if p.ServerID > 0 {
		if sv, err := s.store.GetServer(p.ServerID, false); err != nil || sv.BotID != p.BotID {
			fail(w, 400, "invalid server_id for this bot")
			return
		}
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
