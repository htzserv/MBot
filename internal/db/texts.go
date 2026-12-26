package db

import (
	"fmt"
	"strings"
	"sync"
)

type BotTextCategory struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Icon        string `json:"icon"`
	Description string `json:"description"`
}

type BotTextDef struct {
	Key         string   `json:"key"`
	Category    string   `json:"category"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Default     string   `json:"default"`
	Vars        []string `json:"vars"`
	AllowEmpty  bool     `json:"allow_empty"`
	LegacyField string   `json:"-"`
}

type BotTextItem struct {
	Key           string   `json:"key"`
	Category      string   `json:"category"`
	CategoryTitle string   `json:"category_title"`
	Title         string   `json:"title"`
	Description   string   `json:"description"`
	Value         string   `json:"value"`
	Default       string   `json:"default"`
	IsCustom      bool     `json:"is_custom"`
	AllowEmpty    bool     `json:"allow_empty"`
	Vars          []string `json:"vars"`
}

func BotTextCategories() []BotTextCategory {
	return []BotTextCategory{
		{ID: "start_menu", Title: "شروع و منوی اصلی", Icon: "🏠", Description: "پیام‌های خوش‌آمدگویی، منوی اصلی، انتخاب زبان و پروفایل کاربر"},
		{ID: "shop_orders", Title: "فروشگاه و خرید", Icon: "🛒", Description: "پیام‌های دسته‌بندی، محصولات، پلن دلخواه، کد تخفیف و اکانت تست"},
		{ID: "service_mgmt", Title: "سرویس‌های من و مدیریت", Icon: "📦", Description: "لیست سفارش‌ها، افزودن حجم/زمان، حذف سرویس و افزودن سریع به برنامه"},
		{ID: "wallet_payment", Title: "کیف پول و پرداخت", Icon: "💳", Description: "کیف پول، کارت‌به‌کارت، رسید پرداخت، درگاه ارزی و کارت هدیه"},
		{ID: "growth_support", Title: "دعوت، گردونه و پشتیبانی", Icon: "🎁", Description: "زیرمجموعه‌گیری، بنر دعوت، گردونه شانس و تیکت پشتیبانی"},
		{ID: "guides_rules", Title: "آموزش‌ها و قوانین", Icon: "📘", Description: "راهنمای اتصال، آموزش پلتفرم‌ها و قوانین استفاده"},
		{ID: "inline_bind", Title: "اتصال اینلاین (@)", Icon: "🔗", Description: "پیام‌ها و دکمه‌های اتصال یوزر به ربات از داخل چت با @"},
		{ID: "errors_gates", Title: "خطاها، قفل و تعمیرات", Icon: "🛡️", Description: "عضویت اجباری کانال، مسدودی، حالت تعمیرات و دکمه‌های عمومی"},
		{ID: "admin_bot", Title: "ربات ادمین", Icon: "⚙️", Description: "پیام‌های خوش‌آمد و منوی اختصاصی ادمین‌ها"},
	}
}

func BotTextCatalog() []BotTextDef {
	def := defaultSettings()
	return []BotTextDef{
		// 1. start_menu
		{
			Key: "welcome", Category: "start_menu", Title: "پیام خوش‌آمدگویی (/start)",
			Description: "فقط هنگام استارت ربات یا زدن دکمه خوش‌آمدگویی نمایش داده می‌شود.",
			Default:     def.WelcomeText,
			Vars:        []string{"{brand}", "{name}", "{username}", "{id}", "{balance}", "{orders}", "{referrals}", "{active_services}", "{group}"},
			LegacyField: "welcome_text",
		},
		{
			Key: "first_welcome", Category: "start_menu", Title: "پیام ویژه اولین ورود کاربر جدید",
			Description: "اگر پر باشد، فقط بار اول که کاربر جدید /start می‌زند ارسال می‌شود.",
			Default:     "",
			Vars:        []string{"{brand}", "{name}", "{username}", "{id}"},
			AllowEmpty:  true,
			LegacyField: "first_welcome_text",
		},
		{
			Key: "main_menu", Category: "start_menu", Title: "متن منوی اصلی (بازگشت به منو)",
			Description: "هنگام زدن «منوی اصلی» نمایش داده می‌شود تا پیام خوش‌آمد تکرار نشود.",
			Default:     "<b>{brand}</b>\n────────────────────\n▪ موجودی کیف پول: <b>{balance} تومان</b>\n\nبخش مورد نظر را انتخاب کنید:",
			Vars:        []string{"{brand}", "{name}", "{username}", "{id}", "{balance}", "{orders}", "{referrals}", "{active_services}", "{group}"},
		},
		{
			Key: "profile", Category: "start_menu", Title: "متن دکمه «اطلاعات کاربر»",
			Description: "اطلاعات حساب کاربر هنگام زدن دکمه پروفایل.",
			Default:     def.ProfileText,
			Vars:        []string{"{brand}", "{name}", "{username}", "{id}", "{balance}", "{orders}", "{referrals}", "{active_services}", "{group}"},
			LegacyField: "profile_text",
		},
		{
			Key: "message_footer", Category: "start_menu", Title: "فوتر (امضای) پایین پیام‌ها",
			Description: "به انتهای پیام‌های اصلی اضافه می‌شود (می‌تواند خالی باشد).",
			Default:     "",
			Vars:        []string{"{brand}", "{support}"},
			AllowEmpty:  true,
			LegacyField: "message_footer",
		},
		{
			Key: "input_placeholder", Category: "start_menu", Title: "متن راهنمای کادر تایپ (Placeholder)",
			Description: "متن خاکستری داخل کادر ارسال پیام تلگرام.",
			Default:     def.InputPlaceholder,
			AllowEmpty:  true,
			LegacyField: "input_placeholder",
		},
		{
			Key: "lang_picker", Category: "start_menu", Title: "پیام انتخاب زبان",
			Description: "متن نمایش‌داده‌شده در منوی انتخاب زبان فارسی/انگلیسی.",
			Default:     "🌐 <b>لطفاً زبان ربات را انتخاب کنید:</b>\n🌐 <b>Please select your preferred language:</b>",
		},
		{
			Key: "hybrid_menu_ready", Category: "start_menu", Title: "اعلان فعال شدن منوی سریع (Hybrid)",
			Description: "زمانی که حالت منوی ترکیبی فعال است همراه کیبورد پایین ارسال می‌شود.",
			Default:     "<b>{brand}</b> · منوی سریع فعال شد ▾",
			Vars:        []string{"{brand}"},
		},
		{
			Key: "reply_choose_below", Category: "start_menu", Title: "متن راهنمای کیبورد پایین",
			Description: "زیر دکمه‌های شیشه‌ای URL در حالت کیبورد Reply نمایش داده می‌شود.",
			Default:     "▾ از دکمه‌های زیر انتخاب کنید:",
		},

		// 2. shop_orders
		{
			Key: "shop_categories", Category: "shop_orders", Title: "عنوان انتخاب دسته‌بندی فروشگاه",
			Description: "متن بالای لیست دسته‌بندی‌ها در فروشگاه.",
			Default:     "<b>◆ فروشگاه — انتخاب دسته‌بندی</b>\n────────────────────\nدسته‌بندی مورد نظر را انتخاب کنید:",
		},
		{
			Key: "shop_products", Category: "shop_orders", Title: "عنوان انتخاب محصول",
			Description: "متن بالای لیست محصولات در یک دسته‌بندی.",
			Default:     "<b>◆ انتخاب محصول</b>\n────────────────────\nبرای مشاهده جزئیات و خرید روی محصول بزنید:",
		},
		{
			Key: "shop_empty", Category: "shop_orders", Title: "پیام خالی بودن فروشگاه",
			Description: "زمانی که هیچ محصول فعالی وجود ندارد.",
			Default:     "<b>◆ فروشگاه</b>\n────────────────────\nفعلاً محصول فعالی ثبت نشده است.",
		},
		{
			Key: "product_unavailable", Category: "shop_orders", Title: "خطای عدم دسترسی به محصول",
			Description: "وقتی محصول غیرفعال یا ناموجود باشد.",
			Default:     "✕ این محصول در حال حاضر در دسترس نیست.",
		},
		{
			Key: "product_out_of_stock", Category: "shop_orders", Title: "پیام اتمام موجودی انبار",
			Description: "وقتی موجودی کالای دیجیتال تمام شده باشد.",
			Default:     "✕ موجودی این کالا به اتمام رسیده است.",
		},
		{
			Key: "custom_plan_gb", Category: "shop_orders", Title: "ساخت سرویس دلخواه — مرحله حجم",
			Description: "درخواست حجم گیگابایت برای سرویس سفارشی.",
			Default:     "<b>▸ ساخت سرویس دلخواه (۱/۲ — حجم)</b>\n────────────────────\n▪ قیمت هر گیگ: <b>{price} تومان</b>\n▪ بازه مجاز: <b>{min} تا {max} گیگابایت</b>\n\nحجم مورد نظر را به عدد (GB) ارسال کنید:",
			Vars:        []string{"{price}", "{min}", "{max}"},
		},
		{
			Key: "custom_plan_days", Category: "shop_orders", Title: "ساخت سرویس دلخواه — مرحله مدت",
			Description: "درخواست تعداد روز برای سرویس سفارشی.",
			Default:     "<b>▸ ساخت سرویس دلخواه (مدت اعتبار)</b>\n────────────────────\n▪ قیمت هر روز: <b>{price} تومان</b>\n▪ بازه مجاز: <b>{min} تا {max} روز</b>\n\nتعداد روز مورد نظر را ارسال کنید:",
			Vars:        []string{"{price}", "{min}", "{max}"},
		},
		{
			Key: "custom_plan_confirm", Category: "shop_orders", Title: "تایید نهایی سرویس دلخواه",
			Description: "نمایش خلاصه حجم، مدت و قیمت قبل از پرداخت.",
			Default:     "<b>▸ تایید سرویس دلخواه</b>\n────────────────────\n▪ حجم: <b>{gb} GB</b>\n▪ مدت اعتبار: <b>{days} روز</b>\n▪ مبلغ قابل پرداخت: <b>{price} تومان</b>\n▪ موجودی کیف پول شما: <b>{balance} تومان</b>",
			Vars:        []string{"{gb}", "{days}", "{price}", "{balance}"},
		},
		{
			Key: "custom_name_prompt", Category: "shop_orders", Title: "درخواست نام دلخواه کانفیگ",
			Description: "وقتی حالت ساخت روی پرسش نام تنظیم باشد.",
			Default:     "<b>▸ نام دلخواه کانفیگ</b>\n────────────────────\nیک نام انگلیسی کوتاه برای کانفیگ خود تایپ و ارسال کنید (مثلاً <code>ali_vip</code>):",
		},
		{
			Key: "coupon_info", Category: "shop_orders", Title: "راهنمای دکمه کد تخفیف",
			Description: "وقتی کاربر روی دکمه کد تخفیف در منوی اصلی می‌زند.",
			Default:     "<b>🏷️ اعمال کد تخفیف</b>\n────────────────────\nبرای استفاده از کد تخفیف، وارد <b>فروشگاه</b> شوید، محصول مورد نظر را انتخاب کنید و روی دکمه <b>«اعمال کد تخفیف»</b> بزنید تا تخفیف به صورت خودکار روی قیمت اعمال شود.",
		},
		{
			Key: "coupon_prompt", Category: "shop_orders", Title: "درخواست وارد کردن کد تخفیف",
			Description: "هنگام زدن دکمه اعمال کد تخفیف روی محصول.",
			Default:     "<b>◈ اعمال کد تخفیف</b>\n────────────────────\nکد تخفیف خود را تایپ و ارسال کنید:",
		},
		{
			Key: "trial_creating", Category: "shop_orders", Title: "در حال ساخت اکانت تست",
			Description: "پیام انتظار هنگام دریافت اکانت تست رایگان.",
			Default:     "▸ در حال ساخت اکانت تست رایگان روی سرور 3X-UI...",
		},
		{
			Key: "order_creating", Category: "shop_orders", Title: "در حال ساخت و تحویل سفارش",
			Description: "پیام انتظار بعد از پرداخت از کیف پول.",
			Default:     "▸ در حال ساخت و تحویل سفارش شما...",
		},

		// 3. service_mgmt
		{
			Key: "orders_list", Category: "service_mgmt", Title: "عنوان لیست سرویس‌های من",
			Description: "متن بالای لیست سفارش‌های کاربر.",
			Default:     "<b>▪ سرویس‌ها و سفارش‌های من</b>\n────────────────────\nبرای مشاهده مصرف زنده، لینک اشتراک یا مدیریت سرویس روی سفارش بزنید:",
		},
		{
			Key: "orders_empty", Category: "service_mgmt", Title: "پیام نبود سرویس فعال",
			Description: "وقتی کاربر هنوز سفارشی ثبت نکرده است.",
			Default:     "<b>▪ سرویس‌های من</b>\n────────────────────\nشما هنوز سفارشی ثبت نکرده‌اید.",
		},
		{
			Key: "add_vol_prompt", Category: "service_mgmt", Title: "درخواست مقدار حجم اضافه",
			Description: "وقتی کاربر روی دکمه + حجم اضافه می‌زند.",
			Default:     "<b>▸ خرید حجم اضافه</b>\n────────────────────\n▪ هزینه هر گیگ: <b>{price} تومان</b>\n▪ موجودی شما: <b>{balance} تومان</b>\n\nتعداد گیگابایت مورد نظر را ارسال کنید (مثلاً <code>20</code>):",
			Vars:        []string{"{price}", "{balance}"},
		},
		{
			Key: "add_vol_success", Category: "service_mgmt", Title: "تایید افزودن حجم اضافه",
			Description: "پس از اعمال موفق حجم جدید روی سرویس.",
			Default:     "✓ <b>{gb} گیگابایت</b> حجم اضافه با موفقیت روی سرویس شما اعمال شد.",
			Vars:        []string{"{gb}"},
		},
		{
			Key: "add_days_prompt", Category: "service_mgmt", Title: "درخواست مقدار زمان اضافه",
			Description: "وقتی کاربر روی دکمه + زمان اضافه می‌زند.",
			Default:     "<b>▸ خرید زمان اضافه</b>\n────────────────────\n▪ هزینه هر روز: <b>{price} تومان</b>\n▪ موجودی شما: <b>{balance} تومان</b>\n\nتعداد روز مورد نظر را ارسال کنید (مثلاً <code>15</code>):",
			Vars:        []string{"{price}", "{balance}"},
		},
		{
			Key: "add_days_success", Category: "service_mgmt", Title: "تایید افزودن زمان اضافه",
			Description: "پس از اعمال موفق روزهای جدید روی سرویس.",
			Default:     "✓ <b>{days} روز</b> زمان اضافه با موفقیت روی سرویس شما اعمال شد.",
			Vars:        []string{"{days}"},
		},
		{
			Key: "delete_service_confirm", Category: "service_mgmt", Title: "تایید حذف سرویس توسط کاربر",
			Description: "پیام اخطار قبل از حذف دائمی کانفیگ.",
			Default:     "! <b>تایید حذف سرویس</b>\n────────────────────\nآیا مطمئن هستید که می‌خواهید سرویس <b>{service}</b> (کد <code>{code}</code>) را به‌صورت دائمی حذف کنید؟\n<i>کانفیگ شما از سرور پاک خواهد شد.</i>",
			Vars:        []string{"{service}", "{code}"},
		},
		{
			Key: "delete_service_done", Category: "service_mgmt", Title: "اعلان حذف موفق سرویس",
			Description: "پس از حذف سرویس از سرور و دیتابیس.",
			Default:     "✓ سرویس <b>{service}</b> (کد <code>{code}</code>) با موفقیت حذف شد.",
			Vars:        []string{"{service}", "{code}"},
		},
		{
			Key: "quick_app", Category: "service_mgmt", Title: "متن راهنمای افزودن سریع به برنامه",
			Description: "توضیح بالای دکمه‌های اتصال مستقیم به v2rayNG/Hiddify/...",
			Default:     def.QuickAppText,
			LegacyField: "quick_app_text",
		},
		{
			Key: "quick_app_disabled", Category: "service_mgmt", Title: "پیام غیرفعال بودن افزودن سریع",
			Description: "وقتی قابلیت Quick App خاموش باشد.",
			Default:     "▪ این بخش در حال حاضر غیرفعال است.",
		},
		{
			Key: "quick_app_no_service", Category: "service_mgmt", Title: "نبود سرویس برای افزودن سریع",
			Description: "وقتی کاربر سرویس فعالی ندارد.",
			Default:     "▪ شما در حال حاضر سرویس فعالی ندارید.\n▪ ابتدا یک سرویس تهیه کنید تا بتوانید با یک کلیک سرورها را وارد برنامه کنید.",
		},
		{
			Key: "configs_empty", Category: "service_mgmt", Title: "نیافتن کانفیگ تکی در لینک ساب",
			Description: "وقتی دریافت کانفیگ‌های تکی از ساب نتیجه‌ای نداشته باشد.",
			Default:     "✕ کانفیگ تکی در لینک اشتراک یافت نشد.",
		},

		// 4. wallet_payment
		{
			Key: "wallet_title", Category: "wallet_payment", Title: "عنوان کارت کیف پول",
			Description: "عنوان بالای صفحه افزایش اعتبار و کیف پول.",
			Default:     "افزایش اعتبار و کیف پول",
		},
		{
			Key: "insufficient_balance", Category: "wallet_payment", Title: "خطای کمبود موجودی کیف پول",
			Description: "وقتی موجودی کاربر برای خرید یا تمدید کافی نباشد.",
			Default:     "✕ موجودی کیف پول شما کافی نیست.",
		},
		{
			Key: "topup_auto_prompt", Category: "wallet_payment", Title: "درخواست مبلغ شارژ (تایید اتوماتیک)",
			Description: "شروع شارژ کارت‌به‌کارت اتوماتیک.",
			Default:     "<b>◈ افزایش با کارت‌به‌کارت (تایید اتوماتیک)</b>\n────────────────────\nمبلغ شارژ را به <b>تومان</b> وارد و ارسال کنید (مثلاً <code>150000</code>):",
		},
		{
			Key: "topup_support_prompt", Category: "wallet_payment", Title: "درخواست مبلغ شارژ (تایید پشتیبان)",
			Description: "شروع شارژ کارت‌به‌کارت با تایید پشتیبان.",
			Default:     "<b>◈ افزایش با کارت‌به‌کارت (تایید توسط پشتیبان)</b>\n────────────────────\nمبلغ شارژ را به <b>تومان</b> وارد و ارسال کنید (مثلاً <code>150000</code>):",
		},
		{
			Key: "topup_min_error", Category: "wallet_payment", Title: "خطای حداقل مبلغ شارژ",
			Description: "وقتی مبلغ واردشده کمتر از حداقل مجاز باشد.",
			Default:     "✕ مبلغ معتبر به تومان وارد کنید (حداقل ۱۰٬۰۰۰ تومان):",
		},
		{
			Key: "card_payment_info", Category: "wallet_payment", Title: "فاکتور پرداخت کارت‌به‌کارت",
			Description: "اطلاعات کارت بانکی، مبلغ و کد پیگیری.",
			Default:     "<b>▪ افزایش / پرداخت با کارت‌به‌کارت</b>\n────────────────────\n▪ بابت: <b>{desc}</b>\n▪ مبلغ دقیق: <b>{amount} تومان</b>\n▪ شماره کارت:\n<code>{card}</code>\n▪ به نام: <b>{holder}</b> ({bank})\n▪ شماره فاکتور: <code>{ref}</code>\n⚠️ این شماره را حتماً در «توضیحات» پرداخت بنویسید.\n\n{hint}",
			Vars:        []string{"{desc}", "{amount}", "{card}", "{holder}", "{bank}", "{ref}", "{hint}"},
		},
		{
			Key: "receipt_submitted", Category: "wallet_payment", Title: "تایید ثبت رسید توسط کاربر",
			Description: "بلافاصله بعد از ارسال اسکرین‌شات فیش یا شماره پیگیری.",
			Default:     "✓ <b>رسید شما ثبت شد و برای ادمین بخش مالی ارسال گردید</b>\n▪ کد پیگیری: <code>{ref}</code>\nپس از تایید، اعتبار/سرویس شما بلافاصله فعال خواهد شد.",
			Vars:        []string{"{ref}"},
		},
		{
			Key: "payment_rejected", Category: "wallet_payment", Title: "اعلان رد شدن پرداخت",
			Description: "پیام ارسالی به کاربر پس از رد تراکنش توسط ادمین.",
			Default:     "× پرداخت شما با کد <code>{ref}</code> توسط مدیریت رد شد.",
			Vars:        []string{"{ref}"},
		},
		{
			Key: "crypto_unavailable", Category: "wallet_payment", Title: "عدم تنظیم درگاه ارزی",
			Description: "وقتی درگاه کریپتو فعال یا تنظیم نباشد.",
			Default:     "✕ درگاه پرداخت ارزی در حال حاضر تنظیم نشده است.",
		},
		{
			Key: "gift_prompt", Category: "wallet_payment", Title: "درخواست کد کارت هدیه",
			Description: "وقتی کاربر وارد بخش شارژ با کارت هدیه می‌شود.",
			Default:     "<b>◈ شارژ کیف پول با کارت هدیه</b>\n────────────────────\nکد کارت هدیه خود را ارسال کنید (مثلاً <code>GIFT-A1B2-C3D4</code>):",
		},
		{
			Key: "gift_success", Category: "wallet_payment", Title: "موفقیت اعمال کارت هدیه",
			Description: "پس از شارژ شدن کیف پول با کد هدیه.",
			Default:     "✓ <b>کارت هدیه با موفقیت اعمال شد!</b>\n────────────────────\n▪ مبلغ هدیه: <b>{amount} تومان</b>\n▪ موجودی فعلی کیف پول: <b>{balance} تومان</b>",
			Vars:        []string{"{amount}", "{balance}"},
		},

		// 5. growth_support
		{
			Key: "invite", Category: "growth_support", Title: "متن بنر دعوت از دوستان",
			Description: "متن ارسالی در بخش «دعوت از دیگران».",
			Default:     def.InviteText,
			Vars:        []string{"{brand}", "{percent}", "{count}", "{earned}", "{link}"},
			LegacyField: "invite_text",
		},
		{
			Key: "invite_share", Category: "growth_support", Title: "متن اشتراک‌گذاری لینک دعوت",
			Description: "متن پیش‌فرض هنگام فوروارد لینک دعوت.",
			Default:     def.InviteShareText,
			Vars:        []string{"{brand}"},
			LegacyField: "invite_share_text",
		},
		{
			Key: "ref_bonus_received", Category: "growth_support", Title: "اعلان پاداش عضویت زیرمجموعه",
			Description: "زمانی که کاربر جدید با لینک معرف عضو می‌شود و پاداش نقدی دارد.",
			Default:     "◎ کاربر جدید با لینک دعوت شما عضو شد و <b>{bonus} تومان</b> پاداش به کیف پول شما اضافه گردید.",
			Vars:        []string{"{bonus}"},
		},
		{
			Key: "ref_joined_notice", Category: "growth_support", Title: "اعلان عضویت زیرمجموعه جدید (بدون پاداش)",
			Description: "زمانی که کاربر جدید با لینک معرف عضو می‌شود.",
			Default:     "◎ یک کاربر جدید با لینک دعوت شما وارد ربات شد! از هر خرید او پورسانت دریافت می‌کنید.",
		},
		{
			Key: "wheel_disabled", Category: "growth_support", Title: "غیرفعال بودن گردونه شانس",
			Description: "زمانی که گردونه شانس توسط ادمین خاموش است.",
			Default:     "▪ گردونه شانس در حال حاضر غیرفعال است.",
		},
		{
			Key: "wheel_cooldown", Category: "growth_support", Title: "اعلان زمان باقی‌مانده تا چرخش بعدی",
			Description: "وقتی کاربر قبلاً نوبت این دوره را چرخانده باشد.",
			Default:     "▪ شما نوبت این دوره خود را استفاده کرده‌اید.\n▪ زمان باقی‌مانده تا چرخش بعدی: <b>{hours} ساعت و {mins} دقیقه</b>",
			Vars:        []string{"{hours}", "{mins}"},
		},
		{
			Key: "wheel_win", Category: "growth_support", Title: "پیام برنده شدن در گردونه شانس",
			Description: "وقتی جایزه نقدی به کیف پول کاربر اضافه می‌شود.",
			Default:     "▪ جایزه شما: <b>{prize}</b>\n▪ موجودی فعلی کیف پول: <b>{balance} تومان</b>",
			Vars:        []string{"{prize}", "{balance}"},
		},
		{
			Key: "wheel_lose", Category: "growth_support", Title: "پیام نتیجه پوچ گردونه شانس",
			Description: "وقتی نتیجه چرخش بدون جایزه نقدی باشد.",
			Default:     "✦ <b>نتیجه گردونه شانس</b>\n────────────────────\n▪ نتیجه: <b>{prize}</b>\nفردا دوباره شانس خود را امتحان کنید!",
			Vars:        []string{"{prize}"},
		},
		{
			Key: "support_direct", Category: "growth_support", Title: "صفحه پشتیبانی مستقیم",
			Description: "زمانی که آیدی پشتیبانی تنظیم شده است.",
			Default:     "<b>💬 پشتیبانی مستقیم</b>\n────────────────────\n▪ آیدی پشتیبانی: <b>{support}</b>\nروی دکمه زیر بزنید تا مستقیم وارد چت با پشتیبان شوید:",
			Vars:        []string{"{support}"},
		},
		{
			Key: "support_no_user", Category: "growth_support", Title: "صفحه پشتیبانی (ارسال تیکت)",
			Description: "زمانی که آیدی پشتیبانی ثبت نشده و فقط تیکت فعال است.",
			Default:     "<b>💬 پشتیبانی مستقیم</b>\n────────────────────\nپیام خود را ارسال کنید تا مستقیم به پی‌وی پشتیبان برسد:",
		},
		{
			Key: "ticket_prompt", Category: "growth_support", Title: "درخواست نوشتن متن تیکت",
			Description: "وقتی کاربر روی ثبت تیکت جدید می‌زند.",
			Default:     "<b>▸ ارسال تیکت پشتیبانی</b>\n────────────────────\nپیام یا سوال خود را در یک پیام بنویسید و ارسال کنید:",
		},
		{
			Key: "ticket_submitted", Category: "growth_support", Title: "تایید ثبت تیکت پشتیبانی",
			Description: "بلافاصله پس از ارسال تیکت توسط کاربر.",
			Default:     "✓ <b>پیام پشتیبانی #{id} ثبت و مستقیم به پشتیبان ارسال شد</b>\nپاسخ شما در همین چت ارسال خواهد شد.",
			Vars:        []string{"{id}"},
		},

		// 6. guides_rules
		{
			Key: "help", Category: "guides_rules", Title: "متن عمومی راهنمای اتصال",
			Description: "متن اصلی صفحه راهنما و آموزش.",
			Default:     def.HelpText,
			LegacyField: "help_text",
		},
		{
			Key: "tut_android", Category: "guides_rules", Title: "آموزش اتصال اندروید",
			Description: "راهنمای پیش‌فرض اپلیکیشن‌های اندروید.",
			Default:     def.TutorialAndroid,
			LegacyField: "tutorial_android",
		},
		{
			Key: "tut_ios", Category: "guides_rules", Title: "آموزش اتصال آیفون (iOS)",
			Description: "راهنمای پیش‌فرض اپلیکیشن‌های آیفون.",
			Default:     def.TutorialIOS,
			LegacyField: "tutorial_ios",
		},
		{
			Key: "tut_windows", Category: "guides_rules", Title: "آموزش اتصال ویندوز",
			Description: "راهنمای پیش‌فرض اپلیکیشن‌های ویندوز.",
			Default:     def.TutorialWindows,
			LegacyField: "tutorial_windows",
		},
		{
			Key: "tut_mac", Category: "guides_rules", Title: "آموزش اتصال مک (macOS)",
			Description: "راهنمای پیش‌فرض اپلیکیشن‌های مک.",
			Default:     def.TutorialMac,
			LegacyField: "tutorial_mac",
		},
		{
			Key: "rules", Category: "guides_rules", Title: "متن قوانین و شرایط استفاده",
			Description: "متن صفحه قوانین و قفل پذیرش قوانین.",
			Default:     def.RulesText,
			Vars:        []string{"{brand}", "{name}"},
			LegacyField: "rules_text",
		},
		{
			Key: "rules_accept_btn", Category: "guides_rules", Title: "متن دکمه پذیرش قوانین",
			Description: "عنوان دکمه تایید قوانین.",
			Default:     "✓ قوانین را می‌پذیرم",
		},

		// 7. inline_bind
		{
			Key: "inline_bind_card", Category: "inline_bind", Title: "کارت اتصال یوزر در چت (اینلاین @)",
			Description: "پیامی که هنگام صدا زدن ربات با @ داخل چت مشتری ارسال می‌شود.",
			Default:     "🔗 <b>اتصال سرویس به ربات {brand}</b>\n────────────────────\n▪ سرویس: <code>{service}</code>\n▪ وضعیت: <b>{status}</b>\n▪ سرور: <b>{server}</b>\n▪ مصرف: <code>{usage}</code>\n▪ انقضا: <b>{expiry}</b>\n\nبرای اتصال این سرویس به حساب خود و مدیریت کامل آن (تمدید، حجم اضافه، QR و لینک)، روی دکمه زیر بزنید:",
			Vars:        []string{"{brand}", "{service}", "{status}", "{server}", "{usage}", "{expiry}"},
		},
		{
			Key: "inline_bind_btn", Category: "inline_bind", Title: "متن دکمه اتصال سرویس به ربات",
			Description: "دکمه شیشه‌ای زیر کارت اتصال اینلاین.",
			Default:     "🔗 اتصال سرویس به حساب من",
		},
		{
			Key: "bind_success", Category: "inline_bind", Title: "پیام موفقیت اتصال سرویس به کاربر",
			Description: "بلافاصله پس از اتصال موفق سرویس از طریق لینک عمیق.",
			Default:     "✅ <b>سرویس <code>{service}</code> با موفقیت به حساب شما متصل شد!</b>\nاز این پس می‌توانید تمام کارهای سرویس (تمدید، خرید حجم و زمان، تغییر لینک، QR Code و...) را از بخش <b>سرویس‌های من</b> انجام دهید.",
			Vars:        []string{"{service}", "{brand}", "{name}"},
		},
		{
			Key: "bind_already_used", Category: "inline_bind", Title: "خطای لینک اتصال استفاده‌شده",
			Description: "وقتی لینک اتصال قبلاً توسط کاربر دیگری فعال شده باشد.",
			Default:     "✕ این لینک اتصال قبلاً توسط کاربر دیگری استفاده شده است.",
		},
		{
			Key: "bind_expired", Category: "inline_bind", Title: "خطای منقضی شدن لینک اتصال",
			Description: "وقتی بیش از ۷ روز از ساخت لینک اتصال گذشته باشد.",
			Default:     "✕ اعتبار این لینک اتصال به پایان رسیده است؛ لطفاً از پشتیبانی لینک جدید بگیرید.",
		},
		{
			Key: "bind_invalid", Category: "inline_bind", Title: "خطای نامعتبر بودن لینک اتصال",
			Description: "وقتی توکن اتصال در سیستم وجود نداشته باشد.",
			Default:     "✕ لینک اتصال نامعتبر است یا یافت نشد.",
		},
		{
			Key: "bind_owner_preview", Category: "inline_bind", Title: "پیام پیش‌نمایش برای ادمین فرستنده",
			Description: "وقتی خود ادمین روی لینک اتصالی که فرستاده می‌زند (توکن مصرف نمی‌شود).",
			Default:     "ℹ️ <b>لینک اتصال معتبر است</b>\n────────────────────\n▪ سرویس: <code>{service}</code>\n▪ این پیام فقط برای خود شما نمایش داده شد تا لینک مصرف نشود. مشتری با زدن دکمه، سرویس را به حساب خودش متصل می‌کند.",
			Vars:        []string{"{service}"},
		},

		// 8. errors_gates
		{
			Key: "maintenance", Category: "errors_gates", Title: "پیام حالت تعمیرات",
			Description: "زمانی که ربات در حالت بروزرسانی و نگهداری است.",
			Default:     def.MaintenanceText,
			LegacyField: "maintenance_text",
		},
		{
			Key: "force_join", Category: "errors_gates", Title: "پیام عضویت اجباری کانال",
			Description: "زمانی که کاربر هنوز عضو کانال اجباری نشده است.",
			Default:     "<b>▪ عضویت در کانال الزامی است</b>\n────────────────────\nبرای استفاده از ربات <b>{brand}</b>، ابتدا در کانال زیر عضو شوید و سپس دکمه بررسی مجدد را بزنید:",
			Vars:        []string{"{brand}"},
		},
		{
			Key: "force_join_btn", Category: "errors_gates", Title: "متن دکمه عضویت در کانال",
			Description: "دکمه لینک کانال در قفل عضویت اجباری.",
			Default:     "▸ عضویت در کانال",
		},
		{
			Key: "force_join_check_btn", Category: "errors_gates", Title: "متن دکمه بررسی مجدد عضویت",
			Description: "دکمه تایید عضویت در کانال.",
			Default:     "✓ عضو شدم (بررسی مجدد)",
		},
		{
			Key: "user_blocked", Category: "errors_gates", Title: "پیام مسدود بودن حساب کاربر",
			Description: "زمانی که کاربر توسط مدیریت بلاک شده باشد.",
			Default:     "✕ دسترسی حساب شما توسط مدیریت محدود شده است.",
		},
		{
			Key: "back_to_menu_btn", Category: "errors_gates", Title: "متن دکمه بازگشت به منوی اصلی",
			Description: "دکمه‌ای که کاربر را به منوی اصلی برمی‌گرداند.",
			Default:     "‹ منوی اصلی",
		},

		// 9. admin_bot
		{
			Key: "admin_welcome", Category: "admin_bot", Title: "پیام خوش‌آمدگویی ربات ادمین",
			Description: "هنگام /start یا ورود اولیه ادمین به ربات.",
			Default:     def.AdminBotWelcome,
			Vars:        []string{"{brand}", "{name}", "{username}", "{id}"},
			LegacyField: "admin_bot_welcome",
		},
		{
			Key: "admin_main_menu", Category: "admin_bot", Title: "متن منوی اصلی ربات ادمین (بازگشت)",
			Description: "هنگام بازگشت به منوی ادمین تا پیام خوش‌آمد تکرار نشود.",
			Default:     "<b>⚙️ منوی مدیریت {brand}</b>\n────────────────────\n▪ ادمین: <b>{name}</b>",
			Vars:        []string{"{brand}", "{name}", "{username}", "{id}"},
		},
		{
			Key: "admin_no_access", Category: "admin_bot", Title: "پیام عدم دسترسی اپراتور",
			Description: "زمانی که ادمین به یک بخش مجوز نداشته باشد.",
			Default:     "✕ دسترسی به این بخش برای حساب شما فعال نیست.",
		},
	}
}

var (
	botTextCatalogOnce sync.Once
	botTextCatalogMap  map[string]BotTextDef
)

func findBotTextDef(key string) (BotTextDef, bool) {
	botTextCatalogOnce.Do(func() {
		cat := BotTextCatalog()
		botTextCatalogMap = make(map[string]BotTextDef, len(cat))
		for _, d := range cat {
			botTextCatalogMap[d.Key] = d
		}
	})
	d, ok := botTextCatalogMap[key]
	return d, ok
}

func getLegacyTextField(st Settings, field string) string {
	switch field {
	case "welcome_text":
		return st.WelcomeText
	case "first_welcome_text":
		return st.FirstWelcomeText
	case "profile_text":
		return st.ProfileText
	case "message_footer":
		return st.MessageFooter
	case "input_placeholder":
		return st.InputPlaceholder
	case "help_text":
		return st.HelpText
	case "tutorial_android":
		return st.TutorialAndroid
	case "tutorial_ios":
		return st.TutorialIOS
	case "tutorial_windows":
		return st.TutorialWindows
	case "tutorial_mac":
		return st.TutorialMac
	case "rules_text":
		return st.RulesText
	case "maintenance_text":
		return st.MaintenanceText
	case "invite_text":
		return st.InviteText
	case "invite_share_text":
		return st.InviteShareText
	case "quick_app_text":
		return st.QuickAppText
	case "admin_bot_welcome":
		return st.AdminBotWelcome
	default:
		return ""
	}
}

func setLegacyTextField(st *Settings, field, val string) {
	switch field {
	case "welcome_text":
		st.WelcomeText = val
	case "first_welcome_text":
		st.FirstWelcomeText = val
	case "profile_text":
		st.ProfileText = val
	case "message_footer":
		st.MessageFooter = val
	case "input_placeholder":
		st.InputPlaceholder = val
	case "help_text":
		st.HelpText = val
	case "tutorial_android":
		st.TutorialAndroid = val
	case "tutorial_ios":
		st.TutorialIOS = val
	case "tutorial_windows":
		st.TutorialWindows = val
	case "tutorial_mac":
		st.TutorialMac = val
	case "rules_text":
		st.RulesText = val
	case "maintenance_text":
		st.MaintenanceText = val
	case "invite_text":
		st.InviteText = val
	case "invite_share_text":
		st.InviteShareText = val
	case "quick_app_text":
		st.QuickAppText = val
	case "admin_bot_welcome":
		st.AdminBotWelcome = val
	}
}

// ResolveBotText returns the effective text value for key, checking legacy Settings fields,
// BotTexts overrides, and catalog defaults (honoring AllowEmpty).
func ResolveBotText(st Settings, key string) string {
	d, ok := findBotTextDef(key)
	if !ok {
		if st.BotTexts != nil {
			if v, exists := st.BotTexts[key]; exists {
				return v
			}
		}
		return ""
	}
	if d.LegacyField != "" {
		v := getLegacyTextField(st, d.LegacyField)
		if d.AllowEmpty {
			if v == "" && st.BotTexts != nil {
				if ov, exists := st.BotTexts[key]; exists {
					return ov
				}
			}
			return v
		}
		if strings.TrimSpace(v) != "" {
			return v
		}
		if st.BotTexts != nil {
			if ov, exists := st.BotTexts[key]; exists && strings.TrimSpace(ov) != "" {
				return ov
			}
		}
		return d.Default
	}
	if st.BotTexts != nil {
		if v, exists := st.BotTexts[key]; exists {
			if d.AllowEmpty || strings.TrimSpace(v) != "" {
				return v
			}
		}
	}
	return d.Default
}

func ApplyBotTextUpdate(st *Settings, key, value string, reset bool) error {
	key = strings.TrimSpace(key)
	d, ok := findBotTextDef(key)
	if !ok {
		return fmt.Errorf("unknown text key: %s", key)
	}
	if st.BotTexts == nil {
		st.BotTexts = map[string]string{}
	}
	if reset {
		delete(st.BotTexts, key)
		if d.LegacyField != "" {
			setLegacyTextField(st, d.LegacyField, d.Default)
		}
		return nil
	}
	if !d.AllowEmpty && strings.TrimSpace(value) == "" {
		delete(st.BotTexts, key)
		if d.LegacyField != "" {
			setLegacyTextField(st, d.LegacyField, d.Default)
		}
		return nil
	}
	if d.LegacyField != "" {
		setLegacyTextField(st, d.LegacyField, value)
		if value == d.Default {
			delete(st.BotTexts, key)
		} else {
			st.BotTexts[key] = value
		}
		return nil
	}
	if value == d.Default {
		delete(st.BotTexts, key)
	} else {
		st.BotTexts[key] = value
	}
	return nil
}

func ResetBotTextsByCategory(st *Settings, category string) {
	category = strings.TrimSpace(category)
	for _, d := range BotTextCatalog() {
		if category == "" || d.Category == category {
			_ = ApplyBotTextUpdate(st, d.Key, "", true)
		}
	}
}

func ListBotTextItems(st Settings) ([]BotTextCategory, []BotTextItem, int) {
	cats := BotTextCategories()
	catTitles := make(map[string]string, len(cats))
	for _, c := range cats {
		catTitles[c.ID] = c.Title
	}
	catalog := BotTextCatalog()
	items := make([]BotTextItem, 0, len(catalog))
	customCnt := 0
	for _, d := range catalog {
		val := ResolveBotText(st, d.Key)
		isCustom := strings.TrimSpace(val) != strings.TrimSpace(d.Default)
		if d.AllowEmpty {
			isCustom = val != d.Default
		}
		if isCustom {
			customCnt++
		}
		vars := d.Vars
		if vars == nil {
			vars = []string{}
		}
		items = append(items, BotTextItem{
			Key:           d.Key,
			Category:      d.Category,
			CategoryTitle: catTitles[d.Category],
			Title:         d.Title,
			Description:   d.Description,
			Value:         val,
			Default:       d.Default,
			IsCustom:      isCustom,
			AllowEmpty:    d.AllowEmpty,
			Vars:          vars,
		})
	}
	return cats, items, customCnt
}
