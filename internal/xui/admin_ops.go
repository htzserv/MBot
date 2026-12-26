package xui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/netutil"
)

type LiveClientRecord struct {
	Email      string
	UUID       string
	SubID      string
	Enable     bool
	Up         int64
	Down       int64
	Total      int64
	ExpiryTime int64 // ms
	IPLimit    int
	ResetDays  int
	Comment    string
	InboundIDs []int
}

// fetchRawInboundsJSON returns the raw `obj` array from /panel/api/inbounds/list (with clients & clientStats).
func (c *Client) fetchRawInboundsJSON() ([]map[string]any, error) {
	useBearer, err := c.ensureAuth()
	if err != nil {
		return nil, err
	}
	var body []byte
	var statusCode int
	var lastErr error
	for _, base := range c.candidateBases() {
		req, err := http.NewRequest("GET", base+"/panel/api/inbounds/list", nil)
		if err != nil {
			lastErr = err
			continue
		}
		c.applyHeaders(req, useBearer)
		resp, err := c.HTTP.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		body, statusCode, lastErr = b, resp.StatusCode, nil
		if resp.StatusCode != 404 {
			break
		}
	}
	if statusCode == 0 && lastErr != nil {
		return nil, lastErr
	}
	if statusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", statusCode)
	}
	body = bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf})
	var out struct {
		Success bool             `json:"success"`
		Msg     string           `json:"msg"`
		Obj     []map[string]any `json:"obj"`
	}
	if err := json.Unmarshal(body, &out); err != nil || !out.Success {
		return nil, fmt.Errorf("inbounds list failed: %s", out.Msg)
	}
	return out.Obj, nil
}

func jsonInt64(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return n
	default:
		return 0
	}
}

func jsonStr(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func jsonBool(v any, def bool) bool {
	switch t := v.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		l := strings.ToLower(strings.TrimSpace(t))
		return l == "true" || l == "1"
	default:
		return def
	}
}

// fetchBearerClientsList queries unified Bearer client-list endpoints (if supported by the 3X-UI fork)
// so expired, depleted, disabled, or detached clients can always be found by subId, UUID, or case-insensitive email.
func (c *Client) fetchBearerClientsList() []LiveClientRecord {
	if strings.TrimSpace(c.APIToken) == "" {
		return nil
	}
	fastHC := netutil.MakeHTTPClient(8*time.Second, c.socksProxy, true)
	parseArr := func(arr []any) []LiveClientRecord {
		var out []LiveClientRecord
		for _, item := range arr {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			cl := m
			var inbIDs []int
			if nested, ok := m["client"].(map[string]any); ok && len(nested) > 0 {
				cl = nested
			}
			if rawIDs, ok := m["inboundIds"].([]any); ok {
				for _, x := range rawIDs {
					if id := int(jsonInt64(x)); id > 0 {
						inbIDs = append(inbIDs, id)
					}
				}
			}
			em := strings.TrimSpace(jsonStr(cl["email"]))
			uid := strings.TrimSpace(jsonStr(cl["id"]))
			if uid == "" {
				uid = strings.TrimSpace(jsonStr(cl["uuid"]))
			}
			if uid == "" {
				uid = strings.TrimSpace(jsonStr(cl["password"]))
			}
			sid := strings.TrimSpace(jsonStr(cl["subId"]))
			if sid == "" {
				sid = strings.TrimSpace(jsonStr(cl["sub_id"]))
			}
			if em == "" && uid == "" && sid == "" {
				continue
			}
			tot := jsonInt64(cl["totalGB"])
			if tot == 0 {
				tot = jsonInt64(cl["total"])
			}
			out = append(out, LiveClientRecord{
				Email:      em,
				UUID:       uid,
				SubID:      sid,
				Enable:     jsonBool(cl["enable"], true),
				Up:         jsonInt64(cl["up"]),
				Down:       jsonInt64(cl["down"]),
				Total:      tot,
				ExpiryTime: jsonInt64(cl["expiryTime"]),
				IPLimit:    int(jsonInt64(cl["limitIp"])),
				ResetDays:  int(jsonInt64(cl["reset"])),
				Comment:    jsonStr(cl["comment"]),
				InboundIDs: inbIDs,
			})
		}
		return out
	}

	for _, ep := range []string{"/panel/api/clients/list", "/panel/api/clients", "/panel/api/client/list"} {
		for _, base := range c.candidateBases() {
			req, err := http.NewRequest("GET", base+ep, nil)
			if err != nil {
				continue
			}
			c.applyHeaders(req, true)
			resp, err := fastHC.Do(req)
			if err != nil {
				continue
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
			resp.Body.Close()
			if resp.StatusCode != 200 {
				continue
			}
			body = bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf})
			var generic map[string]any
			if json.Unmarshal(body, &generic) == nil && generic != nil {
				if arr, ok := generic["obj"].([]any); ok {
					if recs := parseArr(arr); len(recs) > 0 {
						return recs
					}
				}
				if objM, ok := generic["obj"].(map[string]any); ok {
					for _, k := range []string{"clients", "list", "items"} {
						if arr, ok := objM[k].([]any); ok {
							if recs := parseArr(arr); len(recs) > 0 {
								return recs
							}
						}
					}
				}
			}
		}
	}
	return nil
}

func clientMatchRank(em, uid, sid, comment, q string) int {
	emL := strings.ToLower(strings.TrimSpace(em))
	uidL := strings.ToLower(strings.TrimSpace(uid))
	sidL := strings.ToLower(strings.TrimSpace(sid))
	cmtL := strings.ToLower(strings.TrimSpace(comment))
	if q == "" {
		return 0
	}
	if emL == q || uidL == q || sidL == q {
		return 3 // Exact case-insensitive match
	}
	if len(q) >= 3 && (strings.Contains(emL, q) || (sidL != "" && strings.Contains(sidL, q)) || (uidL != "" && strings.Contains(uidL, q))) {
		return 2 // Partial email / subId / UUID match
	}
	if len(q) >= 3 && cmtL != "" && strings.Contains(cmtL, q) {
		return 1 // Comment match
	}
	return 0
}

// FindClientLive searches a 3X-UI server live (100% case-insensitive!) by email, UUID, SubID, or comment,
// including expired, depleted, disabled, and detached clients across all inbounds & unified Bearer endpoints.
func (c *Client) FindClientLive(query string) (*LiveClientRecord, error) {
	rawQ := strings.TrimSpace(query)
	q := strings.ToLower(rawQ)
	if q == "" {
		return nil, errors.New("empty search query")
	}

	enrichTraffic := func(rec *LiveClientRecord) {
		if rec == nil || strings.TrimSpace(rec.Email) == "" {
			return
		}
		if tr, terr := c.GetClientTraffic(rec.Email); terr == nil && tr != nil {
			rec.Up = tr.Up
			rec.Down = tr.Down
			if tr.Total > 0 {
				rec.Total = tr.Total
			}
			if tr.ExpiryTime != 0 {
				rec.ExpiryTime = tr.ExpiryTime
			}
			if !tr.Enable {
				rec.Enable = false
			}
		}
	}

	// 1. Fast-path for Bearer Token API exact email lookup (uses fast 6s client + candidateBases)
	if c.AuthMode == "token" || c.isBearerMode() {
		if cl, inbIDs, exists, ok := c.getClientRawBearer(rawQ); ok && exists && len(cl) > 0 {
			rec := &LiveClientRecord{
				Email:      jsonStr(cl["email"]),
				UUID:       jsonStr(cl["id"]),
				SubID:      jsonStr(cl["subId"]),
				Enable:     jsonBool(cl["enable"], true),
				Total:      jsonInt64(cl["totalGB"]),
				ExpiryTime: jsonInt64(cl["expiryTime"]),
				IPLimit:    int(jsonInt64(cl["limitIp"])),
				ResetDays:  int(jsonInt64(cl["reset"])),
				Comment:    jsonStr(cl["comment"]),
				InboundIDs: inbIDs,
			}
			if rec.UUID == "" {
				rec.UUID = jsonStr(cl["uuid"])
			}
			if rec.UUID == "" {
				rec.UUID = jsonStr(cl["password"])
			}
			if rec.SubID == "" {
				rec.SubID = jsonStr(cl["sub_id"])
			}
			enrichTraffic(rec)
			return rec, nil
		}
	}

	// 2. Universal live scan across ALL inbounds (handles both string & object settings + ALL disabled/expired clients!)
	inbs, inbErr := c.fetchRawInboundsJSON()

	type statInfo struct {
		rawEmail             string
		up, down, total, exp int64
		en                   bool
		inbIDs               []int
	}
	statsMap := map[string]statInfo{}
	for _, inb := range inbs {
		inbID := int(jsonInt64(inb["id"]))
		if csArr, ok := inb["clientStats"].([]any); ok {
			for _, item := range csArr {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				rawEm := strings.TrimSpace(jsonStr(m["email"]))
				em := strings.ToLower(rawEm)
				if em == "" {
					continue
				}
				prev := statsMap[em]
				if prev.rawEmail == "" {
					prev.rawEmail = rawEm
				}
				prev.up += jsonInt64(m["up"])
				prev.down += jsonInt64(m["down"])
				if t := jsonInt64(m["total"]); t > prev.total {
					prev.total = t
				}
				if e := jsonInt64(m["expiryTime"]); e != 0 {
					prev.exp = e
				}
				prev.en = jsonBool(m["enable"], true)
				if inbID > 0 {
					prev.inbIDs = append(prev.inbIDs, inbID)
				}
				statsMap[em] = prev
			}
		}
	}

	// Scan all clients in every inbound (both string settings and map settings), preferring highest match rank!
	var best *LiveClientRecord
	bestRank := 0
	type rawEntry struct {
		inbID int
		cl    map[string]any
	}
	var allEntries []rawEntry

	for _, inb := range inbs {
		inbID := int(jsonInt64(inb["id"]))
		var settings map[string]any
		switch sv := inb["settings"].(type) {
		case string:
			if strings.TrimSpace(sv) != "" {
				_ = json.Unmarshal([]byte(sv), &settings)
			}
		case map[string]any:
			settings = sv
		}
		if settings == nil {
			continue
		}
		clients, _ := settings["clients"].([]any)
		for _, rawC := range clients {
			cl, ok := rawC.(map[string]any)
			if !ok {
				continue
			}
			allEntries = append(allEntries, rawEntry{inbID: inbID, cl: cl})
			em := strings.TrimSpace(jsonStr(cl["email"]))
			uid := strings.TrimSpace(jsonStr(cl["id"]))
			if uid == "" {
				uid = strings.TrimSpace(jsonStr(cl["uuid"]))
			}
			if uid == "" {
				uid = strings.TrimSpace(jsonStr(cl["password"]))
			}
			sid := strings.TrimSpace(jsonStr(cl["subId"]))
			if sid == "" {
				sid = strings.TrimSpace(jsonStr(cl["sub_id"]))
			}
			cmt := jsonStr(cl["comment"])
			rk := clientMatchRank(em, uid, sid, cmt, q)
			if rk > bestRank {
				bestRank = rk
				tot := jsonInt64(cl["totalGB"])
				if tot == 0 {
					tot = jsonInt64(cl["total"])
				}
				best = &LiveClientRecord{
					Email:      em,
					UUID:       uid,
					SubID:      sid,
					Enable:     jsonBool(cl["enable"], true),
					Total:      tot,
					ExpiryTime: jsonInt64(cl["expiryTime"]),
					IPLimit:    int(jsonInt64(cl["limitIp"])),
					ResetDays:  int(jsonInt64(cl["reset"])),
					Comment:    cmt,
				}
			}
		}
	}

	if best != nil {
		seenInb := map[int]bool{}
		seenStat := map[string]bool{}
		for _, ent := range allEntries {
			cl := ent.cl
			em := strings.TrimSpace(jsonStr(cl["email"]))
			uid := strings.TrimSpace(jsonStr(cl["id"]))
			if uid == "" {
				uid = strings.TrimSpace(jsonStr(cl["uuid"]))
			}
			if uid == "" {
				uid = strings.TrimSpace(jsonStr(cl["password"]))
			}
			sid := strings.TrimSpace(jsonStr(cl["subId"]))
			if sid == "" {
				sid = strings.TrimSpace(jsonStr(cl["sub_id"]))
			}
			same := (best.UUID != "" && strings.EqualFold(uid, best.UUID)) ||
				(best.SubID != "" && strings.EqualFold(sid, best.SubID)) ||
				(best.Email != "" && strings.EqualFold(em, best.Email))
			if !same {
				continue
			}
			if ent.inbID > 0 && !seenInb[ent.inbID] {
				seenInb[ent.inbID] = true
				best.InboundIDs = append(best.InboundIDs, ent.inbID)
			}
			emL := strings.ToLower(em)
			if emL != "" && !seenStat[emL] {
				seenStat[emL] = true
				if st, ok := statsMap[emL]; ok {
					best.Up += st.up
					best.Down += st.down
					if st.total > 0 && best.Total == 0 {
						best.Total = st.total
					}
					if st.exp != 0 && best.ExpiryTime == 0 {
						best.ExpiryTime = st.exp
					}
					if !st.en {
						best.Enable = false
					}
				}
			}
		}
		if c.AuthMode == "token" || c.isBearerMode() {
			enrichTraffic(best)
		}
		return best, nil
	}

	// 3. Unified Bearer Clients List fallback (catches expired/depleted/disabled clients detached from inbounds!)
	if c.AuthMode == "token" || c.isBearerMode() {
		recs := c.fetchBearerClientsList()
		var bestB *LiveClientRecord
		bestBRank := 0
		for i := range recs {
			rk := clientMatchRank(recs[i].Email, recs[i].UUID, recs[i].SubID, recs[i].Comment, q)
			if rk > bestBRank {
				bestBRank = rk
				cp := recs[i]
				bestB = &cp
			}
		}
		if bestB != nil {
			enrichTraffic(bestB)
			return bestB, nil
		}
	}

	// 4. Last fallback: clientStats scan (catches depleted/disabled clients whose entry remains in clientStats)
	var bestStat *statInfo
	bestSRank := 0
	for _, st := range statsMap {
		rk := clientMatchRank(st.rawEmail, "", "", "", q)
		if rk > bestSRank {
			bestSRank = rk
			cp := st
			bestStat = &cp
		}
	}
	if bestStat != nil {
		// If Bearer is available, fetch full client object (with subId & uuid) using exact cased email!
		if c.AuthMode == "token" || c.isBearerMode() {
			if cl, inbIDs, exists, ok := c.getClientRawBearer(bestStat.rawEmail); ok && exists && len(cl) > 0 {
				rec := &LiveClientRecord{
					Email:      jsonStr(cl["email"]),
					UUID:       jsonStr(cl["id"]),
					SubID:      jsonStr(cl["subId"]),
					Enable:     jsonBool(cl["enable"], bestStat.en),
					Up:         bestStat.up,
					Down:       bestStat.down,
					Total:      jsonInt64(cl["totalGB"]),
					ExpiryTime: jsonInt64(cl["expiryTime"]),
					IPLimit:    int(jsonInt64(cl["limitIp"])),
					ResetDays:  int(jsonInt64(cl["reset"])),
					Comment:    jsonStr(cl["comment"]),
					InboundIDs: inbIDs,
				}
				if rec.UUID == "" {
					rec.UUID = jsonStr(cl["password"])
				}
				if rec.Total == 0 {
					rec.Total = bestStat.total
				}
				if rec.ExpiryTime == 0 {
					rec.ExpiryTime = bestStat.exp
				}
				enrichTraffic(rec)
				return rec, nil
			}
		}
		return &LiveClientRecord{
			Email:      bestStat.rawEmail,
			Enable:     bestStat.en,
			Up:         bestStat.up,
			Down:       bestStat.down,
			Total:      bestStat.total,
			ExpiryTime: bestStat.exp,
			InboundIDs: bestStat.inbIDs,
		}, nil
	}

	if inbErr != nil {
		return nil, inbErr
	}
	return nil, errors.New("client not found on 3X-UI")
}

// ListAllClientsLive returns every unique client across all inbounds on the 3X-UI server,
// including clients created directly in 3X-UI before MBot was installed.
func (c *Client) ListAllClientsLive() ([]LiveClientRecord, error) {
	inbs, err := c.fetchRawInboundsJSON()
	if err != nil {
		return nil, err
	}
	type statInfo struct {
		up, down, total, exp int64
		en                   bool
	}
	statsMap := map[string]statInfo{}
	for _, inb := range inbs {
		if csArr, ok := inb["clientStats"].([]any); ok {
			for _, item := range csArr {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				em := strings.ToLower(strings.TrimSpace(jsonStr(m["email"])))
				if em == "" {
					continue
				}
				cur := statsMap[em]
				cur.up += jsonInt64(m["up"])
				cur.down += jsonInt64(m["down"])
				if t := jsonInt64(m["total"]); t > 0 {
					cur.total = t
				}
				if e := jsonInt64(m["expiryTime"]); e != 0 {
					cur.exp = e
				}
				cur.en = jsonBool(m["enable"], true)
				statsMap[em] = cur
			}
		}
	}

	byKey := map[string]*LiveClientRecord{}
	inbSeen := map[string]map[int]bool{}
	statApplied := map[string]map[string]bool{}
	var order []string

	for _, inb := range inbs {
		inbID := int(jsonInt64(inb["id"]))
		var settings map[string]any
		switch sv := inb["settings"].(type) {
		case string:
			_ = json.Unmarshal([]byte(sv), &settings)
		case map[string]any:
			settings = sv
		}
		if settings == nil {
			continue
		}
		clients, _ := settings["clients"].([]any)
		for _, rawC := range clients {
			cl, ok := rawC.(map[string]any)
			if !ok {
				continue
			}
			em := strings.TrimSpace(jsonStr(cl["email"]))
			uid := strings.TrimSpace(jsonStr(cl["id"]))
			if uid == "" {
				uid = strings.TrimSpace(jsonStr(cl["password"]))
			}
			sid := strings.TrimSpace(jsonStr(cl["subId"]))
			if em == "" && uid == "" {
				continue
			}
			key := strings.ToLower(sid)
			if key == "" {
				key = strings.ToLower(uid)
			}
			if key == "" {
				key = strings.ToLower(em)
			}
			rec, exists := byKey[key]
			if !exists {
				rec = &LiveClientRecord{
					Email:      em,
					UUID:       uid,
					SubID:      sid,
					Enable:     jsonBool(cl["enable"], true),
					Total:      jsonInt64(cl["totalGB"]),
					ExpiryTime: jsonInt64(cl["expiryTime"]),
					IPLimit:    int(jsonInt64(cl["limitIp"])),
					ResetDays:  int(jsonInt64(cl["reset"])),
					Comment:    jsonStr(cl["comment"]),
				}
				byKey[key] = rec
				inbSeen[key] = map[int]bool{}
				statApplied[key] = map[string]bool{}
				order = append(order, key)
			}
			if inbID > 0 && !inbSeen[key][inbID] {
				inbSeen[key][inbID] = true
				rec.InboundIDs = append(rec.InboundIDs, inbID)
			}
			emL := strings.ToLower(em)
			if emL != "" && !statApplied[key][emL] {
				statApplied[key][emL] = true
				if st, ok := statsMap[emL]; ok {
					rec.Up += st.up
					rec.Down += st.down
					if st.total > 0 && rec.Total == 0 {
						rec.Total = st.total
					}
					if st.exp != 0 && rec.ExpiryTime == 0 {
						rec.ExpiryTime = st.exp
					}
				}
			}
		}
	}

	out := make([]LiveClientRecord, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out, nil
}

// RotateClientCredentials replaces BOTH UUID and SubID for a client on 3X-UI while preserving traffic & expiry.
func (c *Client) RotateClientCredentials(inboundIDs []int, oldUUID, email string, totalBytes, expMs int64, ipLimit, resetDays int, enable bool, note string) (string, string, error) {
	if len(inboundIDs) == 0 && email == "" {
		return "", "", errors.New("missing inbound IDs or client email")
	}
	useBearer, err := c.ensureAuth()
	if err != nil {
		return "", "", err
	}
	newUUID := GenerateUUID()
	newSubID := GenerateSubID()

	if useBearer && email != "" {
		upd := map[string]any{
			"email":      email,
			"id":         newUUID,
			"password":   newUUID,
			"subId":      newSubID,
			"enable":     enable,
			"comment":    note,
		}
		if totalBytes >= 0 {
			upd["totalGB"] = totalBytes
		}
		if expMs >= 0 {
			upd["expiryTime"] = expMs
		}
		if ipLimit > 0 {
			upd["limitIp"] = ipLimit
		}
		if resetDays >= 0 {
			upd["reset"] = resetDays
		}
		payload, _ := json.Marshal(c.buildMirzaBearerUpdatePayload(email, upd))
		body, status, masterCL, masterOK, postErr := c.doBearerWriteAsync(
			"/panel/api/clients/update/"+url.PathEscape(email),
			payload,
			email,
			func(cl map[string]any, exists bool) bool {
				if !exists || cl == nil {
					return false
				}
				return jsonStr(cl["id"]) == newUUID || jsonStr(cl["subId"]) == newSubID
			},
		)
		if masterOK {
			u, s := newUUID, newSubID
			if v := jsonStr(masterCL["id"]); v != "" {
				u = v
			}
			if v := jsonStr(masterCL["subId"]); v != "" {
				s = v
			}
			return u, s, nil
		}
		if postErr != nil {
			return "", "", fmt.Errorf("Bearer rotate request failed (HTTP %d): %w", status, postErr)
		}
		var out struct {
			Success bool   `json:"success"`
			Msg     string `json:"msg"`
		}
		if status == 200 && json.Unmarshal(body, &out) == nil && out.Success {
			return newUUID, newSubID, nil
		}
		if c.AuthMode == "token" || (status != 404 && status != 405) {
			msg := out.Msg
			if msg == "" {
				msg = bodySnippet(body)
			}
			return "", "", fmt.Errorf("Bearer rotate rejected (HTTP %d): %s", status, msg)
		}
		if lerr := c.Login(false); lerr != nil {
			return "", "", fmt.Errorf("Bearer rotate returned HTTP %d and session login failed: %w", status, lerr)
		}
		useBearer = false
	}

	if oldUUID == "" {
		return "", "", errors.New("old client UUID is required to rotate credentials on standard 3X-UI")
	}
	// Snapshot existing client objects (preserving VLESS Reality flow & extra fields) BEFORE deleting,
	// so we can both preserve Reality flow AND roll back if addClient fails.
	savedObjs := map[int]map[string]any{}
	for idx, inbID := range inboundIDs {
		clEmail := email
		if idx > 0 && !strings.HasSuffix(email, fmt.Sprintf("_%d", inbID)) {
			clEmail = fmt.Sprintf("%s_%d", email, inbID)
		}
		if ex := c.fetchExistingClientObj(inbID, oldUUID, clEmail, useBearer); ex != nil {
			savedObjs[inbID] = ex
		}
	}
	// Hard-revoke: DELETE the old UUID/password across all inbounds first so Xray
	// immediately terminates every previously issued config/server, then ADD a fresh client
	// with newUUID + newSubID + newPassword.
	for idx, inbID := range inboundIDs {
		clEmail := email
		if idx > 0 && !strings.HasSuffix(email, fmt.Sprintf("_%d", inbID)) {
			clEmail = fmt.Sprintf("%s_%d", email, inbID)
		}
		delOK := false
		delURL := fmt.Sprintf("%s/panel/api/inbounds/%d/delClient/%s", c.BaseURL, inbID, url.PathEscape(oldUUID))
		if b, derr := c.doClassicPanelPost(delURL, nil, useBearer); derr == nil {
			var dout struct{ Success bool `json:"success"` }
			if json.Unmarshal(b, &dout) == nil && dout.Success {
				delOK = true
			}
		}
		if !delOK && clEmail != "" && clEmail != oldUUID {
			delURL2 := fmt.Sprintf("%s/panel/api/inbounds/%d/delClient/%s", c.BaseURL, inbID, url.PathEscape(clEmail))
			_, _ = c.doClassicPanelPost(delURL2, nil, useBearer)
		}
	}

	updated := 0
	var lastErr error
	for idx, inbID := range inboundIDs {
		clEmail := email
		if idx > 0 && !strings.HasSuffix(email, fmt.Sprintf("_%d", inbID)) {
			clEmail = fmt.Sprintf("%s_%d", email, inbID)
		}
		clientObj := map[string]any{
			"id":       newUUID,
			"password": newUUID,
			"email":    clEmail,
			"limitIp":  ipLimit,
			"enable":   enable,
			"tgId":     "",
			"subId":    newSubID,
			"comment":  note,
		}
		if ex := savedObjs[inbID]; ex != nil {
			if fl, ok := ex["flow"]; ok {
				clientObj["flow"] = fl
			}
		}
		if totalBytes >= 0 {
			clientObj["totalGB"] = totalBytes
		}
		if expMs >= 0 {
			clientObj["expiryTime"] = expMs
		}
		if resetDays >= 0 {
			clientObj["reset"] = resetDays
		}
		settingsBytes, _ := json.Marshal(map[string]any{"clients": []any{clientObj}})
		payload, _ := json.Marshal(map[string]any{"id": inbID, "settings": string(settingsBytes)})
		addURL := fmt.Sprintf("%s/panel/api/inbounds/addClient", c.BaseURL)
		body, err := c.doClassicPanelPost(addURL, payload, useBearer)
		if err != nil {
			lastErr = err
			continue
		}
		var out struct {
			Success bool   `json:"success"`
			Msg     string `json:"msg"`
		}
		if err := json.Unmarshal(body, &out); err != nil || !out.Success {
			lastErr = fmt.Errorf("inbound #%d rotate-add failed: %s", inbID, out.Msg)
			continue
		}
		updated++
	}
	if updated == 0 {
		// Best-effort rollback: restore original client objects so account is not permanently lost
		for inbID, oldObj := range savedObjs {
			sb, _ := json.Marshal(map[string]any{"clients": []any{oldObj}})
			pl, _ := json.Marshal(map[string]any{"id": inbID, "settings": string(sb)})
			_, _ = c.doClassicPanelPost(fmt.Sprintf("%s/panel/api/inbounds/addClient", c.BaseURL), pl, useBearer)
		}
		if lastErr == nil {
			lastErr = errors.New("credential rotation failed on 3x-ui")
		}
		return "", "", lastErr
	}
	return newUUID, newSubID, nil
}

// SetClientEnabled toggles enable=true/false for an existing 3X-UI client without changing UUID/SubID/volume/expiry.
func (c *Client) SetClientEnabled(inboundIDs []int, uuid, email, subID string, totalBytes, expMs int64, ipLimit, resetDays int, enable bool) error {
	useBearer, err := c.ensureAuth()
	if err != nil {
		return err
	}
	if useBearer && email != "" {
		upd := map[string]any{"email": email, "enable": enable}
		if totalBytes >= 0 {
			upd["totalGB"] = totalBytes
		}
		if expMs >= 0 {
			upd["expiryTime"] = expMs
		}
		if subID != "" {
			upd["subId"] = subID
		}
		payload, _ := json.Marshal(c.buildMirzaBearerUpdatePayload(email, upd))
		body, status, _, masterOK, postErr := c.doBearerWriteAsync(
			"/panel/api/clients/update/"+url.PathEscape(email),
			payload,
			email,
			func(cl map[string]any, exists bool) bool {
				return exists && cl != nil && jsonBool(cl["enable"], !enable) == enable
			},
		)
		if masterOK {
			return nil
		}
		if postErr != nil {
			return fmt.Errorf("Bearer toggle request failed (HTTP %d): %w", status, postErr)
		}
		var out struct {
			Success bool   `json:"success"`
			Msg     string `json:"msg"`
		}
		if status == 200 && json.Unmarshal(body, &out) == nil && out.Success {
			return nil
		}
		if c.AuthMode == "token" || (status != 404 && status != 405) {
			msg := out.Msg
			if msg == "" {
				msg = bodySnippet(body)
			}
			return fmt.Errorf("Bearer toggle rejected (HTTP %d): %s", status, msg)
		}
		if lerr := c.Login(false); lerr != nil {
			return fmt.Errorf("Bearer toggle returned HTTP %d and session login failed: %w", status, lerr)
		}
		useBearer = false
	}
	if len(inboundIDs) == 0 {
		return errors.New("no inbound IDs provided to toggle client on classic 3x-ui")
	}
	updated := 0
	var lastErr error
	for idx, inbID := range inboundIDs {
		clEmail := email
		if idx > 0 && !strings.HasSuffix(email, fmt.Sprintf("_%d", inbID)) {
			clEmail = fmt.Sprintf("%s_%d", email, inbID)
		}
		clientObj := map[string]any{
			"id":       uuid,
			"password": uuid,
			"email":    clEmail,
			"limitIp":  ipLimit,
			"enable":   enable,
			"tgId":     "",
			"subId":    subID,
		}
		if existing := c.fetchExistingClientObj(inbID, uuid, clEmail, useBearer); existing != nil {
			for k, v := range existing {
				clientObj[k] = v
			}
			clientObj["id"] = uuid
			clientObj["email"] = clEmail
			clientObj["enable"] = enable
			if subID != "" {
				clientObj["subId"] = subID
			}
		}
		if totalBytes >= 0 {
			clientObj["totalGB"] = totalBytes
		}
		if expMs >= 0 {
			clientObj["expiryTime"] = expMs
		}
		if resetDays >= 0 {
			clientObj["reset"] = resetDays
		}
		settingsBytes, _ := json.Marshal(map[string]any{"clients": []any{clientObj}})
		payload, _ := json.Marshal(map[string]any{"id": inbID, "settings": string(settingsBytes)})
		updURL := fmt.Sprintf("%s/panel/api/inbounds/updateClient/%s", c.BaseURL, url.PathEscape(uuid))
		body, err := c.doClassicPanelPost(updURL, payload, useBearer)
		if err != nil {
			lastErr = err
			continue
		}
		var out struct {
			Success bool   `json:"success"`
			Msg     string `json:"msg"`
		}
		if err := json.Unmarshal(body, &out); err != nil || !out.Success {
			lastErr = fmt.Errorf("inbound #%d toggle failed: %s", inbID, out.Msg)
			continue
		}
		updated++
	}
	if updated == 0 {
		if lastErr == nil {
			lastErr = errors.New("toggle client failed on 3x-ui")
		}
		return lastErr
	}
	return nil
}


type PanelNodeStatus struct {
	ID         int64
	Name       string
	Address    string
	Enabled    bool
	Online     bool
	StatusText string
	CPUPercent float64
	MemPercent float64
}

type PanelHealthReport struct {
	Online        bool
	LatencyMs     int64
	CPUPercent    float64
	MemPercent    float64
	XrayState     string
	InboundsCount int
	Nodes         []PanelNodeStatus
	Error         string
}

func jsonFloat64(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case string:
		s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(t), "%"))
		f, _ := strconv.ParseFloat(s, 64)
		return f
	default:
		return 0
	}
}

func parseNodeItems(arr []any) []PanelNodeStatus {
	var out []PanelNodeStatus
	for _, it := range arr {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		name := jsonStr(m["name"])
		if name == "" {
			name = jsonStr(m["remark"])
		}
		if name == "" {
			name = jsonStr(m["tag"])
		}
		if name == "" {
			name = jsonStr(m["address"])
		}
		if name == "" {
			continue
		}
		en := true
		if _, has := m["enabled"]; has {
			en = jsonBool(m["enabled"], true)
		} else if _, has := m["enable"]; has {
			en = jsonBool(m["enable"], true)
		}
		stStr := strings.ToLower(strings.TrimSpace(jsonStr(m["status"])))
		online := false
		if stStr != "" {
			online = stStr == "online" || stStr == "connected" || stStr == "up" || stStr == "active" || stStr == "running" || stStr == "ok" || stStr == "true"
		} else if _, has := m["online"]; has {
			online = jsonBool(m["online"], false)
		} else if _, has := m["isOnline"]; has {
			online = jsonBool(m["isOnline"], false)
		} else if _, has := m["connected"]; has {
			online = jsonBool(m["connected"], false)
		} else if _, has := m["isConnected"]; has {
			online = jsonBool(m["isConnected"], false)
		}
		cpu := jsonFloat64(m["cpu"])
		if cpu == 0 {
			cpu = jsonFloat64(m["cpuPercent"])
		}
		mem := jsonFloat64(m["memPercent"])
		if mem == 0 {
			if mm, ok := m["mem"].(map[string]any); ok {
				cur, tot := jsonFloat64(mm["current"]), jsonFloat64(mm["total"])
				if tot > 0 {
					mem = (cur / tot) * 100
				}
			} else {
				mem = jsonFloat64(m["memory"])
				if mem == 0 {
					mem = jsonFloat64(m["mem"])
				}
			}
		}
		out = append(out, PanelNodeStatus{
			ID:         jsonInt64(m["id"]),
			Name:       name,
			Address:    jsonStr(m["address"]),
			Enabled:    en,
			Online:     online,
			StatusText: stStr,
			CPUPercent: cpu,
			MemPercent: mem,
		})
	}
	return out
}

func extractNodesFromBody(body []byte) []PanelNodeStatus {
	body = bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf})
	var generic map[string]any
	if json.Unmarshal(body, &generic) == nil && generic != nil {
		if arr, ok := generic["obj"].([]any); ok {
			if nodes := parseNodeItems(arr); len(nodes) > 0 {
				return nodes
			}
		}
		if objMap, ok := generic["obj"].(map[string]any); ok {
			for _, k := range []string{"nodes", "list", "items", "servers"} {
				if arr, ok := objMap[k].([]any); ok {
					if nodes := parseNodeItems(arr); len(nodes) > 0 {
						return nodes
					}
				}
			}
		}
		for _, k := range []string{"nodes", "data", "list", "items"} {
			if arr, ok := generic[k].([]any); ok {
				if nodes := parseNodeItems(arr); len(nodes) > 0 {
					return nodes
				}
			}
		}
	}
	var rawArr []any
	if json.Unmarshal(body, &rawArr) == nil {
		if nodes := parseNodeItems(rawArr); len(nodes) > 0 {
			return nodes
		}
	}
	return nil
}

// FetchLivePanelHealth probes the 3X-UI master panel live (status + inbounds) and also queries
// multi-node 3X-UI node endpoints so "وضعیت سرورها" shows real online/offline status for every node.
func (c *Client) FetchLivePanelHealth() PanelHealthReport {
	var rep PanelHealthReport
	start := time.Now()
	useBearer, authErr := c.ensureAuth()
	if authErr != nil {
		rep.Error = authErr.Error()
		return rep
	}
	fastHC := netutil.MakeHTTPClient(7*time.Second, c.socksProxy, true)
	if !useBearer && c.HTTP != nil && c.HTTP.Jar != nil {
		fastHC.Jar = c.HTTP.Jar
	}

	doGet := func(apiPath string) ([]byte, int, error) {
		var lastB []byte
		var lastSt int
		var lastErr error
		for _, base := range c.candidateBases() {
			req, err := http.NewRequest("GET", base+apiPath, nil)
			if err != nil {
				lastErr = err
				continue
			}
			c.applyHeaders(req, useBearer)
			resp, err := fastHC.Do(req)
			if err != nil {
				lastErr = err
				continue
			}
			b, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			resp.Body.Close()
			lastB, lastSt, lastErr = b, resp.StatusCode, rerr
			if resp.StatusCode != 404 {
				return b, resp.StatusCode, rerr
			}
		}
		return lastB, lastSt, lastErr
	}

	// 1. Live master server status (/panel/api/server/status)
	if b, st, err := doGet("/panel/api/server/status"); err == nil && st == 200 {
		b = bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf})
		var out struct {
			Success bool           `json:"success"`
			Obj     map[string]any `json:"obj"`
		}
		if json.Unmarshal(b, &out) == nil && out.Success && out.Obj != nil {
			rep.Online = true
			rep.LatencyMs = time.Since(start).Milliseconds()
			rep.CPUPercent = jsonFloat64(out.Obj["cpu"])
			if mm, ok := out.Obj["mem"].(map[string]any); ok {
				cur, tot := jsonFloat64(mm["current"]), jsonFloat64(mm["total"])
				if tot > 0 {
					rep.MemPercent = (cur / tot) * 100
				}
			}
			if xr, ok := out.Obj["xray"].(map[string]any); ok {
				rep.XrayState = jsonStr(xr["state"])
			}
			if nodes := extractNodesFromBody(b); len(nodes) > 0 {
				rep.Nodes = nodes
			}
		}
	}

	// 2. Fallback / complement with /panel/api/inbounds/list
	if b, st, err := doGet("/panel/api/inbounds/list"); err == nil && st == 200 {
		b = bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf})
		var out struct {
			Success bool             `json:"success"`
			Obj     []map[string]any `json:"obj"`
		}
		if json.Unmarshal(b, &out) == nil && out.Success {
			if !rep.Online {
				rep.Online = true
				rep.LatencyMs = time.Since(start).Milliseconds()
			}
			rep.InboundsCount = len(out.Obj)
		}
	} else if !rep.Online {
		if err != nil {
			rep.Error = err.Error()
		} else {
			rep.Error = fmt.Sprintf("HTTP %d", st)
		}
		return rep
	}

	// 3. Probe multi-node 3X-UI node list endpoints if not already included in status
	if len(rep.Nodes) == 0 {
		for _, ep := range []string{
			"/panel/api/nodes/list",
			"/panel/api/nodes",
			"/panel/api/node/list",
			"/panel/api/server/nodes",
			"/panel/api/server/nodes/list",
		} {
			if b, st, err := doGet(ep); err == nil && st == 200 {
				if nodes := extractNodesFromBody(b); len(nodes) > 0 {
					rep.Nodes = nodes
					break
				}
			}
		}
	}
	return rep
}
