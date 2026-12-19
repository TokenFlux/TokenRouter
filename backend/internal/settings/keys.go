package settings

// keys.go defines runtime setting keys and default branding labels shared
// across multiple business modules so participants and public readers reference
// one canonical key name without introducing core-to-core dependencies.

const (
	// DefaultSiteName supplies fallback branding when stored site_name copy is
	// empty or unreadable.
	DefaultSiteName = "TokenRouter"

	// Shared site branding, localization, and link keys read across site,
	// billing, identity, and notification modules.
	SettingKeyFrontendURL = "frontend_url"
	SettingKeySiteName    = "site_name"
	SettingKeySiteTexts   = "site_texts"

	// Shared billing, pricing, and alert keys read by billing, site, routing,
	// provider, and localization helpers.
	SettingKeyBalanceIconSVG              = "balance_icon_svg"
	SettingKeyBalanceLowNotifyEnabled     = "balance_low_notify_enabled"
	SettingKeyBalanceLowNotifyRechargeURL = "balance_low_notify_recharge_url"
	SettingKeyBalanceLowNotifyThreshold   = "balance_low_notify_threshold"
	SettingKeyBalanceUnitName             = "balance_unit_name"
	SettingKeyBalanceUnitSymbol           = "balance_unit_symbol"
	SettingKeyProviderQuotaNotifyEmails   = "provider_quota_notify_emails"
	SettingKeyProviderQuotaNotifyEnabled  = "provider_quota_notify_enabled"
	SettingKeyReasoningPointRMBUnitPrice  = "reasoning_point_rmb_unit_price"
	SettingKeyUSDExchangeRate             = "usd_exchange_rate"

	// Shared identity and challenge keys exposed in public settings and
	// consumed by identity runtime policy.
	SettingKeyAliyunCaptchaEnabled                = "aliyun_captcha_enabled"
	SettingKeyAliyunCaptchaPrefix                 = "aliyun_captcha_prefix"
	SettingKeyAliyunCaptchaSceneID                = "aliyun_captcha_scene_id"
	SettingKeyEmailVerifyEnabled                  = "email_verify_enabled"
	SettingKeyForceEmailOnThirdPartySignup        = "force_email_on_third_party_signup"
	SettingKeyPasswordResetEnabled                = "password_reset_enabled"
	SettingKeyRegistrationEmailDomainQuotaEnabled = "registration_email_domain_quota_enabled"
	SettingKeyRegistrationEnabled                 = "registration_enabled"
	SettingKeyTencentCaptchaAppID                 = "tencent_captcha_app_id"
	SettingKeyTencentCaptchaEnabled               = "tencent_captcha_enabled"
	SettingKeyTotpEnabled                         = "totp_enabled"
	SettingKeyTurnstileEnabled                    = "turnstile_enabled"
	SettingKeyTurnstileSiteKey                    = "turnstile_site_key"
	SettingKeyUserEmailChangeEnabled              = "user_email_change_enabled"

	// Shared feature switches and ops settings read across module boundaries.
	SettingKeyAffiliateEnabled           = "affiliate_enabled"
	SettingKeyAllowUserViewErrorRequests = "allow_user_view_error_requests"
	SettingKeyBackendModeEnabled         = "backend_mode_enabled"
	SettingKeyCreativeEnabled            = "creative_enabled"
	SettingKeyInvitationCodeEnabled      = "invitation_code_enabled"
	SettingKeyOpsAdvancedSettings        = "ops_advanced_settings"
	SettingKeyPaymentEnabled             = "payment_enabled"
	SettingKeyPromoCodeEnabled           = "promo_code_enabled"
	SettingKeyRiskControlEnabled         = "risk_control_enabled"
)
