


type AuditLog struct {
	ID        int64  `json:"id"`
	BotID     int64  `json:"bot_id"`
	Actor     string `json:"actor"`
	Action    string `json:"action"`
	Detail    string `json:"detail"`
	IP        string `json:"ip"`
	CreatedAt int64  `json:"created_at"`
}

type GiftCard struct {
	ID        int64  `json:"id"`
	BotID     int64  `json:"bot_id"`
	Code      string `json:"code"`
	AmountIRR int64  `json:"amount_irr"`
	Note      string `json:"note"`
	Used      bool   `json:"used"`
	UsedBy    int64  `json:"used_by"`
	UsedAt    int64  `json:"used_at"`
	CreatedAt int64  `json:"created_at"`
}

type DailyStat struct {
	Day        string `json:"day"`
	RevenueIRR int64  `json:"revenue_irr"`
	Orders     int    `json:"orders"`
	NewUsers   int    `json:"new_users"`
}

type AnalyticsSummary struct {
	Days           []DailyStat      `json:"days"`
	TotalRev7d     int64            `json:"total_rev_7d"`
	TotalOrders7d  int              `json:"total_orders_7d"`
	NewUsers7d     int              `json:"new_users_7d"`
	MethodTotals   map[string]int64 `json:"method_totals"`
	TopProducts    []map[string]any `json:"top_products"`
}
