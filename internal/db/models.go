package db

type BotInstance struct {
	ID            int64    `json:"id"`
	Name          string   `json:"name"`
	IsMaster      bool     `json:"is_master"`
	OwnerAdminID  int64    `json:"owner_admin_id"`
	OwnerUser     string   `json:"owner_username,omitempty"`
	WebAdminIDs   []int64  `json:"web_admin_ids,omitempty"`
	WebAdminNames []string `json:"web_admin_names,omitempty"`
	AdminTGIDs    string   `json:"admin_tg_ids,omitempty"`
	BotToken      string   `json:"bot_token,omitempty"`
	HasToken      bool     `json:"has_token"`
	BotUsername   string   `json:"bot_username"`
	Enabled       bool     `json:"enabled"`
	BrandName     string   `json:"brand_name"`
	LiteMode      bool     `json:"lite_mode"`
	LiteFeatures  []string `json:"lite_features,omitempty"`
	ServersCount  int      `json:"servers_count,omitempty"`
	UsersCount    int      `json:"users_count,omitempty"`
	CreatedAt     int64    `json:"created_at"`
}

type Server3XUI struct {
	ID            int64  `json:"id"`
	BotID         int64  `json:"bot_id"`
	Name          string `json:"name"`
	PanelURL      string `json:"panel_url"`
	SubBaseURL    string `json:"sub_base_url"`
	AuthMode      string `json:"auth_mode"` // "auto" | "token" | "password"
	Username      string `json:"username"`
	Password      string `json:"password,omitempty"`
	APIToken      string `json:"api_token,omitempty"`
	InboundsJSON  string `json:"inbounds_json"`
	ShowQR        bool   `json:"show_qr"`
	ShowDetails   bool   `json:"show_details"`
	ShowLink      bool   `json:"show_link"`
	ShowFlags     bool   `json:"show_flags"`
	Enabled       bool   `json:"enabled"`
	Status        string `json:"status"`
	LastError     string `json:"last_error"`
	LastCheckedAt int64  `json:"last_checked_at"`
	CreatedAt     int64  `json:"created_at"`
}

type Category struct {
	ID            int64  `json:"id"`
	BotID         int64  `json:"bot_id"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	CustomEmojiID string `json:"custom_emoji_id"`
	SortOrder     int    `json:"sort_order"`
	Enabled       bool   `json:"enabled"`
	CreatedAt     int64  `json:"created_at"`
}

type Product struct {
	ID           int64  `json:"id"`
	BotID        int64  `json:"bot_id"`
	CategoryID   int64  `json:"category_id"`
	CategoryName string `json:"category_name,omitempty"`
	GroupID      int64  `json:"group_id"` // 0 = all users, >0 = restricted to user_group
	GroupName    string `json:"group_name,omitempty"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	CustomEmojiID string `json:"custom_emoji_id"`
	Kind          string `json:"kind"` // vpn_3xui | digital_stock | manual_service | mlicense
	ServerID      int64  `json:"server_id"`
	ServerName    string `json:"server_name,omitempty"`
	InboundIDs    string `json:"inbound_ids"`
	TrafficGB     int    `json:"traffic_gb"`
	DurationDays  int    `json:"duration_days"`
	IPLimit       int    `json:"ip_limit"`
	PriceIRR      int64  `json:"price_irr"`
	PriceUSD      string `json:"price_usd"`
	MLicensePlanJSON string `json:"mlicense_plan_json,omitempty"`
	StockAvail    int    `json:"stock_avail,omitempty"`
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

type UserGroup struct {
	ID              int64  `json:"id"`
	BotID           int64  `json:"bot_id"`
	Name            string `json:"name"`
	Color           string `json:"color"` // sky | emerald | amber | rose | indigo
	DiscountPercent int    `json:"discount_percent"`
	DefaultPresetID int64  `json:"default_preset_id"`
	Description     string `json:"description"`
	UserCount       int    `json:"user_count,omitempty"`
	CreatedAt       int64  `json:"created_at"`
}

type Preset struct {
	ID                   int64  `json:"id"`
	BotID                int64  `json:"bot_id"`
	Name                 string `json:"name"`
	Description          string `json:"description"`
	ServerID             int64  `json:"server_id"`
	UsernamePattern      string `json:"username_pattern"` // prefix_uid_rand | prefix_seq | tg_user_seq | custom_user | custom_user_rand
	UsernamePrefix       string `json:"username_prefix"`
	AllowCustomVolume    bool   `json:"allow_custom_volume"`
	AllowCustomDuration  bool   `json:"allow_custom_duration"`
	PricePerGBIRR        int64  `json:"price_per_gb_irr"`
	PricePerDayIRR       int64  `json:"price_per_day_irr"`
	TrafficResetPolicy   string `json:"traffic_reset_policy"` // never | daily | weekly | monthly
	ConfigDeliveryMode   string `json:"config_delivery_mode"` // sub_only | configs_only | both
	IPLimit              int    `json:"ip_limit"`
	ClientCanRenew       bool   `json:"client_can_renew"`
	ClientCanAddVolume   bool   `json:"client_can_add_volume"`
	ClientCanAddTime     bool   `json:"client_can_add_time"`
	ClientCanRevokeSub   bool   `json:"client_can_revoke_sub"`
	ClientCanResetTraffic bool  `json:"client_can_reset_traffic"`
	ClientCanViewConfigs bool   `json:"client_can_view_configs"`
	CreatedAt            int64  `json:"created_at"`
}

type User struct {
	ID                  int64  `json:"id"` // Telegram User ID
	BotID               int64  `json:"bot_id"`
	Username            string `json:"username"`
	FullName            string `json:"full_name"`
	BalanceIRR          int64  `json:"balance_irr"`
	Blocked             bool   `json:"blocked"`
	LiteMode            bool   `json:"lite_mode"`
	Lang                string `json:"lang"`
	LangChosen          bool   `json:"lang_chosen"`
	GroupID             int64  `json:"group_id"`
	GroupName           string `json:"group_name,omitempty"`
	UserCategory        string `json:"user_category"` // "" (auto) | "normal" | "admin" | "seller"
	RulesAccepted       bool   `json:"rules_accepted"`
	TrialUsed           int    `json:"trial_used"`
	ReferredBy          int64  `json:"referred_by"`
	ReferralCount       int    `json:"referral_count,omitempty"`
	ReferralEarningsIRR int64  `json:"referral_earnings_irr"`
	LastWheelAt         int64  `json:"last_wheel_at,omitempty"`
	WheelSpinsUsed      int    `json:"wheel_spins_used,omitempty"`
	OrderCount          int    `json:"order_count,omitempty"`
	CreatedAt           int64  `json:"created_at"`
	LastSeenAt          int64  `json:"last_seen_at"`
}

type Order struct {
	ID             int64  `json:"id"`
	BotID          int64  `json:"bot_id"`
	OrderCode      string `json:"order_code"`
	UserID         int64  `json:"user_id"`
	Username       string `json:"username,omitempty"`
	ProductID      int64  `json:"product_id"`
	ProductName    string `json:"product_name"`
	ProductKind    string `json:"product_kind"`
	ServerID       int64  `json:"server_id"`
	AmountIRR      int64  `json:"amount_irr"`
	AmountUSD      string `json:"amount_usd"`
	Status         string `json:"status"`
	ClientEmail    string `json:"client_email"`
	ClientUUID     string `json:"client_uuid"`
	SubID          string `json:"sub_id"`
	SubURL         string `json:"sub_url"`
	DeliveredData  string `json:"delivered_data"`
	ExpiresAt         int64  `json:"expires_at"`
	ExpiryNotified    bool   `json:"expiry_notified"`
	ExpiryNotifiedDay int    `json:"expiry_notified_day,omitempty"`
	TrafficNotified   int    `json:"traffic_notified,omitempty"`
	CreatedByAdminID  int64  `json:"created_by_admin_id"`
	CreatedAt        int64  `json:"created_at"`
}

type Payment struct {
	ID          int64  `json:"id"`
	BotID       int64  `json:"bot_id"`
	RefCode     string `json:"ref_code"`
	UserID      int64  `json:"user_id"`
	Username    string `json:"username,omitempty"`
	OrderID     int64  `json:"order_id"`
	Method      string `json:"method"`
	AmountIRR   int64  `json:"amount_irr"`
	AmountUSD   string `json:"amount_usd"`
	Status      string `json:"status"`
	ExternalID  string `json:"external_id"`
	PayURL      string `json:"pay_url"`
	ReceiptNote   string `json:"receipt_note"`
	ReceiptFileID string `json:"receipt_file_id,omitempty"`
	ReceiptType   string `json:"receipt_type,omitempty"` // "" | "text" | "photo" | "document"
	AdminMsgRefs  string `json:"admin_msg_refs,omitempty"`
	AdminNote     string `json:"admin_note"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
}

type Coupon struct {
	ID        int64  `json:"id"`
	BotID     int64  `json:"bot_id"`
	Code      string `json:"code"`
	Kind      string `json:"kind"` // percent | fixed
	Value     int64  `json:"value"`
	MaxUses   int    `json:"max_uses"`
	UsedCount int    `json:"used_count"`
	ExpiresAt int64  `json:"expires_at"`
	Enabled   bool   `json:"enabled"`
	CreatedAt int64  `json:"created_at"`
}

type CouponUse struct {
	ID        int64 `json:"id"`
	CouponID  int64 `json:"coupon_id"`
	UserID    int64 `json:"user_id"`
	OrderID   int64 `json:"order_id"`
	CreatedAt int64 `json:"created_at"`
}

type SMSWebhookDedup struct {
	DedupKey  string `json:"dedup_key"`
	BotID     int64  `json:"bot_id"`
	PaymentID int64  `json:"payment_id"`
	CreatedAt int64  `json:"created_at"`
}

type Ticket struct {
	ID         int64  `json:"id"`
	BotID      int64  `json:"bot_id"`
	UserID     int64  `json:"user_id"`
	Username   string `json:"username,omitempty"`
	FullName   string `json:"full_name,omitempty"`
	Subject    string `json:"subject"`
	Message    string `json:"message"`
	AdminReply  string `json:"admin_reply"`
	Status      string `json:"status"`
	GroupChatID int64  `json:"group_chat_id,omitempty"`
	GroupMsgID  int64  `json:"group_msg_id,omitempty"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
}

type Tutorial struct {
	ID          int64  `json:"id"`
	BotID       int64  `json:"bot_id"`
	Title       string `json:"title"`
	Category    string `json:"category"` // general | android | ios | windows | mac | linux
	Body        string `json:"body"`
	MediaType   string `json:"media_type"` // "" | photo | video | document
	MediaFileID string `json:"media_file_id,omitempty"`
	VideoURL      string `json:"video_url,omitempty"`
	ButtonLabel   string `json:"button_label,omitempty"`
	CustomEmojiID string `json:"custom_emoji_id,omitempty"`
	SortOrder     int    `json:"sort_order"`
	Enabled     bool   `json:"enabled"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
}

type Settings struct {
	BrandName string `json:"brand_name"`
	Language  string `json:"language"`

	// Telegram Bot Core
	BotEnabled   bool     `json:"bot_enabled"`
	LiteMode     bool     `json:"lite_mode"`
	LiteFeatures []string `json:"lite_features,omitempty"`
	BotToken    string `json:"bot_token"`
	AdminIDs    string `json:"admin_ids"`
	SupportUser string `json:"support_user"`

	// Dedicated Admin Bot Mode (v0.5.0) & Independent Admin User Creation (v0.7.2)
	AdminBotEnabled       *bool        `json:"admin_bot_enabled"`
	AdminBotAutoOpen      *bool        `json:"admin_bot_auto_open"`
	AdminBotWelcome       string       `json:"admin_bot_welcome"`
	AdminBotButtons       []MenuButton `json:"admin_bot_buttons"`
	MiniAppURL            string       `json:"miniapp_url"`
	AdminCreateMode       string       `json:"admin_create_mode"`        // ask_or_auto | auto | ask
	AdminUsernamePattern  string       `json:"admin_username_pattern"`   // prefix_rand | prefix_seq | admin_seq | admin_rand | prefix_uid_rand | custom_tpl
	AdminUsernamePrefix   string       `json:"admin_username_prefix"`
	AdminUsernameSuffix   string       `json:"admin_username_suffix"`
	AdminUsernameSep      string       `json:"admin_username_sep"`       // _ | - | ""
	AdminUsernameRandLen  int          `json:"admin_username_rand_len"`  // 3..12
	AdminUsernameRandType string       `json:"admin_username_rand_type"` // hex | digits | letters | alnum
	AdminUsernameTemplate string       `json:"admin_username_template"`  // e.g. "{prefix}_{admin}_{rand}"

	// Bot Appearance, Texts & Menu Customization (Bot Studio Pro)
	MenuMode            string `json:"menu_mode"`
	MenuLayout          string `json:"menu_layout"`
	InputPlaceholder    string `json:"input_placeholder"`
	ColoredButtons      *bool  `json:"colored_buttons"`
	WelcomePhotoEnabled bool   `json:"welcome_photo_enabled"`
	FirstWelcomeText    string `json:"first_welcome_text"`
	WelcomeText         string `json:"welcome_text"`
	ProfileText         string `json:"profile_text"`
	MessageFooter       string `json:"message_footer"`
	MsgFrameStyle          string            `json:"msg_frame_style"`            // minimal | double | boxed | blockquote | expandable | dotted
	MsgBullet              string            `json:"msg_bullet"`                 // ▪ | ◈ | ✦ | ▸ | • | 🔹 | ⚡️
	MsgBulletCustomEmojiID string            `json:"msg_bullet_custom_emoji_id,omitempty"`
	MsgHeaderIcon          string            `json:"msg_header_icon"`            // ◆ | 🚀 | 💎 | ✨ | 🛡️
	MsgHeaderCustomEmojiID string            `json:"msg_header_custom_emoji_id,omitempty"`
	ButtonEmojis           map[string]string `json:"button_emojis,omitempty"`    // key -> Telegram custom_emoji_id for service/shop/nav/tutorial buttons
	ButtonStyles           map[string]string `json:"button_styles,omitempty"`    // key -> Telegram native style ("default" | "primary" | "success" | "danger")
	ButtonLabels           map[string]string `json:"button_labels,omitempty"`    // key -> custom button label override
	ButtonFullWidth        map[string]bool   `json:"button_full_width,omitempty"` // key -> force full-width row on service card
	ServiceCardLayout      string            `json:"service_card_layout,omitempty"` // ""|"classic"|"grid1"|"grid2"|"grid3"|"hero2"|"hero3"
	ServiceCardOrder       []string          `json:"service_card_order,omitempty"`  // custom button order for service card
	MsgEffectWelcome    string `json:"msg_effect_welcome"` // Telegram message_effect_id (fire/party/heart/thumbs/star)
	MsgEffectOrder      string `json:"msg_effect_order"`
	MsgEffectWheel      string `json:"msg_effect_wheel"`
	TypingAnim          *bool  `json:"typing_anim"`
	BotDisplayName      string           `json:"bot_display_name"`
	BotDescription      string           `json:"bot_description"`
	BotShortAbout       string           `json:"bot_short_about"`
	BotCommands         []BotCommandItem `json:"bot_commands"`
	HelpText            string `json:"help_text"`
	RulesEnabled        bool   `json:"rules_enabled"`
	RulesText           string `json:"rules_text"`
	MaintenanceMode     bool   `json:"maintenance_mode"`
	MaintenanceText     string `json:"maintenance_text"`

	// QR Code Branded Background Studio
	QRBgEnabled bool   `json:"qr_bg_enabled"`
	QRTemplate  string `json:"qr_template"` // cyber_dark | midnight_gold | emerald_mesh | clean_light | custom
	QRPosition  string `json:"qr_position"` // center | top | bottom

	// Connection Tutorials per Platform
	TutorialAndroid string `json:"tutorial_android"`
	TutorialIOS     string `json:"tutorial_ios"`
	TutorialWindows string `json:"tutorial_windows"`
	TutorialMac     string `json:"tutorial_mac"`

	// Custom Invite Banner & Share Text (separate from Affiliate dashboard)
	InviteText      string `json:"invite_text"`
	InviteShareText string `json:"invite_share_text"`

	// Lucky Wheel (Spin-to-Win)
	WheelEnabled       bool   `json:"wheel_enabled"`
	WheelCooldownHours int    `json:"wheel_cooldown_hours"`
	WheelPurchaseMode  bool   `json:"wheel_purchase_mode"`  // spin is earned by purchases instead of a cooldown
	WheelEveryPurchases int   `json:"wheel_every_purchases"` // one spin per N successful purchases (default 2)
	WheelPrizesText    string `json:"wheel_prizes_text"` // lines: "Label|AmountIRR|Weight"
	BtnWheel           string `json:"btn_wheel"`
	BtnWheelStyle      string `json:"btn_wheel_style"`

	// Quick Add to App (1-Click Deep-Link Import)
	QuickAppEnabled   *bool  `json:"quick_app_enabled"`
	QuickAppText      string `json:"quick_app_text"`
	QuickAppV2rayNG   *bool  `json:"quick_app_v2rayng"`
	QuickAppHiddify   *bool  `json:"quick_app_hiddify"`
	QuickAppStreisand *bool  `json:"quick_app_streisand"`
	QuickAppV2Box     *bool  `json:"quick_app_v2box"`
	QuickAppHapp      *bool  `json:"quick_app_happ"`
	QuickAppIncy      *bool  `json:"quick_app_incy"`
	QuickAppNPV       *bool  `json:"quick_app_npv"`
	QuickAppV2rayTun  *bool  `json:"quick_app_v2raytun"`
	QRSizePct   int    `json:"qr_size_pct"` // 35..80
	QRPadding   int    `json:"qr_padding"`  // 8..36

	// User Provisioning & Client Self-Service Policy (v0.3.0 / v0.7.2)
	ClientCreateMode      string `json:"client_create_mode"`  // auto | ask | ask_or_auto
	UsernamePattern       string `json:"username_pattern"`    // prefix_uid_rand | prefix_rand | prefix_seq | tg_user_seq | custom_user | custom_user_rand | custom_tpl
	UsernamePrefix        string `json:"username_prefix"`
	UsernameSuffix        string `json:"username_suffix"`
	UsernameSep           string `json:"username_sep"`        // _ | - | ""
	UsernameRandLen       int    `json:"username_rand_len"`   // 3..12
	UsernameRandType      string `json:"username_rand_type"`  // hex | digits | letters | alnum
	UsernameTemplate      string `json:"username_template"`   // e.g. "{prefix}_{user}_{rand}"
	AllowCustomVolume     bool   `json:"allow_custom_volume"`
	AllowCustomDuration   bool   `json:"allow_custom_duration"`
	CustomPlanServerID    int64  `json:"custom_plan_server_id"`
	PricePerGBIRR         int64  `json:"price_per_gb_irr"`
	PricePerDayIRR        int64  `json:"price_per_day_irr"`
	MinCustomGB           int    `json:"min_custom_gb"`
	MaxCustomGB           int    `json:"max_custom_gb"`
	MinCustomDays         int    `json:"min_custom_days"`
	MaxCustomDays         int    `json:"max_custom_days"`
	DefaultIPLimit        int    `json:"default_ip_limit"`
	TrafficResetPolicy    string `json:"traffic_reset_policy"` // never | daily | weekly | monthly
	ConfigDeliveryMode    string `json:"config_delivery_mode"` // sub_only | configs_only | both
	ClientCanRenew        *bool  `json:"client_can_renew"`
	ClientCanAddVolume    *bool  `json:"client_can_add_volume"`
	ClientCanAddTime      *bool  `json:"client_can_add_time"`
	ClientCanRevokeSub    *bool  `json:"client_can_revoke_sub"`
	ClientCanResetTraffic *bool  `json:"client_can_reset_traffic"`
	ClientCanViewConfigs   *bool  `json:"client_can_view_configs"`
	ClientCanDeleteService *bool  `json:"client_can_delete_service"`

	// Custom Menu Button Labels, Colors & Visibility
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
	ShowSupport      *bool             `json:"show_support"`
	ShowHelp         *bool             `json:"show_help"`
	ShowCoupons      *bool             `json:"show_coupons"`
	ShowLang         *bool             `json:"show_lang"`
	BotTexts         map[string]string `json:"bot_texts,omitempty"`
	CustomButtons    []CustomButton    `json:"custom_buttons"`
	MenuButtons      []MenuButton      `json:"menu_buttons"`

	// User Categories (کاربر عادی / ادمین / فروشنده — custom allowed products & pricing per tier)
	UserCategories map[string]UserCategoryConfig `json:"user_categories,omitempty"`

	// Force-Join Channel
	ForceJoinEnabled bool   `json:"force_join_enabled"`
	ForceJoinChannel string `json:"force_join_channel"`
	ForceJoinURL     string `json:"force_join_url"`

	// Free Trial 3X-UI Account
	TrialEnabled   bool  `json:"trial_enabled"`
	TrialServerID  int64 `json:"trial_server_id"`
	TrialTrafficMB int   `json:"trial_traffic_mb"`
	TrialHours     int   `json:"trial_hours"`
	TrialMaxPerUsr int   `json:"trial_max_per_user"`

	// Referral / Affiliate Growth Engine
	ReferralEnabled  bool  `json:"referral_enabled"`
	ReferralPercent  int   `json:"referral_percent"`
	ReferralBonusIRR int64 `json:"referral_bonus_irr"`

	// Background Automation, Telegram Auto-Backup & Unified Ops Forum Group (Topics)
	AutoBackupHours        int   `json:"auto_backup_hours"`
	AutoBackupMinutes      int   `json:"auto_backup_minutes"`
	AutoPanelBackupMinutes int   `json:"auto_panel_backup_minutes"`
	BackupChatID           int64 `json:"backup_chat_id"`
	OpsGroupChatID    int64            `json:"ops_group_chat_id"`
	TopicSupportID    int64            `json:"topic_support_id"`
	TopicReceiptsID   int64            `json:"topic_receipts_id"`
	TopicBackupID     int64            `json:"topic_backup_id"`
	OpsTopics         map[string]int64 `json:"ops_topics,omitempty"`
	OpsGroupSendDM    *bool            `json:"ops_group_send_dm"` // ارسال همزمان رونوشت رسید به پی‌وی ادمین‌های مالی
	AlertServerHealth bool  `json:"alert_server_health"`
	AlertExpiry24h    bool  `json:"alert_expiry_24h"`

	// Card-to-Card + Two Approval Modes + Finance Admin Routing
	CardEnabled        bool    `json:"card_enabled"`
	CardNumber         string  `json:"card_number"`
	CardHolder         string  `json:"card_holder"`
	CardBank           string  `json:"card_bank"`
	CardSupportApprove *bool   `json:"card_support_approve"` // تایید توسط پشتیبان (پیش‌فرض: فعال)
	SMSWebhookKey      string  `json:"sms_webhook_key"`
	SMSAutoApprove     bool    `json:"sms_auto_approve"`     // تایید اتوماتیک (SMS Bridge / Webhook)
	FinanceAdminIDs    []int64 `json:"finance_admin_ids"`    // ادمین‌های بخش مالی برای دریافت صورتحساب و اسکرین‌شات

	// MLicense Integration (Selling, Lifecycle Webhooks & MLV2 Self-Licensing)
	MLicenseEnabled       bool   `json:"mlicense_enabled"`
	MLicenseURL           string `json:"mlicense_url"`
	MLicenseAPIKey        string `json:"mlicense_api_key"`
	MLicenseWebhookSecret string `json:"mlicense_webhook_secret"`
	MLicenseBundle        string `json:"mlicense_bundle"`
	MLicenseProduct       string `json:"mlicense_product"`

	// Crypto Gateway (NOWPayments + Optional Manual USDT)
	CryptoEnabled        bool   `json:"crypto_enabled"`
	NOWPaymentsAPIKey    string `json:"nowpayments_api_key"`
	NOWPaymentsIPNSecret string `json:"nowpayments_ipn_secret"`
	CryptoPayCurrency    string `json:"crypto_pay_currency"`
	ManualCryptoEnabled  bool   `json:"manual_crypto_enabled"`
	ManualCryptoWallet   string `json:"manual_crypto_wallet"`
	ManualCryptoNetwork  string `json:"manual_crypto_network"`
	StarsEnabled         bool   `json:"stars_enabled"`
	NotifyUsersServerEvents bool `json:"notify_users_server_events"`
	StatusPageURL        string `json:"status_page_url"`
	StarsPriceIRR        int64  `json:"stars_price_irr"` // toman per 1 Telegram Star
	USDToIRRRate         int64  `json:"usd_to_irr_rate"`

	// MControl Ecosystem & Outbound Proxy
	SocksProxy       string `json:"socks_proxy"`
	UseProxyTelegram bool   `json:"use_proxy_telegram"`
	UseProxyGitHub   bool   `json:"use_proxy_github"`
	MControlURL      string `json:"mcontrol_url"`
	MControlToken    string `json:"mcontrol_token"`

	// SMTP Email (for Password Recovery OTP)
	SMTPHost string `json:"smtp_host"`
	SMTPPort int    `json:"smtp_port"`
	SMTPUser string `json:"smtp_user"`
	SMTPPass string `json:"smtp_pass"`
	SMTPFrom string `json:"smtp_from"`

	// GitHub Updater
	UpdaterRepo  string `json:"updater_repo"`
	UpdaterToken string `json:"updater_token"`
	PublicURL      string `json:"public_url"`
}

func BoolVal(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

func BoolPtr(v bool) *bool { return &v }

type BotCommandItem struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

type UserCategoryProductRule struct {
	Enabled  bool   `json:"enabled"`
	PriceIRR *int64 `json:"price_irr,omitempty"`
	PriceUSD string `json:"price_usd,omitempty"`
}

type UserCategoryConfig struct {
	Enabled            bool                               `json:"enabled"`
	AllowAllProducts   bool                               `json:"allow_all_products"`
	AllowCustomPlan    *bool                              `json:"allow_custom_plan,omitempty"`
	PricePerGBIRR      *int64                             `json:"price_per_gb_irr,omitempty"`
	PricePerDayIRR     *int64                             `json:"price_per_day_irr,omitempty"`
	DiscountPercent    int                                `json:"discount_percent,omitempty"`
	AllowedCategoryIDs []int64                            `json:"allowed_category_ids,omitempty"`
	ProductRules       map[string]UserCategoryProductRule `json:"product_rules,omitempty"`
	Note               string                             `json:"note,omitempty"`
}

type CustomButton struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	Kind          string `json:"kind"`
	Value         string `json:"value"`
	Style         string `json:"style"`
	CustomEmojiID string `json:"custom_emoji_id,omitempty"`
}

type MenuButton struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	Icon          string `json:"icon"`
	CustomEmojiID string `json:"custom_emoji_id"` // optional Telegram animated custom emoji ID
	ShowIcon      bool   `json:"show_icon"`
	Color         string `json:"color"` // "" | primary | success | danger | purple | amber | yellow | cyan | pink | dark
	Action    string `json:"action"`     // shop | orders | wallet | custom_plan | trial | referral | wheel | gift_redeem | coupons | support | help | rules | custom_text | custom_url | admin
	Payload   string `json:"payload"`    // custom text or URL for custom_text / custom_url
	FullWidth bool   `json:"full_width"` // render on its own full-width row
	AdminOnly     bool         `json:"admin_only"`         // only visible to bot admins
	Enabled       bool         `json:"enabled"`
	Children      []MenuButton `json:"children,omitempty"` // optional submenu items when Action == "submenu"
}

type WebAdmin struct {
	ID            int64    `json:"id"`
	Username      string   `json:"username"`
	Role          string   `json:"role"`   // superadmin | bot_admin | operator | support
	BotID         int64    `json:"bot_id"` // 0 = All (superadmin), >0 = primary scoped bot
	BotName       string   `json:"bot_name,omitempty"`
	BotIDs        []int64  `json:"bot_ids,omitempty"`
	BotNames      []string `json:"bot_names,omitempty"`
	RecoveryEmail string `json:"recovery_email,omitempty"`
	RecoveryTGID  int64  `json:"recovery_tg_id,omitempty"`
	SecQ1         string `json:"sec_q1,omitempty"`
	SecQ2         string `json:"sec_q2,omitempty"`
	HasSecQ       bool   `json:"has_sec_q,omitempty"`
	CreatedAt     int64  `json:"created_at"`
}

type TGAdmin struct {
	BotID        int64  `json:"bot_id"`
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

type AdminBotOperator struct {
	ID                 int64  `json:"id"`
	BotID              int64  `json:"bot_id"`
	BotName            string `json:"bot_name,omitempty"`
	BotUsername        string `json:"bot_username,omitempty"`
	Name               string `json:"name"`
	PanelName          string `json:"panel_name"`
	PanelURL           string `json:"panel_url"`
	AssignedServerID   int64  `json:"assigned_server_id"`
	AssignedServerName string `json:"assigned_server_name,omitempty"`
	TelegramID        int64  `json:"telegram_id"`
	Email             string `json:"email"`
	WebAdminID        int64  `json:"web_admin_id"`
	WebUsername       string `json:"web_username,omitempty"`
	ActivationCode    string `json:"activation_code"`
	AutoOpen          bool   `json:"auto_open"`
	BillingMode       string `json:"billing_mode"` // "standard" | "prepaid"
	BalanceIRR        int64  `json:"balance_irr"`
	PricePerGBIRR     int64  `json:"price_per_gb_irr"`
	PricePerDayIRR    int64  `json:"price_per_day_irr"`
	BaseCreateFeeIRR  int64  `json:"base_create_fee_irr"`
	SuperAdmin        bool   `json:"super_admin"`
	CanCreateUsers    bool   `json:"can_create_users"`
	CanManageClients  bool   `json:"can_manage_clients"`
	CanAddVolume      bool   `json:"can_add_volume"`
	CanAddDays        bool   `json:"can_add_days"`
	CanResetTraffic   bool   `json:"can_reset_traffic"`
	CanRotateCreds    bool   `json:"can_rotate_creds"`
	CanDeleteClients  bool   `json:"can_delete_clients"`
	CanPayments       bool   `json:"can_payments"`
	CanOrders         bool   `json:"can_orders"`
	CanUsers          bool   `json:"can_users"`
	CanBroadcast      bool   `json:"can_broadcast"`
	Enabled           bool   `json:"enabled"`
	LiteMode          bool   `json:"lite_mode"`
	// Summary fields for list view (last 7 days)
	UsersCreated7d    int    `json:"users_created_7d,omitempty"`
	Renewals7d        int    `json:"renewals_7d,omitempty"`
	AssignedGB7d      int    `json:"assigned_gb_7d,omitempty"`
	CreatedAt         int64  `json:"created_at"`
}

type AdminActivity struct {
	ID          int64  `json:"id"`
	BotID       int64  `json:"bot_id"`
	AdminID     int64  `json:"admin_id"`
	AdminTGID   int64  `json:"admin_tg_id"`
	AdminName   string `json:"admin_name"`
	Action      string `json:"action"` // create_user | renew | add_volume | add_days | reset_traffic | rotate_creds | toggle_client | delete_client | credit_charge | credit_deduct
	TargetEmail string `json:"target_email"`
	ServerID    int64  `json:"server_id"`
	ServerName  string `json:"server_name"`
	VolumeGB    int    `json:"volume_gb"`
	Days        int    `json:"days"`
	CostIRR     int64  `json:"cost_irr"`
	Note        string `json:"note"`
	CreatedAt   int64  `json:"created_at"`
}

type AdminDailyStat struct {
	Day        string `json:"day"`
	Created    int    `json:"created"`
	Renewals   int    `json:"renewals"`
	AssignedGB int    `json:"assigned_gb"`
	SpentIRR   int64  `json:"spent_irr"`
}

type AdminOperatorReport struct {
	Operator        AdminBotOperator `json:"operator"`
	RangeDays       int              `json:"range_days"`
	UsersCreated    int              `json:"users_created"`
	RenewalsCount   int              `json:"renewals_count"`
	AddVolumeCount  int              `json:"add_volume_count"`
	ResetsCount     int              `json:"resets_count"`
	RotatesCount    int              `json:"rotates_count"`
	DeletesCount    int              `json:"deletes_count"`
	TotalAssignedGB int              `json:"total_assigned_gb"`
	TotalAddedDays  int              `json:"total_added_days"`
	TotalSpentIRR   int64            `json:"total_spent_irr"`
	TotalChargedIRR int64            `json:"total_charged_irr"`
	ActiveOrdersCnt int              `json:"active_orders_count"`
	Daily           []AdminDailyStat `json:"daily"`
	Activities      []AdminActivity  `json:"activities"`
	Orders          []Order          `json:"orders"`
}

type ServiceBindToken struct {
	ID               int64  `json:"id"`
	BotID            int64  `json:"bot_id"`
	Token            string `json:"token"`
	OrderID          int64  `json:"order_id"`
	ServerID         int64  `json:"server_id"`
	ClientEmail      string `json:"client_email"`
	ClientUUID       string `json:"client_uuid"`
	SubID            string `json:"sub_id"`
	SubURL           string `json:"sub_url"`
	ExpiresAtService int64  `json:"expires_at_service"`
	ProductName      string `json:"product_name"`
	CreatedByTGID    int64  `json:"created_by_tg_id"`
	CreatedByAdminID int64  `json:"created_by_admin_id"`
	ClaimedByTGID    int64  `json:"claimed_by_tg_id"`
	ClaimedOrderID   int64  `json:"claimed_order_id"`
	ClaimedAt        int64  `json:"claimed_at"`
	TokenExpiresAt   int64  `json:"token_expires_at"`
	CreatedAt        int64  `json:"created_at"`
}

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
	ID               int64  `json:"id"`
	BotID            int64  `json:"bot_id"`
	Code             string `json:"code"`
	AmountIRR        int64  `json:"amount_irr"`
	Note             string `json:"note"`
	CardTitle        string `json:"card_title"`
	TargetUserID     int64  `json:"target_user_id"`
	TargetCategoryID int64  `json:"target_category_id"`
	TargetProductID  int64  `json:"target_product_id"`
	Used             bool   `json:"used"`
	UsedBy           int64  `json:"used_by"`
	UsedAt           int64  `json:"used_at"`
	CreatedAt        int64  `json:"created_at"`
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

type FinanceAdminCandidate struct {
	TelegramID int64  `json:"telegram_id"`
	Name       string `json:"name"`
	Source     string `json:"source"` // operator | tg_admin | env_admin
	Role       string `json:"role"`
	Selected   bool   `json:"selected"`
}
