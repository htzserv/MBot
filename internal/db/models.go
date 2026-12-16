package db

type Server3XUI struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	PanelURL      string `json:"panel_url"`       // strictly NO trailing slash
	SubBaseURL    string `json:"sub_base_url"`    // extracted subscription base URL (no trailing slash)
	AuthMode      string `json:"auth_mode"` // "auto" | "token" (Mirza Bearer) | "password" (3x-ui session)
	Username      string `json:"username"`
	Password      string `json:"password,omitempty"`
	APIToken      string `json:"api_token,omitempty"`
	InboundsJSON  string `json:"inbounds_json"`   // JSON array of selected inbound objects [{id,tag,protocol,port}]
	ShowQR        bool   `json:"show_qr"`
	ShowDetails   bool   `json:"show_details"`
	ShowLink      bool   `json:"show_link"`
	ShowFlags     bool   `json:"show_flags"`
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

type Product struct {
	ID           int64  `json:"id"`
	CategoryID   int64  `json:"category_id"`
	CategoryName string `json:"category_name,omitempty"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Kind         string `json:"kind"` // vpn_3xui | digital_stock | manual_service
	ServerID     int64  `json:"server_id"`
	ServerName   string `json:"server_name,omitempty"`
	InboundIDs   string `json:"inbound_ids"`
	TrafficGB    int    `json:"traffic_gb"`
	DurationDays int    `json:"duration_days"`
	IPLimit      int    `json:"ip_limit"`
	PriceIRR     int64  `json:"price_irr"`
	PriceUSD     string `json:"price_usd"`
	StockAvail   int    `json:"stock_avail,omitempty"`
	Enabled      bool   `json:"enabled"`
	SortOrder    int    `json:"sort_order"`
	CreatedAt    int64  `json:"created_at"`
}

type StockItem struct {
	ID         int64  `json:"id"`
	ProductID  int64  `json:"product_id"`
	Payload    string `json:"payload"`
	Note       string `json:"note"`
	Sold       bool   `json:"sold"`
	OrderID    int64  `json:"order_id"`
	SoldToUser int64  `json:"sold_to_user"`
	CreatedAt  int64  `json:"created_at"`
	SoldAt     int64  `json:"sold_at"`
}

type User struct {
	ID                  int64  `json:"id"` // Telegram User ID
	Username            string `json:"username"`
	FullName            string `json:"full_name"`
	BalanceIRR          int64  `json:"balance_irr"`
	Blocked             bool   `json:"blocked"`
	Lang                string `json:"lang"`
	RulesAccepted       bool   `json:"rules_accepted"`
	TrialUsed           int    `json:"trial_used"`
	ReferredBy          int64  `json:"referred_by"`
	ReferralCount       int    `json:"referral_count,omitempty"`
	ReferralEarningsIRR int64  `json:"referral_earnings_irr"`
	OrderCount          int    `json:"order_count,omitempty"`
	CreatedAt           int64  `json:"created_at"`
	LastSeenAt          int64  `json:"last_seen_at"`
}

type Order struct {
	ID             int64  `json:"id"`
	OrderCode      string `json:"order_code"`
	UserID         int64  `json:"user_id"`
	Username       string `json:"username,omitempty"`
	ProductID      int64  `json:"product_id"`
	ProductName    string `json:"product_name"`
	ProductKind    string `json:"product_kind"`
	ServerID       int64  `json:"server_id"`
	AmountIRR      int64  `json:"amount_irr"`
	AmountUSD      string `json:"amount_usd"`
	Status         string `json:"status"` // pending | active | delivered | failed | cancelled
	ClientEmail    string `json:"client_email"`
	ClientUUID     string `json:"client_uuid"`
	SubID          string `json:"sub_id"`
	SubURL         string `json:"sub_url"`
	DeliveredData  string `json:"delivered_data"`
	ExpiresAt      int64  `json:"expires_at"`
	ExpiryNotified bool   `json:"expiry_notified"`
	CreatedAt      int64  `json:"created_at"`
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

type Coupon struct {
	ID         int64  `json:"id"`
	Code       string `json:"code"`
	Kind       string `json:"kind"` // percent | fixed
	Value      int64  `json:"value"`
	MaxUses    int    `json:"max_uses"` // 0 = unlimited
	UsedCount  int    `json:"used_count"`
	ExpiresAt  int64  `json:"expires_at"` // 0 = never
	Enabled    bool   `json:"enabled"`
	CreatedAt  int64  `json:"created_at"`
}

type Ticket struct {
	ID         int64  `json:"id"`
	UserID     int64  `json:"user_id"`
	Username   string `json:"username,omitempty"`
	FullName   string `json:"full_name,omitempty"`
	Subject    string `json:"subject"`
	Message    string `json:"message"`
	AdminReply string `json:"admin_reply"`
	Status     string `json:"status"` // open | answered | closed
	CreatedAt  int64  `json:"created_at"`
	UpdatedAt  int64  `json:"updated_at"`
}

type Settings struct {
	BrandName string `json:"brand_name"`
	Language  string `json:"language"` // fa | en

	// Telegram Bot Core
	BotEnabled  bool   `json:"bot_enabled"`
	BotToken    string `json:"bot_token"`
	AdminIDs    string `json:"admin_ids"`
	SupportUser string `json:"support_user"`

	// Bot Appearance, Texts & Menu Customization (Bot Studio Pro)
	MenuMode            string `json:"menu_mode"`             // "inline" | "reply" (persistent grid) | "hybrid"
	MenuLayout          string `json:"menu_layout"`           // "grid2" | "grid3" | "hero2" | "hero3"
	InputPlaceholder    string `json:"input_placeholder"`     // Reply keyboard input bar placeholder
	ColoredButtons      *bool  `json:"colored_buttons"`       // Telegram Bot API button style (primary/success/danger)
	WelcomePhotoEnabled bool   `json:"welcome_photo_enabled"` // send uploaded welcome banner photo on /start
	FirstWelcomeText    string `json:"first_welcome_text"`    // optional extra greeting for brand-new users
	WelcomeText         string `json:"welcome_text"`          // supports {brand}, {name}, {username}, {balance}, {id}, {orders}
	MessageFooter       string `json:"message_footer"`        // optional signature appended to welcome/info messages
	BotDescription      string `json:"bot_description"`       // pre-start Telegram description (setMyDescription)
	BotShortAbout       string `json:"bot_short_about"`       // Telegram About / Bio (setMyShortDescription)
	HelpText            string `json:"help_text"`             // tutorial / connection guide text
	RulesEnabled        bool   `json:"rules_enabled"`         // require user to accept rules once
	RulesText           string `json:"rules_text"`            // terms of service text
	MaintenanceMode     bool   `json:"maintenance_mode"`      // pause non-admin access cleanly
	MaintenanceText     string `json:"maintenance_text"`

	// Custom Menu Button Labels, Colors ("", "primary", "success", "danger") & Visibility
	BtnShop          string         `json:"btn_shop"`
	BtnOrders        string         `json:"btn_orders"`
	BtnWallet        string         `json:"btn_wallet"`
	BtnTrial         string         `json:"btn_trial"`
	BtnReferral      string         `json:"btn_referral"`
	BtnSupport       string         `json:"btn_support"`
	BtnHelp          string         `json:"btn_help"`
	BtnShopStyle     string         `json:"btn_shop_style"`
	BtnOrdersStyle   string         `json:"btn_orders_style"`
	BtnWalletStyle   string         `json:"btn_wallet_style"`
	BtnTrialStyle    string         `json:"btn_trial_style"`
	BtnReferralStyle string         `json:"btn_referral_style"`
	BtnSupportStyle  string         `json:"btn_support_style"`
	BtnHelpStyle     string         `json:"btn_help_style"`
	BtnAdminStyle    string         `json:"btn_admin_style"`
	ShowShop         *bool          `json:"show_shop"`
	ShowOrders       *bool          `json:"show_orders"`
	ShowWallet       *bool          `json:"show_wallet"`
	ShowSupport      *bool          `json:"show_support"`
	ShowHelp         *bool          `json:"show_help"`
	ShowCoupons      *bool          `json:"show_coupons"`
	CustomButtons    []CustomButton `json:"custom_buttons"`

	// Force-Join Channel
	ForceJoinEnabled bool   `json:"force_join_enabled"`
	ForceJoinChannel string `json:"force_join_channel"` // @channel or -100...
	ForceJoinURL     string `json:"force_join_url"`     // https://t.me/...

	// Free Trial 3X-UI Account
	TrialEnabled   bool  `json:"trial_enabled"`
	TrialServerID  int64 `json:"trial_server_id"`
	TrialTrafficMB int   `json:"trial_traffic_mb"`
	TrialHours     int   `json:"trial_hours"`
	TrialMaxPerUsr int   `json:"trial_max_per_user"`

	// Referral / Affiliate Growth Engine
	ReferralEnabled    bool  `json:"referral_enabled"`
	ReferralPercent    int   `json:"referral_percent"`    // commission % on referred user's purchases
	ReferralBonusIRR   int64 `json:"referral_bonus_irr"`  // optional fixed signup bonus

	// Background Automation & Telegram Auto-Backup
	AutoBackupHours   int   `json:"auto_backup_hours"` // 0=off, 6, 12, 24, 48
	BackupChatID      int64 `json:"backup_chat_id"`    // 0 = send to superadmins
	AlertServerHealth bool  `json:"alert_server_health"`
	AlertExpiry24h    bool  `json:"alert_expiry_24h"`

	// Card-to-Card + Optional SMS Auto-Verify
	CardEnabled    bool   `json:"card_enabled"`
	CardNumber     string `json:"card_number"`
	CardHolder     string `json:"card_holder"`
	CardBank       string `json:"card_bank"`
	SMSWebhookKey  string `json:"sms_webhook_key"`
	SMSAutoApprove bool   `json:"sms_auto_approve"`

	// Crypto Gateway (NOWPayments + Optional Manual USDT)
	CryptoEnabled        bool   `json:"crypto_enabled"`
	NOWPaymentsAPIKey    string `json:"nowpayments_api_key"`
	NOWPaymentsIPNSecret string `json:"nowpayments_ipn_secret"`
	CryptoPayCurrency    string `json:"crypto_pay_currency"`
	ManualCryptoEnabled  bool   `json:"manual_crypto_enabled"`
	ManualCryptoWallet   string `json:"manual_crypto_wallet"`
	ManualCryptoNetwork  string `json:"manual_crypto_network"`
	USDToIRRRate         int64  `json:"usd_to_irr_rate"`

	// MControl Ecosystem & Outbound Proxy
	SocksProxy       string `json:"socks_proxy"`
	UseProxyTelegram bool   `json:"use_proxy_telegram"`
	UseProxyGitHub   bool   `json:"use_proxy_github"`
	MControlURL      string `json:"mcontrol_url"`
	MControlToken    string `json:"mcontrol_token"`

	// GitHub Updater
	UpdaterRepo  string `json:"updater_repo"`
	UpdaterToken string `json:"updater_token"`
	PublicURL    string `json:"public_url"`
}

func BoolVal(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

func BoolPtr(v bool) *bool { return &v }

type CustomButton struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Kind  string `json:"kind"`  // "text" | "url"
	Value string `json:"value"` // HTML reply text or https:// URL
	Style string `json:"style"` // "" | "primary" | "success" | "danger"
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
