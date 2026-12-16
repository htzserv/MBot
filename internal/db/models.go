package db

type Server3XUI struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	PanelURL      string `json:"panel_url"`       // strictly NO trailing slash
	SubBaseURL    string `json:"sub_base_url"`    // extracted subscription base URL (no trailing slash)
	Username      string `json:"username"`
	Password      string `json:"password,omitempty"`
	APIToken      string `json:"api_token,omitempty"`
	InboundsJSON  string `json:"inbounds_json"`   // JSON array of selected inbound objects [{id,tag,protocol,port}]
	Enabled       bool   `json:"enabled"`
	Status        string `json:"status"`          // online | offline | unknown
	LastError     string `json:"last_error"`
	LastCheckedAt int64  `json:"last_checked_at"`
	CreatedAt     int64  `json:"created_at"`
}

type Category struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	SortOrder   int    `json:"sort_order"`
	Enabled     bool   `json:"enabled"`
	CreatedAt   int64  `json:"created_at"`
}

// Product supports multiple delivery types:
// - "vpn_3xui": auto-creates a client on a linked 3X-UI server
// - "digital_stock": auto-delivers 1 item from stock_items (datacenter accounts, licenses, ready servers)
// - "manual_service": custom VPS / MControl tunnel order fulfilled by admin
type Product struct {
	ID           int64  `json:"id"`
	CategoryID   int64  `json:"category_id"`
	CategoryName string `json:"category_name,omitempty"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Kind         string `json:"kind"` // vpn_3xui | digital_stock | manual_service
	ServerID     int64  `json:"server_id"`
	ServerName   string `json:"server_name,omitempty"`
	InboundIDs   string `json:"inbound_ids"`  // optional override CSV of 3x-ui inbound IDs
	TrafficGB    int    `json:"traffic_gb"`   // 0 = unlimited (for vpn_3xui)
	DurationDays int    `json:"duration_days"`// 0 = unlimited (for vpn_3xui)
	IPLimit      int    `json:"ip_limit"`
	PriceIRR     int64  `json:"price_irr"`    // Toman
	PriceUSD     string `json:"price_usd"`    // Decimal string e.g. "2.50"
	StockAvail   int    `json:"stock_avail,omitempty"`
	Enabled      bool   `json:"enabled"`
	SortOrder    int    `json:"sort_order"`
	CreatedAt    int64  `json:"created_at"`
}

type StockItem struct {
	ID         int64  `json:"id"`
	ProductID  int64  `json:"product_id"`
	Payload    string `json:"payload"`     // Account credentials / license / server login
	Note       string `json:"note"`
	Sold       bool   `json:"sold"`
	OrderID    int64  `json:"order_id"`
	SoldToUser int64  `json:"sold_to_user"`
	CreatedAt  int64  `json:"created_at"`
	SoldAt     int64  `json:"sold_at"`
}

type User struct {
	ID          int64  `json:"id"` // Telegram User ID
	Username    string `json:"username"`
	FullName    string `json:"full_name"`
	BalanceIRR  int64  `json:"balance_irr"` // Wallet balance in Toman
	Blocked     bool   `json:"blocked"`
	Lang        string `json:"lang"` // fa | en
	OrderCount  int    `json:"order_count,omitempty"`
	CreatedAt   int64  `json:"created_at"`
	LastSeenAt  int64  `json:"last_seen_at"`
}

type Order struct {
	ID              int64  `json:"id"`
	OrderCode       string `json:"order_code"`
	UserID          int64  `json:"user_id"`
	Username        string `json:"username,omitempty"`
	ProductID       int64  `json:"product_id"`
	ProductName     string `json:"product_name"`
	ProductKind     string `json:"product_kind"`
	ServerID        int64  `json:"server_id"`
	AmountIRR       int64  `json:"amount_irr"`
	AmountUSD       string `json:"amount_usd"`
	Status          string `json:"status"` // pending | active | delivered | failed | cancelled
	ClientEmail     string `json:"client_email"`
	ClientUUID      string `json:"client_uuid"`
	SubID           string `json:"sub_id"`
	SubURL          string `json:"sub_url"`
	DeliveredData   string `json:"delivered_data"`
	ExpiresAt       int64  `json:"expires_at"`
	CreatedAt       int64  `json:"created_at"`
}

type Payment struct {
	ID          int64  `json:"id"`
	RefCode     string `json:"ref_code"`
	UserID      int64  `json:"user_id"`
	Username    string `json:"username,omitempty"`
	OrderID     int64  `json:"order_id"` // 0 = wallet top-up
	Method      string `json:"method"`   // card_to_card | nowpayments | manual_crypto | wallet
	AmountIRR   int64  `json:"amount_irr"`
	AmountUSD   string `json:"amount_usd"`
	Status      string `json:"status"` // pending | waiting | paid | rejected | expired
	ExternalID  string `json:"external_id"`
	PayURL      string `json:"pay_url"`
	ReceiptNote string `json:"receipt_note"`
	AdminNote   string `json:"admin_note"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
}

type Settings struct {
	BrandName string `json:"brand_name"`
	Language  string `json:"language"` // fa | en

	// Telegram Bot
	BotEnabled  bool   `json:"bot_enabled"`
	BotToken    string `json:"bot_token"`
	AdminIDs    string `json:"admin_ids"` // comma-separated Telegram admin IDs
	SupportUser string `json:"support_user"`

	// Card-to-Card + Optional SMS Auto-Verify
	CardEnabled    bool   `json:"card_enabled"`
	CardNumber     string `json:"card_number"`
	CardHolder     string `json:"card_holder"`
	CardBank       string `json:"card_bank"`
	SMSWebhookKey  string `json:"sms_webhook_key"`
	SMSAutoApprove bool   `json:"sms_auto_approve"`

	// Crypto Gateway (NOWPayments + Optional Manual USDT)
	CryptoEnabled       bool   `json:"crypto_enabled"`
	NOWPaymentsAPIKey   string `json:"nowpayments_api_key"`
	NOWPaymentsIPNSecret string `json:"nowpayments_ipn_secret"`
	CryptoPayCurrency   string `json:"crypto_pay_currency"` // e.g. usdttrc20
	ManualCryptoEnabled bool   `json:"manual_crypto_enabled"`
	ManualCryptoWallet  string `json:"manual_crypto_wallet"`
	ManualCryptoNetwork string `json:"manual_crypto_network"`
	USDToIRRRate        int64  `json:"usd_to_irr_rate"` // e.g. 70000 Toman per USD

	// MControl Ecosystem & Outbound Proxy
	SocksProxy       string `json:"socks_proxy"`        // e.g. 127.0.0.1:10808 (MControl Xray Outbound)
	UseProxyTelegram bool   `json:"use_proxy_telegram"`
	UseProxyGitHub   bool   `json:"use_proxy_github"`
	MControlURL      string `json:"mcontrol_url"`
	MControlToken    string `json:"mcontrol_token"`

	// GitHub Updater
	UpdaterRepo  string `json:"updater_repo"` // e.g. htzserv/MBot
	UpdaterToken string `json:"updater_token"`
	PublicURL    string `json:"public_url"` // e.g. https://shop.domain.com (for NOWPayments IPN callback)
}

type WebAdmin struct {
	ID        int64  `json:"id"`
	Username  string `json:"username"`
	Role      string `json:"role"` // superadmin | operator | support
	CreatedAt int64  `json:"created_at"`
}

type TGAdmin struct {
	TelegramID   int64  `json:"telegram_id"`
	Name         string `json:"name"`
	SuperAdmin   bool   `json:"super_admin"`
	CanPayments  bool   `json:"can_payments"`
	CanOrders    bool   `json:"can_orders"`
	CanUsers     bool   `json:"can_users"`
	CanBroadcast bool   `json:"can_broadcast"`
	Enabled      bool   `json:"enabled"`
	CreatedAt    int64  `json:"created_at"`
}
