package httpconfig

// options.go defines browser CORS and CSP configuration, shared CSP source
// tokens, and the default content security policy.
// Browser integrations need their script, frame, and connection sources allowed
// by the response policy. The default CSP and RequiredCSPDirectiveValues share
// one canonical set of nonce, integration-domain, and tf CLI loopback tokens
// consumed by security-header middleware.

// CSP source tokens and DefaultCSPPolicy connect browser policy defaults with
// runtime CSP supplementation in server middleware.
const (
	// NonceTemplate marks positions replaced by the current request's nonce in CSP
	// policy text.
	NonceTemplate = "__CSP_NONCE__"
	// CloudflareInsightsDomain is the analytics script source granted by runtime
	// CSP supplementation.
	CloudflareInsightsDomain = "https://static.cloudflareinsights.com"
	// CloudflareTurnstileDomain is the Turnstile challenge source included in the
	// baseline CSP.
	CloudflareTurnstileDomain = "https://challenges.cloudflare.com"
	// GoogleIdentityScriptURL is the identity script source granted by runtime CSP
	// supplementation.
	GoogleIdentityScriptURL = "https://accounts.google.com/gsi/client"
	// GoogleIdentityResourceURL is the identity source granted to frame and
	// connection directives.
	GoogleIdentityResourceURL = "https://accounts.google.com/gsi/"
	// GoogleIdentityStyleURL is the identity stylesheet source granted by runtime
	// CSP supplementation.
	GoogleIdentityStyleURL = "https://accounts.google.com/gsi/style"
	// TencentCaptchaDomain is the CAPTCHA source granted to script, frame, and
	// connection directives.
	TencentCaptchaDomain = "https://turing.captcha.qcloud.com"
	// TencentCaptchaStaticDomain is the wildcard CAPTCHA stylesheet source granted
	// by policy supplementation.
	TencentCaptchaStaticDomain = "https://*.captcha.gtimg.com"
	// TencentCaptchaCDNDomain is a CAPTCHA script source granted by runtime CSP
	// supplementation.
	TencentCaptchaCDNDomain = "https://turing.captcha.gtimg.com"
	// TencentCaptchaGlobalDomain is the global CAPTCHA source granted to script
	// and frame directives.
	TencentCaptchaGlobalDomain = "https://ca.turing.captcha.qcloud.com"
	// TencentCaptchaGlobalCDNDomain is a global CAPTCHA script source granted by
	// policy supplementation.
	TencentCaptchaGlobalCDNDomain = "https://global.turing.captcha.gtimg.com"
	// TencentCaptchaPrehandleDomain is the CAPTCHA source granted to script,
	// connection, and frame directives.
	TencentCaptchaPrehandleDomain = "https://www.tycaptcha.com"
	// TencentCaptchaJQueryDomain is a CAPTCHA dependency script source granted by
	// policy supplementation.
	TencentCaptchaJQueryDomain = "https://cloudcache.tencentcs.com"
	// TencentCaptchaRceDomain is the CAPTCHA risk-check connection source granted
	// by policy supplementation.
	TencentCaptchaRceDomain = "https://rce.tencentrio.com"
	// TencentCaptchaWorkerSource grants the blob scheme to the supplemented
	// CAPTCHA worker directive.
	TencentCaptchaWorkerSource = "blob:"
	// AliyunCaptchaStaticDomain is the wildcard CAPTCHA source granted to script
	// and style directives.
	AliyunCaptchaStaticDomain = "https://*.alicdn.com"
	// StripeDomain is the wildcard Stripe source granted to script and frame
	// directives.
	StripeDomain = "https://*.stripe.com"
	// AirwallexStaticDomain is the production payment SDK source granted to script
	// and style directives.
	AirwallexStaticDomain = "https://static.airwallex.com"
	// AirwallexCheckoutDomain is the production checkout source granted to script,
	// style, and frame directives.
	AirwallexCheckoutDomain = "https://checkout.airwallex.com"
	// AirwallexDemoStaticDomain is the sandbox payment SDK source granted to
	// script and style directives.
	AirwallexDemoStaticDomain = "https://static-demo.airwallex.com"
	// AirwallexDemoCheckoutDomain is the sandbox checkout source granted to
	// script, style, and frame directives.
	AirwallexDemoCheckoutDomain = "https://checkout-demo.airwallex.com"

	// Loopback origins allow tf CLI web import on its fixed local port range.
	// @project-doc docs/interfaces/tf_cli_web_import.md#browser_security_headers
	tfCLILoopbackOrigin43110 = "http://127.0.0.1:43110"
	tfCLILoopbackOrigin43111 = "http://127.0.0.1:43111"
	tfCLILoopbackOrigin43112 = "http://127.0.0.1:43112"
	tfCLILoopbackOrigin43113 = "http://127.0.0.1:43113"
	tfCLILoopbackOrigin43114 = "http://127.0.0.1:43114"
	tfCLILoopbackOrigin43115 = "http://127.0.0.1:43115"
	tfCLILoopbackOrigin43116 = "http://127.0.0.1:43116"
	tfCLILoopbackOrigin43117 = "http://127.0.0.1:43117"
	tfCLILoopbackOrigin43118 = "http://127.0.0.1:43118"
	tfCLILoopbackOrigin43119 = "http://127.0.0.1:43119"

	// DefaultCSPPolicy supplies the baseline browser policy, including the nonce
	// placeholder replaced per HTML request by SecurityHeaders and frontend serving.
	DefaultCSPPolicy = "default-src 'self'; " +
		"worker-src 'self' " + TencentCaptchaWorkerSource + "; " +
		"script-src 'self' " + NonceTemplate + " " +
		GoogleIdentityScriptURL + " " +
		CloudflareTurnstileDomain + " " +
		AliyunCaptchaStaticDomain + " " +
		CloudflareInsightsDomain + " " +
		TencentCaptchaDomain + " " +
		TencentCaptchaCDNDomain + " " +
		TencentCaptchaGlobalDomain + " " +
		TencentCaptchaGlobalCDNDomain + " " +
		TencentCaptchaPrehandleDomain + " " +
		TencentCaptchaJQueryDomain + " " +
		StripeDomain + " " +
		AirwallexStaticDomain + " " +
		AirwallexCheckoutDomain + " " +
		AirwallexDemoStaticDomain + " " +
		AirwallexDemoCheckoutDomain + "; " +
		"style-src 'self' 'unsafe-inline' " +
		TencentCaptchaStaticDomain + " " +
		GoogleIdentityStyleURL + " " +
		"https://fonts.googleapis.com " +
		AliyunCaptchaStaticDomain + " " +
		AirwallexStaticDomain + " " +
		AirwallexCheckoutDomain + " " +
		AirwallexDemoStaticDomain + " " +
		AirwallexDemoCheckoutDomain + "; " +
		"img-src 'self' data: blob: https:; " +
		"font-src 'self' data: https://fonts.gstatic.com; " +
		"connect-src 'self' " +
		tfCLILoopbackOrigin43110 + " " +
		tfCLILoopbackOrigin43111 + " " +
		tfCLILoopbackOrigin43112 + " " +
		tfCLILoopbackOrigin43113 + " " +
		tfCLILoopbackOrigin43114 + " " +
		tfCLILoopbackOrigin43115 + " " +
		tfCLILoopbackOrigin43116 + " " +
		tfCLILoopbackOrigin43117 + " " +
		tfCLILoopbackOrigin43118 + " " +
		tfCLILoopbackOrigin43119 + " " +
		GoogleIdentityResourceURL + " " +
		TencentCaptchaDomain + " " +
		TencentCaptchaPrehandleDomain + " " +
		TencentCaptchaRceDomain + " https:; " +
		"frame-src " +
		GoogleIdentityResourceURL + " " +
		CloudflareTurnstileDomain + " " +
		TencentCaptchaDomain + " " +
		TencentCaptchaGlobalDomain + " " +
		TencentCaptchaPrehandleDomain + " " +
		StripeDomain + " " +
		AirwallexCheckoutDomain + " " +
		AirwallexDemoCheckoutDomain + "; " +
		"frame-ancestors 'none'; base-uri 'self'; form-action 'self'"
)

// RequiredCSPDirectiveValues lists the directive/source pairs granted by
// runtime policy supplementation for application frontend integrations.
var RequiredCSPDirectiveValues = []CSPDirectiveValue{
	{Directive: "script-src", Value: CloudflareInsightsDomain},
	{Directive: "script-src", Value: GoogleIdentityScriptURL},
	{Directive: "frame-src", Value: GoogleIdentityResourceURL},
	{Directive: "connect-src", Value: GoogleIdentityResourceURL},
	{Directive: "style-src", Value: GoogleIdentityStyleURL},
	{Directive: "script-src", Value: TencentCaptchaDomain},
	{Directive: "frame-src", Value: TencentCaptchaDomain},
	{Directive: "style-src", Value: TencentCaptchaStaticDomain},
	{Directive: "script-src", Value: TencentCaptchaCDNDomain},
	{Directive: "script-src", Value: TencentCaptchaGlobalDomain},
	{Directive: "script-src", Value: TencentCaptchaGlobalCDNDomain},
	{Directive: "script-src", Value: TencentCaptchaPrehandleDomain},
	{Directive: "script-src", Value: TencentCaptchaJQueryDomain},
	{Directive: "connect-src", Value: TencentCaptchaDomain},
	{Directive: "connect-src", Value: TencentCaptchaPrehandleDomain},
	{Directive: "connect-src", Value: TencentCaptchaRceDomain},
	{Directive: "frame-src", Value: TencentCaptchaGlobalDomain},
	{Directive: "frame-src", Value: TencentCaptchaPrehandleDomain},
	{Directive: "worker-src", Value: TencentCaptchaWorkerSource},
	{Directive: "script-src", Value: AliyunCaptchaStaticDomain},
	{Directive: "style-src", Value: AliyunCaptchaStaticDomain},
	{Directive: "script-src", Value: StripeDomain},
	{Directive: "frame-src", Value: StripeDomain},
	{Directive: "script-src", Value: AirwallexStaticDomain},
	{Directive: "script-src", Value: AirwallexCheckoutDomain},
	{Directive: "style-src", Value: AirwallexStaticDomain},
	{Directive: "style-src", Value: AirwallexCheckoutDomain},
	{Directive: "frame-src", Value: AirwallexCheckoutDomain},
	{Directive: "script-src", Value: AirwallexDemoStaticDomain},
	{Directive: "script-src", Value: AirwallexDemoCheckoutDomain},
	{Directive: "style-src", Value: AirwallexDemoStaticDomain},
	{Directive: "style-src", Value: AirwallexDemoCheckoutDomain},
	{Directive: "frame-src", Value: AirwallexDemoCheckoutDomain},
	{Directive: "connect-src", Value: tfCLILoopbackOrigin43110},
	{Directive: "connect-src", Value: tfCLILoopbackOrigin43111},
	{Directive: "connect-src", Value: tfCLILoopbackOrigin43112},
	{Directive: "connect-src", Value: tfCLILoopbackOrigin43113},
	{Directive: "connect-src", Value: tfCLILoopbackOrigin43114},
	{Directive: "connect-src", Value: tfCLILoopbackOrigin43115},
	{Directive: "connect-src", Value: tfCLILoopbackOrigin43116},
	{Directive: "connect-src", Value: tfCLILoopbackOrigin43117},
	{Directive: "connect-src", Value: tfCLILoopbackOrigin43118},
	{Directive: "connect-src", Value: tfCLILoopbackOrigin43119},
}

// CSPDirectiveValue pairs one CSP directive name with a required source token.
type CSPDirectiveValue struct {
	Directive string // exact CSP directive name
	Value     string // required source token
}

// CORSConfig contains allowed origins and the browser credential policy.
type CORSConfig struct {
	// AllowedOrigins is normalized by CORS. A wildcard takes precedence over
	// explicit origins and disables AllowCredentials for that middleware instance.
	AllowedOrigins []string `yaml:"allowed_origins"`
	// AllowCredentials permits browser credentials for matched explicit origins.
	// CORS forces it false when AllowedOrigins contains the wildcard.
	AllowCredentials bool `yaml:"allow_credentials"`
}

// CSPConfig supplies browser policy settings to the security-header middleware.
type CSPConfig struct {
	// Enabled publishes CSP on paths that SecurityHeaders treats as browser
	// pages. Baseline security headers are still emitted when CSP is disabled.
	Enabled bool `yaml:"enabled"`
	// Policy selects the CSP template. SecurityHeaders uses DefaultCSPPolicy
	// when blank and supplements configured sources for supported frontend integrations.
	Policy string `yaml:"policy"`
}
