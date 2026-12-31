// settings.ts supplies English messages for site and gateway configuration,
// error handling, and TLS fingerprint settings. Form labels, effective-value
// hints, validation failures, and save results describe the settings exposed by
// administrator panels through stable translation paths.

export default {
  // Settings
  settings: {
    responsesWS: {
      title: 'Long connections and connection pool',
      description:
        'Tune Responses WebSocket pool, timeout and session parameters. Changes apply online after saving. Group protocol permissions decide whether clients can use long connections.',
      advanced: 'Advanced parameters',
      advancedHint: 'Dynamic limits, prewarming and session continuation',
      restore: 'Reset all to defaults',
      resetField: 'Use default',
      applies:
        'Empty fields use deployment defaults; the gray number in each field is the effective value. Pool limits change gradually and active connections close after their sessions finish. Timeouts apply from the next turn or wait.',
      loadError: 'Could not load connection settings. Try again.',
      saveError: 'Could not save connection settings.',
      applyError:
        'Settings were saved, but applying them failed. Check the service logs and effective values.',
      retry: 'Reload',
      restoring: 'All parameters return to deployment defaults after saving.',
      units: {
        seconds: 's',
        ms: 'ms',
        mib: 'MiB',
      },
      groups: {
        pool: {
          title: 'Upstream pool',
          hint: 'Each provider has its own pool of upstream connections that sessions draw from.',
        },
        client: {
          title: 'Client connections',
          hint: 'WebSocket connections from clients to the gateway.',
        },
        messageSize: {
          title: 'Message size',
        },
        timeout: {
          title: 'Upstream timeouts',
          hint: 'How long to wait when connecting to the upstream and exchanging messages.',
        },
        dynamic: {
          title: 'Dynamic connection limit',
        },
        prewarm: {
          title: 'Prewarming',
        },
        session: {
          title: 'Session continuation',
        },
      },
      fields: {
        max_conns_per_provider: 'Max connections per provider',
        queue_limit_per_conn: 'Queue limit per connection',
        min_idle_per_provider: 'Min idle connections',
        max_idle_per_provider: 'Max idle connections',
        max_ingress_connections_per_api_key: 'Max connections per API key',
        client_first_message_timeout_seconds: 'First message timeout',
        ingress_inter_turn_idle_timeout_seconds: 'Max idle time between turns',
        client_read_limit_bytes: 'Max message size',
        http_bridge_threshold_bytes: 'HTTP fallback size',
        dial_timeout_seconds: 'Connect',
        read_timeout_seconds: 'Wait for upstream message',
        write_timeout_seconds: 'Send message',
        dynamic_max_conns_by_provider_concurrency_enabled: 'Scale with provider concurrency',
        oauth_max_conns_factor: 'OAuth provider factor',
        apikey_max_conns_factor: 'API key provider factor',
        pool_target_utilization: 'Target utilization',
        prewarm_cooldown_ms: 'Min prewarm interval',
        ingress_previous_response_recovery_enabled:
          'Recover when the upstream loses the previous turn',
        sticky_session_ttl_seconds: 'Provider session retention',
        sticky_response_id_ttl_seconds: 'Response continuation retention',
      },
      hints: {
        max_conns_per_provider: 'Limits computed from concurrency are capped at this value.',
        queue_limit_per_conn:
          'Requests that can wait on each connection when all connections are busy.',
        min_idle_per_provider: 'Connections kept ready while idle.',
        max_idle_per_provider: '0 keeps no idle connections.',
        max_ingress_connections_per_api_key: '0 means unlimited.',
        client_first_message_timeout_seconds:
          'Close the connection if the client takes longer than this to send its first request.',
        ingress_inter_turn_idle_timeout_seconds: '0 means unlimited.',
        client_read_limit_bytes: 'Reject larger client messages. Changes apply to new connections.',
        http_bridge_threshold_bytes:
          'Larger requests go to the upstream over HTTP. The group must allow this conversion.',
        dial_timeout_seconds:
          'Allow this long to open a new upstream connection and complete the handshake.',
        read_timeout_seconds:
          'Limit the wait for each upstream message. A full response can take longer.',
        write_timeout_seconds: 'Limit how long the gateway can spend writing one message upstream.',
        dynamic_max_conns_by_provider_concurrency_enabled:
          "Each provider's limit is its concurrency times the matching factor, up to the per-provider maximum. Providers with unlimited concurrency use that maximum.",
        oauth_max_conns_factor:
          "Multiply the OAuth provider's concurrency by this factor to size its pool.",
        apikey_max_conns_factor:
          "Multiply the API key provider's concurrency by this factor to size its pool.",
        pool_target_utilization:
          'Between 0 and 1. The pool prepares requests ÷ target utilization connections, so lower values keep more spare connections.',
        prewarm_cooldown_ms:
          'Space out warmup attempts for the same provider to avoid bursts of new connections.',
        ingress_previous_response_recovery_enabled:
          'When the upstream cannot find the previous response, retry once without its ID. Requests that carry tool call output return the error.',
        sticky_session_ttl_seconds:
          'Remember the preferred provider for later requests in the same session.',
        sticky_response_id_ttl_seconds:
          'Keep the response ID linked to the provider so later requests can continue from that response.',
      },
    },

    title: 'System Settings',
    description: 'Manage registration, email verification, default values, and SMTP settings',
    tabs: {
      general: 'General',
      agreement: 'Agreement',
      features: 'Features',
      security: 'Security',
      users: 'Users',
      gateway: 'Gateway',
      email: 'Email',
      backup: 'Backup',
      payment: 'Payment',
    },
    gatewaySections: {
      label: 'Gateway setting categories',
      general: 'General',
      anthropic: 'Anthropic',
      openai: 'OpenAI',
      grok: 'Grok',
      antigravity: 'Antigravity',
      ollamaCloud: 'Ollama Cloud',
    },
    preAggregation: {
      title: 'Pre-aggregation',
      description: 'Manage usage and operations aggregation jobs and coverage status.',
      usage: 'Usage aggregation',
      usageHint:
        'Build hourly and daily usage summaries for faster reports. When off, queries use raw records. Billing is unaffected.',
      ops: 'Operations aggregation',
      opsHint:
        'Summarize traffic, errors and latency for faster historical queries. Live monitoring and alerts still use raw data.',
      enabled: 'Enable job',
      interval: 'Refresh interval (seconds)',
      intervalHint:
        'Set the usage update interval to 30–3600 seconds. Shorter intervals keep data fresher and increase database load.',
      coverage: 'Coverage',
      phase: 'Phase',
      lastSuccess: 'Last success',
      lastDuration: 'Last duration',
      lag: 'Data lag',
      lastError: 'Last error',
      unavailable: 'Disabled by deployment configuration',
      noData: 'No data',
      loadFailed: 'Failed to load pre-aggregation settings',
      saveFailed: 'Failed to save pre-aggregation settings',
      backfill: 'Manual backfill',
      backfillDays: 'Recent days',
      backfillRequiresUsage:
        'Enable and save usage aggregation before backfilling historical usage.',
      backfillUnavailable: 'Manual backfill of historical usage is disabled for this deployment.',
      backfillDaysHint:
        'Rebuild usage summaries in the background for up to the last {maxDays} days.',
      startBackfill: 'Start backfill',
      backfillAccepted: 'Backfill job accepted',
      backfillFailed: 'Failed to start backfill',
      phases: {
        idle: 'Idle',
        live: 'Live aggregation',
        backfill: 'Historical backfill',
        pending: 'Waiting for first run',
        disabled: 'Disabled',
        error: 'Error',
        unavailable: 'Unavailable',
      },
    },
    emailTabDisabledTitle: 'Email Verification Not Enabled',
    emailTabDisabledHint:
      'Enable email verification in the Security tab to configure SMTP settings.',
    usageRanking: {
      title: 'Usage Ranking',
      description: 'Control the user usage-ranking entry, sorting, and visible fields.',
      enabled: 'Enable Usage Ranking',
      enabledHint: 'When disabled, users cannot access the ranking from navigation or its API.',
      sortBy: 'Rank By',
      sortByHint:
        'Only positive values of the selected metric are ranked, and that metric is always shown.',
      limit: 'Ranking Count',
      limitHint: 'Show the top 1 to 100 users in each time range.',
      fields: 'Visible Fields',
      fieldsHint: 'Hidden fields are also omitted from the user API response.',
      totalTokens: 'Total Tokens',
      totalTokensHint:
        'Show total tokens per user. Turning this off also hides input, output and cache details in the ranking API.',
      requests: 'Requests',
      requestsHint: 'Show the request count attributed to each user in the selected period.',
      actualCost: 'Actual Cost',
      actualCostHint: "Show each user's actual spending for the selected period.",
      sortOptions: {
        totalTokens: 'Total Tokens',
        requests: 'Requests',
        actualCost: 'Actual Cost',
      },
    },
    marketplaceMetrics: {
      title: 'Marketplace sample thresholds',
      description:
        'Dashed lines mark periods with limited data across all groups. These periods still count toward the average. Set either minimum to 0 to disable that check.',
      minSamples: 'Minimum samples',
      minSamplesHint:
        'TTFT, output speed and duration each use their own valid samples. Cache hit rate uses the request count.',
      minInputTokens: 'Minimum input tokens',
      minInputTokensHint:
        'For cache hit rate only. Input includes uncached tokens, cache writes and cache reads. Falling below either minimum flags the period.',
      invalidThreshold: 'Marketplace sample thresholds must be whole numbers from 0 to {max}.',
    },
    marketplaceAvailability: {
      title: 'Marketplace Availability',
      description:
        'Adjust the public marketplace availability bar window and bucket size. Saved changes apply on the next marketplace refresh.',
      windowDays: 'Window (days)',
      windowDaysHint: 'Range {min}-{max} days. Default is 7 days.',
      bucketMinutes: 'Bucket size (minutes)',
      bucketMinutesHint: 'Range {min}-{max} minutes. Default is 120 minutes.',
      bucketLimitHint:
        'If the window and bucket size would produce more than 720 bars, the backend widens the bucket size automatically.',
    },
    features: {
      bstats: {
        title: 'bStats',
        description:
          'Send basic runtime information to bStats to help understand TokenRouter adoption and version distribution and guide future improvements. Enabled by default; you can turn it off at any time.',
        enabled: 'Enable bStats',
        dataHint:
          'Reports a random instance ID, operating system and version, architecture, CPU core count, and TokenRouter and Go versions. bStats derives the country from the reporting connection. No accounts, API keys, prompts, requests, usage, or payment data are sent.',
        viewStatistics: 'View public statistics',
        logErrors: 'Log reporting errors',
        logErrorsHint: 'Write failed reporting attempts to the server log. Disabled by default.',
        logSentData: 'Log submitted data',
        logSentDataHint:
          'Write the submitted JSON to the server log, including the persistent instance UUID. Disabled by default.',
        logResponse: 'Log bStats responses',
        logResponseHint:
          'Write successful bStats response content to the server log. Disabled by default.',
      },
      team: {
        title: 'Team Features',
        description: 'Control whether team pages are available to users and administrators.',
        enabled: 'Enable Team Features',
        enabledHint: 'When off, related page entries are hidden and direct URL access is blocked.',
      },
      creative: {
        title: 'Creative Studio',
        description: 'Control whether the user-facing Creative Studio page is available.',
        enabled: 'Enable Creative Studio',
        enabledHint:
          'When off, the studio entry is hidden, the model list is empty, and run creation is blocked.',
        workerCount: 'Worker count',
        workerCountHint:
          'Controls how many Creative Studio tasks can run at once. Default: 128; changes apply immediately.',
        workerCountInvalid: 'Worker count must be a positive integer.',
        workerUsage: 'Current usage',
        modelSettings: {
          title: 'Image Models and Capabilities',
          description:
            'Only selected models in the selected groups can be used by Creative Studio. An empty list disables all image models.',
          add: 'Add model',
          remove: 'Remove model',
          modelColumn: 'Model',
          operationsColumn: 'Capabilities',
          selectModel: 'Select group and model',
          loading: 'Loading available models...',
          loadError: 'Could not load model candidates; the current configuration is preserved.',
          empty: 'No models configured. Creative Studio cannot use image models.',
          unavailable: 'Currently unavailable',
          unavailableHint:
            'This model is not currently in the candidate list. The configuration is preserved and will apply when it returns.',
          validationError:
            'Keep at least one capability for every model and do not select the same group and model twice.',
          operations: {
            generate: 'Text to image',
            edit: 'Image to image',
            inpaint: 'Inpainting',
          },
        },
      },
      riskControl: {
        title: 'Risk Control',
        description:
          'Enable the content moderation menu and gateway audit entry point. Disabled by default.',
        configureLink: 'Configure content moderation in Risk Control',
        enabled: 'Enable Risk Control',
        enabledHint:
          'When off, the admin sidebar entry is hidden and gateway moderation is skipped.',
        cyberSessionBlockEnabled: 'Cyber Session Block',
        cyberSessionBlockEnabledHint:
          'Applies only to groups included in the risk control scope. After upstream returns cyber_policy, temporarily reject later requests in the same explicit session_id / conversation_id / prompt_cache_key.',
        cyberSessionBlockTTLSeconds: 'Block Duration (seconds)',
        cyberSessionBlockTTLSecondsHint:
          'Default is 3600 seconds. When disabled, only audit and usage records are written.',
      },
      affiliate: {
        title: 'Affiliate Rebates',
        description: 'Inviters earn rebates based on the {unitName} their invitees purchase.',
        enabled: 'Enable Affiliate Rebates',
        enabledHint:
          'When off, affiliate menus are hidden, signup ignores invite codes, and new recharges generate no rebate.',
        adminRechargeRebate: 'Rebate Admin Deposits',
        adminRechargeRebateHint:
          'When enabled, balance added through User Management > Deposit generates affiliate rebates. Setting a balance or withdrawing funds does not.',
        rebateRate: 'Global Rebate Rate',
        rebateRateHint:
          'Percentage of the {unitName} purchased, from 0 to 100. A purchase of 1,000 {unitName} at 20% earns a rebate of 200 {unitName}.',
        freezeHours: 'Rebate Freeze Period (hours)',
        freezeHoursDesc: 'New rebates cannot be transferred during this period. 0 = no freeze.',
        durationDays: 'Rebate Duration (days)',
        durationDaysDesc:
          'Recharges count for rebates within this many days after invitee signup. 0 = permanent.',
        perInviteeCap: 'Per-Invitee Rebate Cap ({unitName})',
        perInviteeCapDesc: 'Maximum rebate in {unitName} generated by one invitee. 0 = no limit.',
      },
    },
    registration: {
      title: 'Registration Settings',
      description: 'Control user registration and verification',
      enableRegistration: 'Enable Registration',
      enableRegistrationHint: 'Allow new users to register',
      emailVerification: 'Email Verification',
      emailVerificationHint: 'Require email verification for new registrations',
      emailSuffixWhitelist: 'Email Domain Whitelist',
      emailSuffixWhitelistHint:
        "Only email addresses from the specified domains can register; leave empty for no restriction (for example, {'@'}qq.com, {'@'}gmail.com, *.edu.cn)",
      emailSuffixWhitelistPlaceholder: "{'@'}example.com, *.edu.cn",
      emailSuffixWhitelistInputHint:
        'Leave empty for no restriction. Use *.edu.cn to match edu.cn and its subdomains.',
      emailDomainQuota: 'Non-allowlist Domain Quota',
      emailDomainQuotaHint:
        'When enabled and the allowlist is not empty, every other registrable domain can register one account. When disabled, non-allowlist domains are rejected. Has no effect while the allowlist is empty.',
      emailNormalization: 'Email Normalization',
      emailNormalizationHint:
        'When enabled, registration or email updates strip +tags for all domains, treat Gmail/Googlemail dot variants and trailing domain dots as the same inbox, and compare against all registered accounts. Existing stored emails are unchanged.',
      userEmailChange: 'Allow Users to Change Email',
      userEmailChangeHint:
        'Allow users with a bound email to replace their primary email using a verification code and current password. First-time email binding remains available when disabled.',
      promoCode: 'Promo Code',
      promoCodeHint: 'Allow users to use promo codes during registration',
      invitationCode: 'Invitation Code Registration',
      invitationCodeHint: 'When enabled, users must enter a valid invitation code to register',
      passwordReset: 'Password Reset',
      passwordResetHint: 'Allow users to reset their password via email',
      frontendUrl: 'Frontend URL',
      frontendUrlPlaceholder: 'https://example.com',
      frontendUrlHint:
        'Used for email links and MCP OAuth, for example https://example.com. Changing the site origin requires connected MCP applications to reconnect.',
      totp: 'Two-Factor Authentication (2FA)',
      totpHint: 'Allow users to use authenticator apps like Google Authenticator',
      totpKeyNotConfigured:
        'Configure security.secret_encryption_key in config.yaml first. Generate a key with: openssl rand -hex 32',
    },
    security: {
      stepUp: 'Step-up 2FA for Sensitive Operations',
      stepUpHint:
        'When enabled, sensitive operations (provider/proxy export, backup creation and download, S3 config changes, promoting admins) require a recent TOTP verification (valid for 15 minutes). Your own provider must have 2FA enabled before turning this on; turning it off also requires step-up verification.',
      stepUpEnableRequiresTotp:
        'Enable 2FA (TOTP) for your own account in Profile before turning on step-up verification.',
      sessionBinding: 'Session IP/UA Binding',
      sessionBindingHint:
        'Bind login sessions to the client IP and User-Agent. Any change immediately invalidates the session and forces re-login, raising the bar for stolen-credential reuse.',
      auditRetention: 'Audit Log Retention (days)',
      auditRetentionHint:
        'Audit logs older than this are cleaned up automatically. Set to 0 to keep them forever (manual clear only).',
    },
    panelRateLimit: {
      title: 'Panel API Rate Limiting',
      description:
        'Throttle panel API requests to keep high-frequency polling (usage stats, dashboard queries) from overwhelming the database',
      proxySafeNote:
        'Authenticated endpoints are counted per user account, independent of the source IP — reverse proxies and shared NAT egress are never falsely blocked. Public endpoints are counted per real client IP, and loopback/private addresses (internal proxy hops) are skipped automatically.',
      enabled: 'Enable panel rate limiting',
      enabledHint:
        'Limits authenticated panel endpoints per user. Requests over the threshold get HTTP 429 and recover automatically when the window resets.',
      userRpm: 'Requests per user',
      userRpmHint:
        'Total panel API requests allowed per user per minute. Normal UI usage stays far below this. 0 = unlimited.',
      heavyRpm: 'Heavy queries per user',
      heavyRpmHint:
        'Usage/dashboard aggregation queries allowed per user per minute (these are the most expensive for the database). 0 = unlimited.',
      publicIpRpm: 'Public endpoints per IP',
      publicIpRpmHint:
        'Requests per minute allowed per real client IP for unauthenticated endpoints (e.g. public site settings). 0 = unlimited.',
      perMinute: 'req/min',
      exemptAdmin: 'Exempt administrators',
      exemptAdminHint:
        'When enabled, admin accounts bypass panel rate limits so bulk operations are never throttled.',
      saveFailed: 'Failed to save panel rate limit settings',
    },
    turnstile: {
      title: 'Cloudflare Turnstile',
      description: 'Bot protection for login and registration',
      enableTurnstile: 'Enable Turnstile',
      enableTurnstileHint: 'Require Cloudflare Turnstile verification',
      siteKey: 'Site Key',
      secretKey: 'Secret Key',
      siteKeyHint: 'Get this from your Cloudflare Dashboard',
      cloudflareDashboard: 'Cloudflare Dashboard',
      secretKeyHint: 'Server-side verification key (keep this secret)',
      secretKeyConfiguredHint: 'Secret key configured. Leave empty to keep the current value.',
    },
    captcha: {
      title: 'CAPTCHA',
      description: 'Bot protection for login and registration',
      enable: 'Enable CAPTCHA',
      enableHint: 'Require human verification on login, registration and related flows',
      provider: 'Provider',
      providerHint:
        'Only one service can be active at a time. Configure the matching credentials when switching.',
      providerTurnstile: 'Cloudflare Turnstile',
      providerTencent: 'Tencent Captcha',
      providerAliyun: 'Aliyun Captcha 2.0',
    },
    tencentCaptcha: {
      title: 'Tencent Captcha',
      description:
        'Slider captcha protection for login, registration, and third-party account creation',
      enable: 'Enable Tencent Captcha',
      enableHint: 'Use Tencent slider captcha in every existing Turnstile flow',
      keepExisting: 'Leave empty to keep current value',
      configured: 'Configured. Leave empty to keep it.',
      required: 'Required before enabling.',
      mutualExclusion:
        'Tencent Captcha, Cloudflare Turnstile and Aliyun Captcha are mutually exclusive. Enabling one disables the others.',
      region: 'Service site',
      regionCn: 'Chinese mainland',
      regionIntl: 'International',
      regionHint:
        'Selects the SDK script and the server-side verification endpoint. It must match the site that issued your CaptchaAppId; international apps are created in the tencentcloud.com console.',
      appCredentialsTitle: 'Captcha application credentials',
      appCredentialsHint:
        'Get CaptchaAppId and AppSecretKey from Verification Management in the Captcha console.',
      cloudCredentialsTitle: 'Cloud API credentials',
      cloudCredentialsHint:
        'SecretId and SecretKey authorize server-side DescribeCaptchaResult requests.',
      appId: 'CaptchaAppId',
      appIdHint: 'Enter the numeric ID of the CAPTCHA app that issued the AppSecretKey.',
      appSecretKey: 'AppSecretKey',
      cloudSecretId: 'Tencent Cloud SecretId',
      cloudSecretKey: 'Tencent Cloud SecretKey',
      camPermissionHint:
        'Create a CAM sub-user with QcloudCaptchaFullAccess instead of using permanent root-account credentials.',
      aidEncryptedHint:
        'aidEncrypted is not supported yet. Keep CaptchaAppId mandatory verification disabled in the Captcha console.',
      openCaptchaConsole: 'Open Captcha console',
      createCloudKeys: 'Create SecretId / SecretKey',
      openWebDocs: 'View Web integration guide',
    },
    aliyunCaptcha: {
      accessKeyId: 'AccessKey ID',
      accessKeyIdHint:
        'Alibaba Cloud AccessKey ID used for server-side verification; a captcha-only RAM user is recommended',
      accessKeySecret: 'AccessKey Secret',
      accessKeySecretHint: 'Server-side verification secret (keep this secret)',
      accessKeySecretConfiguredHint: 'Secret configured. Leave empty to keep the current value.',
      sceneId: 'Scene ID',
      sceneIdHint:
        'Create a verification scene in the Alibaba Cloud Captcha console; the captcha type (invisible/slider/puzzle) is configured per scene there',
      prefix: 'Prefix',
      prefixHint: 'Found in the instance information on the console overview page',
      region: 'Region',
      regionCn: 'Mainland China',
      regionSgp: 'Singapore',
      regionHint:
        'Determines the frontend script region and the server endpoint; must match your captcha instance region',
    },
    apiKeyAcl: {
      title: 'API Key IP Access Control',
      description:
        'Choose which client IP is used by API Key allowlists/denylists, admin audit logs, and session IP/UA binding',
      trustForwardedIp: 'Trust forwarded client IP',
      trustForwardedIpHint:
        'Enabled by default for upgrade compatibility. When enabled, raw CF-Connecting-IP, X-Real-IP, or X-Forwarded-For values take over server.client_ip.trusted_proxies for client-IP resolution. Disable it to enforce the Gin trusted-proxy chain configured by server.client_ip.trusted_proxies. Only enable takeover mode when the origin cannot be reached directly. Changing this switch changes existing session IP fingerprints.',
      forwardedClientIpHeaders: 'Custom client-IP headers',
      forwardedClientIpHeadersHint:
        'Add CDN or proxy header names to check before the built-in headers.',
      forwardedClientIpHeadersPlaceholder: 'X-Client-IP',
      forwardedClientIpHeadersRiskHint:
        'These raw headers can be spoofed when the origin is reachable directly. Restrict origin access before trusting them.',
      forwardedClientIpHeaderInvalid: 'Enter a valid HTTP header name.',
      forwardedClientIpHeadersLimit: 'At most {max} custom client-IP headers are allowed.',
      removeForwardedClientIpHeader: 'Remove {header}',
    },
    linuxdo: {
      title: 'LinuxDo Connect Login',
      description: 'Configure LinuxDo Connect OAuth for TokenRouter end-user login',
      enable: 'Enable LinuxDo Login',
      enableHint: 'Show LinuxDo login on the login/register pages',
      clientId: 'Client ID',
      clientIdPlaceholder: 'e.g., hprJ5pC3...',
      clientIdHint: 'Get this from Connect.Linux.Do',
      clientSecret: 'Client Secret',
      clientSecretPlaceholder: '********',
      clientSecretHint: 'Used by backend to exchange tokens (keep it secret)',
      clientSecretConfiguredPlaceholder: '********',
      clientSecretConfiguredHint: 'Secret configured. Leave empty to keep the current value.',
      redirectUrl: 'Redirect URL',
      redirectUrlPlaceholder: 'https://your-domain.com/api/v1/auth/oauth/linuxdo/callback',
      redirectUrlHint:
        'Must match the redirect URL configured in Connect.Linux.Do (must be an absolute http(s) URL)',
      quickSetCopy: 'Generate & Copy (current site)',
      redirectUrlSetAndCopied: 'Redirect URL generated and copied to clipboard',
    },
    dingtalk: {
      title: 'DingTalk Login',
      description: 'Configure DingTalk OAuth for TokenRouter end-user login',
      enable: 'Enable DingTalk Login (Internal Corporate App)',
      enableHint: 'Show DingTalk login on the login/register pages',
      clientId: 'Client ID (AppKey)',
      clientIdPlaceholder: 'e.g., dingxxxxxxxxxxxxxxxx',
      clientIdHint: 'Get this from the DingTalk Open Platform app details',
      clientSecret: 'Client Secret (AppSecret)',
      clientSecretPlaceholder: '********',
      clientSecretHint: 'Used by backend to exchange tokens (keep it secret)',
      clientSecretConfiguredPlaceholder: '********',
      clientSecretConfiguredHint: 'Secret configured. Leave empty to keep the current value.',
      redirectUrl: 'Redirect URL',
      redirectUrlPlaceholder: 'https://your-domain.com/api/v1/auth/oauth/dingtalk/callback',
      redirectUrlHint:
        'Must match the redirect URL configured in DingTalk Open Platform (must be an absolute http(s) URL)',
      corpPolicy: {
        label: 'Corp Restriction Policy',
        hint: 'Control which DingTalk accounts (orgs) are allowed to sign in',
        none: 'No restriction (all DingTalk accounts allowed)',
        internalOnly: 'Internal only (single corp)',
      },
      bypassRegistration: 'Enable DingTalk signup',
      bypassRegistrationHint:
        'Allow new users to register via DingTalk even when public registration is disabled.',
      syncDisplayName: 'Sync DingTalk display name',
      syncDisplayNameHint:
        'Overwrite username with the DingTalk staff name on each login (also stored in the dingtalk_name attribute).',
      syncCorpEmail: 'Sync corporate email',
      syncCorpEmailHint:
        'Write the DingTalk corporate email to the dingtalk_email attribute on each login (does not change the login email).',
      syncCorpEmailPermissionHint:
        'Requires the OAPI permission "Personal info incl. email (fieldEmail)" to be granted to the app on the DingTalk open platform, otherwise OAPI will not return the email field.',
      syncDept: 'Sync department',
      syncDeptHint:
        'Write the full DingTalk department path to the dingtalk_department attribute on each login (fetched live each time).',
      syncDeptPermissionHint:
        'Requires the OAPI "Department info read (qyapi_get_department_list)" permission to be granted to the app on the DingTalk open platform, otherwise the department path cannot be resolved.',
      syncDisplayNameTarget: 'Attribute key',
      syncDisplayNameTargetHint:
        'Defaults to dingtalk_name / DingTalk Name. Saving settings auto-creates the user attribute by the key and display name above (existing definition only has its display name synced).',
      syncCorpEmailTarget: 'Attribute key',
      syncCorpEmailTargetHint:
        'Defaults to dingtalk_email / DingTalk Corporate Email. Saving settings auto-creates the user attribute by the key and display name above (existing definition only has its display name synced).',
      syncDeptTarget: 'Attribute key',
      syncDeptTargetHint:
        'Defaults to dingtalk_department / DingTalk Department. Saving settings auto-creates the user attribute by the key and display name above (existing definition only has its display name synced).',
      syncAttrDisplayName: 'Display name',
    },
    oidc: {
      title: 'OIDC Login',
      description: 'Configure a standard OIDC provider (for example Keycloak)',
      enable: 'Enable OIDC Login',
      enableHint: 'Show OIDC login on the login/register pages',
      providerName: 'Provider Name',
      providerNameHint: 'Show this name on the sign-in button so users can identify the provider.',
      providerNamePlaceholder: 'for example Keycloak',
      clientId: 'Client ID',
      clientIdHint: 'Enter the client ID assigned to this site by the identity provider.',
      clientIdPlaceholder: 'OIDC client id',
      clientSecret: 'Client Secret',
      clientSecretPlaceholder: '********',
      clientSecretHint: 'Used by backend to exchange tokens (keep it secret)',
      clientSecretConfiguredPlaceholder: '********',
      clientSecretConfiguredHint: 'Secret configured. Leave empty to keep the current value.',
      issuerUrl: 'Issuer URL',
      issuerUrlHint: 'Enter the issuer URL that matches the iss claim in ID tokens.',
      issuerUrlPlaceholder: 'https://id.example.com/realms/main',
      discoveryUrl: 'Discovery URL',
      discoveryUrlHint:
        'The gateway reads provider metadata here. Leave blank to derive the address from the issuer URL.',
      discoveryUrlPlaceholder: 'Optional, leave empty to auto-derive from issuer',
      authorizeUrl: 'Authorize URL',
      authorizeUrlHint: 'Users sign in and grant access here. Leave blank for automatic discovery.',
      authorizeUrlPlaceholder: 'Optional, can be discovered automatically',
      tokenUrl: 'Token URL',
      tokenUrlHint:
        'The server exchanges the authorization code for tokens here. Leave blank for automatic discovery.',
      tokenUrlPlaceholder: 'Optional, can be discovered automatically',
      userinfoUrl: 'UserInfo URL',
      userinfoUrlHint: 'The server uses the access token to fetch the user profile here.',
      userinfoUrlPlaceholder: 'https://id.example.com/userinfo',
      jwksUrl: 'JWKS URL',
      jwksUrlHint:
        'Provide the public signing keys for ID token checks. Set this URL or make it available through discovery.',
      jwksUrlPlaceholder: 'https://id.example.com/.well-known/jwks.json',
      scopes: 'Scopes',
      scopesPlaceholder: 'openid email profile',
      scopesHint: 'Must include openid',
      redirectUrl: 'Backend Redirect URL',
      redirectUrlPlaceholder: 'https://your-domain.com/api/v1/auth/oauth/oidc/callback',
      redirectUrlHint: 'Must match the callback URL configured in the OIDC provider',
      quickSetCopy: 'Generate & Copy (current site)',
      redirectUrlSetAndCopied: 'Redirect URL generated and copied to clipboard',
      frontendRedirectUrl: 'Frontend Callback Path',
      frontendRedirectUrlPlaceholder: '/auth/oidc/callback',
      frontendRedirectUrlHint: 'Frontend route used after backend callback',
      tokenAuthMethod: 'Token Auth Method',
      tokenAuthMethodHint:
        'Match the authentication method registered for this client at the token endpoint.',
      clockSkewSeconds: 'Clock Skew (seconds)',
      clockSkewSecondsHint: 'Allow 0 to 600 seconds of clock drift when checking token timestamps.',
      allowedSigningAlgs: 'Allowed Signing Algs',
      allowedSigningAlgsHint:
        'Only accept ID tokens signed with these algorithms. Separate names with commas.',
      allowedSigningAlgsPlaceholder: 'RS256,ES256,PS256',
      usePkce: 'Use PKCE',
      usePkceHint:
        'Bind the authorization code to this sign-in attempt using S256. The identity provider must support PKCE.',
      validateIdToken: 'Validate ID Token',
      validateIdTokenHint:
        'Check the ID token signature, issuer, audience and expiry. Sign-in stops if validation fails.',
      requireEmailVerified: 'Require Email Verified',
      requireEmailVerifiedHint:
        'For sign-in with an unlinked OIDC identity, require the provider to confirm that the email is verified.',
      userinfoEmailPath: 'UserInfo Email Path',
      userinfoEmailPathHint:
        'Read email here first. Leave blank to check common fields such as email.',
      userinfoEmailPathPlaceholder: 'for example data.email',
      userinfoIdPath: 'UserInfo ID Path',
      userinfoIdPathHint: 'Choose a stable, unique user ID. Leave blank to check sub first.',
      userinfoIdPathPlaceholder: 'for example data.id',
      userinfoUsernamePath: 'UserInfo Username Path',
      userinfoUsernamePathHint:
        'Set the username field path. Leave blank to check preferred_username first.',
      userinfoUsernamePathPlaceholder: 'for example data.username',
    },
    defaults: {
      title: 'Default User Settings',
      description: 'Default values for new users',
      defaultBalance: 'Default Balance',
      defaultBalanceHint: 'Initial balance for new users',
      defaultConcurrency: 'Default Concurrency',
      defaultConcurrencyHint: 'Maximum concurrent requests for new users',
      defaultUserRpmLimit: 'Default User RPM Limit',
      defaultUserRpmLimitHint:
        'Default max requests per minute for new users; 0 = unlimited. Only applied at new user creation.',
      defaultUserApiKeyLimit: 'Default API Key Limit',
      defaultUserApiKeyLimitHint:
        'Default number of API keys new users can create; 0 = unlimited. Only applied at new user creation.',
      defaultUserApiKeyLimitInvalid:
        'Default API Key limit must be an integer from 0 to 2,147,483,647',
      defaultSubscriptions: 'Default Subscriptions',
      defaultSubscriptionsHint:
        'Auto-assign these subscriptions when a new user is created or registered',
      addDefaultSubscription: 'Add Default Subscription',
      defaultSubscriptionsEmpty: 'No default subscriptions configured.',
      defaultSubscriptionsDuplicate:
        'Duplicate subscription plan: {planId}. Each plan can only appear once.',
      subscriptionGroup: 'Subscription Plan',
      subscriptionValidityDays: 'Validity (days)',
    },
    balanceDisplay: {
      title: 'Balance Display',
      description:
        'Configure the internal balance unit name, symbol, and icon without changing external payment currencies.',
      unitName: 'Unit Name',
      unitNamePlaceholder: 'USD',
      unitNameHint: 'Displayed as the balance unit name, for example USD, Credits, or Points.',
      unitSymbol: 'Unit Symbol',
      unitSymbolPlaceholder: '$',
      unitSymbolHint: 'Displayed as the amount prefix, for example $, ¥, or C.',
      reasoningPointRmbUnitPrice: '{unitName} CNY Unit Price',
      reasoningPointRmbUnitPricePlaceholder: 'e.g. 1',
      reasoningPointRmbUnitPriceHint:
        'Used for marketplace discount display. The CNY value of 1 {unitName}.',
      usdExchangeRate: 'USD Exchange Rate',
      usdExchangeRatePlaceholder: 'e.g. 7.2',
      usdExchangeRateHint: 'Used for marketplace discount display. CNY per 1 USD.',
      iconSvg: 'Balance Icon SVG',
      iconHint: 'Upload a custom SVG icon. Leave empty to use the default icon.',
      uploadSvg: 'Upload SVG',
      removeSvg: 'Remove SVG',
      previewLabel: 'Preview',
      previewUnit: 'Balance Unit: {unitName}',
      previewHint:
        'This preview applies to internal balance, quota, and usage cost displays across the site.',
    },
    claudeCode: {
      title: 'Claude Code Settings',
      description: 'Control Claude Code client access requirements',
      minVersion: 'Minimum Version',
      minVersionPlaceholder: 'e.g. 2.1.63',
      minVersionHint:
        'Reject Claude Code clients below this version (semver format). Leave empty to disable version check.',
      maxVersion: 'Maximum Version',
      maxVersionPlaceholder: 'e.g. 2.5.0',
      maxVersionHint:
        'Reject Claude Code clients above this version (semver format). Leave empty to allow any version.',
    },
    scheduling: {
      title: 'Gateway Scheduling Settings',
      description: 'Control API Key scheduling behavior',
      providerSchedulingThresholdsTitle: 'Platform Provider Auto-Pause Thresholds',
      providerSchedulingThresholdsDescription:
        "When a provider's current native usage window (OpenAI Codex, Anthropic session, Grok request or token utilization, or Kimi, Zhipu, and MiniMax plan windows) reaches this percentage, it is temporarily removed from scheduling until the window resets. Use 100 to disable.",
      providerSchedulingThresholdsGlobalHint:
        'System-wide default for every provider on that platform. Individual providers can override this value in the provider editor.',
      providerSchedulingThresholdsDisabledHint:
        '100 disables platform auto-pause. Values 1-99 pause scheduling once utilization reaches that percentage.',
      providerSchedulingThresholdsRangeHint:
        'Integer 1-100 (percent) for the platforms listed above.',
      advancedTitle: 'General Advanced Scheduler',
      advancedDescription:
        'Advanced scheduling is enabled per group. It uses shared candidate scoring, Top-K weighted selection, and runtime error-rate and time-to-first-token feedback. Basic groups keep the existing scheduler.',
      priorityModeTitle: 'Priority mode',
      priorityModeHint:
        'Controls how providers with different numeric priorities share traffic. Tiered spillover uses the healthy tier with the lowest number first and opens the next tier only when that tier is out of concurrency, at 85% load, or degraded; it applies only when the priority weight is above 0. Linear weighted mixing samples all priority tiers together by weight. Groups without their own setting use this default.',
      stickyWeightedTitle: 'Sticky weighting',
      stickyWeightedDescription:
        'When enabled, previous-response and session affinity participate as score signals; when disabled, existing sticky-first behavior is preserved.',
      subscriptionPriorityTitle: 'Subscription priority',
      subscriptionPriorityDescription:
        'Providers with subscription capabilities receive a subscription-priority score; providers without that signal remain neutral.',
      stickyEscapeTitle: 'Sticky health escape',
      stickyEscapeDescription:
        'Allow another provider to handle a request when the bound provider exceeds the error rate or time to first token threshold.',
      stickyEscapeEnabled: 'Enable forced sticky switching',
      stickyEscapeEnabledHint:
        'High latency only redirects the current request. After a switch due to errors, a successful replacement provider takes over the session.',
      stickyEscapeTTFT: 'TTFT switch threshold (ms)',
      stickyEscapeTTFTHint:
        "When the bound provider's recent smoothed time to first token exceeds this many milliseconds, this request may pick another provider. Latency samples that have not been refreshed for a long time are ignored. Leave blank to use the config or default value.",
      stickyEscapeErrorRate: 'Error-rate switch threshold (0-1)',
      stickyEscapeErrorRateHint:
        "Switch when the bound provider's recent error rate, which decays while the provider is idle, is above this value. 0 switches on any error. With a threshold above 0 and up to 0.5, two consecutive failures also trigger a switch. Leave blank to use the config or default value.",
      ewmaTitle: 'EWMA feedback factors',
      ewmaDescription:
        'Control how strongly runtime error-rate and TTFT feedback respond to the latest sample; higher values react faster.',
      ewmaErrorRateAlpha: 'Error-rate EWMA factor',
      ewmaErrorRateAlphaHint:
        'Each request result enters the error rate with this weight: new = factor × latest result (1 for failure, 0 for success) + (1 - factor) × previous. Use a value above 0 and up to 1. Higher values react faster to recent failures; lower values give a smoother curve. Leave blank to use the config or default value.',
      ewmaTTFTAlpha: 'TTFT EWMA factor',
      ewmaTTFTAlphaHint:
        'Each time-to-first-token sample enters the smoothed latency with this weight, using the same formula as the error-rate factor. Use a value above 0 and up to 1; higher values follow latency changes faster. Leave blank to use the config or default value.',
      weightsTitle: 'Advanced scheduler weights',
      weightsDescription:
        'Blank values use config or built-in defaults. Non-blank settings take precedence and apply to every advanced group.',
      defaultPlaceholder: 'config/default: {value}',
      topKLabel: 'Top-K',
      topKHint: 'Sample by weight from the K highest-scoring candidates.',
      priorityWeight: 'Priority',
      priorityWeightHint: 'Favor providers with lower priority numbers.',
      loadWeight: 'Load',
      loadWeightHint: 'Favor providers using less of their concurrency.',
      queueWeight: 'Queue',
      queueWeightHint: 'Favor shorter request queues.',
      errorRateWeight: 'Error rate',
      errorRateWeightHint: 'Favor lower recent error rates.',
      ttftWeight: 'TTFT',
      ttftWeightHint: 'Favor providers with a shorter time to first token.',
      resetWeight: 'Reset window',
      resetWeightHint: 'Favor providers whose quota resets sooner.',
      quotaHeadroomWeight: 'Quota headroom',
      quotaHeadroomWeightHint: 'Favor providers with more quota remaining.',
      previousResponseWeight: 'Previous response sticky',
      previousResponseWeightHint:
        'With sticky weighting, boost the provider that handled the previous response.',
      sessionStickyWeight: 'Session sticky',
      sessionStickyWeightHint: 'With sticky weighting, boost the provider bound to this session.',
      advancedHelp: {
        trigger: 'View advanced scheduler scoring and selection',
        title: 'How advanced scheduling works',
        summary:
          'Requests pass hard filters first, then the remaining provider candidates are scored; the highest scoring candidates enter the Top-K pool.',
        formula: 'Score = normalized signals × weights + optional affinity bonuses',
        hardFilterTitle: 'Hard filters:',
        hardFilter:
          'Exclude providers that fail the group, model and capability, provider-status, rate-limit, proxy, or concurrency-slot constraints.',
        scoreTitle: 'Score candidates:',
        score:
          'Priority, lower load, shorter queue, lower error rate, lower time to first token, reset window, and quota headroom are weighted together; unavailable optional signals stay neutral.',
        feedbackTitle: 'Use runtime feedback:',
        feedback:
          'Request outcomes and time to first token update smoothed provider performance, allowing later requests to avoid providers that recently perform poorly.',
        selectionTitle: 'Select from Top-K:',
        selection:
          'Keep the highest scoring Top-K candidates, then select by score weight to avoid long-term concentration on one provider. Sticky weighting gives the previous-response and session providers extra preference.',
        boundary:
          'Every attempt rechecks hard constraints. A group fallback schedules again for its target group, and a provider is never switched after a response stream has started.',
      },
    },
    openaiScheduling: {
      title: 'OpenAI Scheduling Settings',
      description: 'Control automatic quota pausing for OpenAI providers',
    },
    ollamaCloudUsage: {
      title: 'Ollama Cloud Usage Refresh',
      description:
        'Refresh official Ollama settings-page usage driven by model requests for individually opted-in providers. Disabled by default. Idle providers are not polled.',
      enabled: 'Enable global automatic refresh',
      enabledHint:
        'Only providers with a stored browser session and their own automatic refresh switch enabled are refreshed, and only after subsequent model requests. Manual refresh remains available.',
      intervalMinutes: 'Max wait while requests continue (minutes)',
      intervalHint:
        'Range: 15–1440 minutes. When continuous requests keep sliding the debounce, force a refresh after this wait.',
      debounceMinutes: 'Quiet period after last request (minutes)',
      debounceHint:
        'Range: 1–60 minutes. Refresh after the latest model request has been quiet for this long.',
      saveFailed: 'Failed to save Ollama Cloud usage refresh settings',
    },
    gatewayForwarding: {
      anthropicTitle: 'Anthropic Request Forwarding',
      anthropicDescription:
        'Control identity, prompt, and cache handling for Anthropic OAuth and Setup Token requests',
      openaiTitle: 'OpenAI / Codex Request Forwarding',
      openaiDescription: 'Control OpenAI Codex upstream identity and client access compatibility',
      grokTitle: 'Grok Request Forwarding',
      grokDescription: 'Control the default Grok model, cross-client mapping, and upstream region',
      antigravityTitle: 'Antigravity Request Forwarding',
      antigravityDescription: 'Control the client identity used for Antigravity upstream requests',
      grokDefaultTextModel: 'Default Grok text model',
      grokDefaultTextModelHint:
        'Used only when a Grok endpoint allows an omitted model. Explicit model IDs are forwarded unchanged.',
      grokDefaultBaseURLMode: 'Default Grok upstream',
      grokDefaultBaseURLModeHint:
        'Used when a Grok provider has no explicit base URL. Media and voice endpoints continue to use their official API hosts.',
      grokBaseURLModeCLI: 'CLI chat proxy',
      grokBaseURLModeAPI: 'Public API',
      grokBaseURLModeUSEast1: 'Regional API (us-east-1)',
      grokBaseURLModeUSWest2: 'Regional API (us-west-2)',
      grokBaseURLModeEUWest1: 'Regional API (eu-west-1)',
      ttftMode: 'First output / first event metric',
      ttftModeFirstEvent: 'First upstream event',
      ttftModeFirstOutput: 'First useful output',
      ttftModeHint:
        'Applies to all text streaming platforms and protocols, measured from the upstream attempt start. Changes affect new requests. TPS is independent of this setting and measures average output speed from the upstream call start to its last useful content.',
      fingerprintUnification: 'Fingerprint Unification',
      fingerprintUnificationHint:
        "Unify X-Stainless-* headers across users sharing the same OAuth provider. Disabling passes through each client's original headers.",
      metadataPassthrough: 'Metadata Passthrough',
      metadataPassthroughHint:
        "Pass through client's original metadata.user_id without rewriting. May improve upstream cache hit rates.",
      claudeOAuthSystemPromptInjection: 'Claude OAuth System Injection',
      claudeOAuthSystemPromptInjectionHint:
        'Inject Claude Code system blocks when non-Claude-Code clients use Claude OAuth. When disabled, the client system is preserved.',
      claudeOAuthSystemPrompt: 'Expansion System Prompt',
      claudeOAuthSystemPromptPlaceholder:
        'Leave empty to use the built-in Claude Code expansion prompt',
      claudeOAuthSystemPromptHint:
        "Reference it from blocks JSON with {'{'}claude_code_expansion_prompt{'}'}.",
      claudeOAuthSystemPromptBlocks: 'System Blocks JSON',
      claudeOAuthSystemPromptBlocksPlaceholder: `{'{"blocks":[{"type":"text","text":"{billing_header}"},{"type":"text","text":"{claude_code_system_prompt}"},{"type":"text","text":"{claude_code_expansion_prompt}","cache_control":true}]}'}`,
      claudeOAuthSystemPromptBlocksHint:
        "Supports {'{'}billing_header{'}'}, {'{'}cc_version{'}'}, {'{'}fp{'}'}, {'{'}claude_code_system_prompt{'}'}, and {'{'}claude_code_expansion_prompt{'}'}; leave empty for the built-in three blocks.",
      clientDatelineNormalization: 'Client Dateline Normalization',
      clientDatelineNormalizationHint:
        'Default on. Rewrites the "Today\'s date is …" sentence in Anthropic OAuth/Setup Token requests back to a canonical ASCII apostrophe and hyphen date format, erasing steganographic fingerprint bits some clients inject when they detect a non-official base URL. Applies to system prompts and <system-reminder> blocks only; API-Key providers are unaffected.',
      antigravityUserAgentVersion: 'Antigravity UA Version',
      antigravityUserAgentVersionPlaceholder: '2.33.0',
      antigravityUserAgentVersionHint:
        'Leave empty to use ANTIGRAVITY_USER_AGENT_VERSION or the built-in default 2.33.0; when set, the admin setting takes precedence.',
      openaiCodexUserAgent: 'OpenAI Codex UA',
      openaiCodexUserAgentPlaceholder: 'Leave blank to inherit the built-in Codex identity',
      openaiCodexUserAgentHint:
        'Used to bypass Cloudflare browser-UA challenges on the OpenAI upstream. Only applies when the client User-Agent is detected as a browser (Mozilla/...). Leave empty to use the built-in codex-tui default.',
      openaiAllowClaudeCodeCodexPlugin: 'Allow using the Codex plugin in Claude Code',
      openaiAllowClaudeCodeCodexPluginDesc:
        "Global switch; only affects OpenAI OAuth providers that have 'Codex official clients only' enabled. When on, all such providers additionally allow requests from the Claude Code Codex plugin (exact match on originator=Claude Code) without per-provider config; upstream requests remain pass-through.",
    },
    userPromptReplacement: {
      title: 'User Prompt Replacement',
      description:
        'Globally match user message text in supported gateway requests with regex and replace it with a static value or a timezone-derived dynamic value. This includes OpenAI Responses WebSocket requests.',
      addRule: 'Add Rule',
      resetDefault: 'Restore Defaults',
      empty: 'No replacement rules configured',
      namePlaceholder: 'Rule name',
      pattern: 'Search Regex',
      patternHint:
        'Match user messages with a Go regular expression. Use parentheses to capture the text to replace.',
      patternPlaceholder:
        '(?s)(<environment_context\\b[^>]*>.*?<timezone>)([^<]*)(</timezone>.*?</environment_context>)',
      targetGroup: 'Target Group',
      targetGroupHint: 'Use 0 for the entire match or 1 and above for a capture group.',
      replacementType: 'Replacement Type',
      replacementTypeHint: 'Insert fixed text or a value based on the target time zone.',
      typeStatic: 'Static Text',
      typeTimezoneName: 'Timezone Name',
      typeCurrentTime: 'Current Time',
      staticText: 'Static Text',
      staticTextHint: 'Insert the text literally. Leave blank to remove the selected text.',
      staticTextPlaceholder: 'Replacement text',
      timezone: 'Target Timezone',
      timezoneHint: 'Enter an IANA time zone such as Asia/Shanghai.',
      useTimezone: 'Use timezone',
      timeFormat: 'Time Format',
      timeFormatHint: 'Use a Go time layout such as 2006-01-02 15:04:05.',
    },
    webSearchEmulation: {
      title: 'Web Search Emulation',
      description:
        "Inject web search capability for Anthropic API Key providers that don't natively support it",
      enabled: 'Enable Web Search Emulation',
      enabledHint:
        'Global switch. When disabled, web search emulation is inactive for all channels and providers.',
      providers: 'Search Providers',
      addProvider: 'Add Provider',
      providerType: 'Provider Type',
      apiKey: 'API Key',
      apiKeyHint: 'Use a key issued by this search service. Leave blank to keep the saved key.',
      apiKeyPlaceholder: 'Enter API Key',
      apiKeyConfigured: 'Configured',
      showApiKey: 'Show',
      hideApiKey: 'Hide',
      copyApiKey: 'Copy',
      copied: 'Copied',
      quotaLimit: 'Quota Limit',
      quotaLimitHint: 'Leave empty for unlimited; must be > 0 if set',
      quotaLimitMustBePositive: 'Quota limit must be greater than 0',
      subscribedAt: 'Subscribed At',
      subscribedAtHint: 'Quota resets monthly from this date; leave empty to disable auto-reset',
      quotaUsage: 'Usage',
      resetUsage: 'Reset',
      resetUsageConfirm: 'Reset usage counter for this provider?',
      resetUsageSuccess: 'Usage counter reset',
      proxy: 'Proxy',
      proxyHint: 'Search requests use this proxy only when the upstream provider has no proxy.',
      removeProvider: 'Remove',
      noProviders: 'No search providers configured',
      test: 'Test',
      testDefaultQuery: 'Major world events this year',
      testing: 'Searching...',
      testResultTitle: 'Search Results',
      testResultProvider: 'Provider',
      testNoResults: 'No results found',
    },
    site: {
      socialSharing: 'Social sharing',
      socialSharingHint:
        'Use this title, description, and cover for Twitter Card and Open Graph previews.',
      shareTitleHint:
        'Leave blank to use the homepage title, or the site name when no title is set.',
      shareDescriptionHint: 'Leave blank to use the site subtitle.',
      shareCover: 'Share cover',
      shareCoverHint:
        'PNG, JPEG, or WebP, up to 2 MiB and 4096 × 4096 pixels. Suggested size: 1200 × 630. Published when you save settings. Social platforms may cache earlier previews.',

      title: 'Site Settings',
      description: 'Customize site branding',
      backendMode: 'Backend Mode',
      backendModeDescription:
        'Disables user registration, public site, and self-service features. Only admin can log in and manage the platform.',
      siteName: 'Site Name',
      siteNamePlaceholder: 'TokenRouter',
      siteNameHint: 'Displayed in emails and page titles',
      siteTitleHint: 'Use this as the main heading on the built-in homepage.',
      siteSubtitle: 'Site Subtitle',
      siteSubtitlePlaceholder: 'Subscription to API Conversion Platform',
      siteSubtitleHint:
        'Shown under the main heading on the built-in homepage and on the sign-in and registration pages.',
      siteCopyTitle: 'Site Copy',
      defaultLanguageHint:
        'Use this language when neither the user nor the browser has a language preference.',
      siteCopyDescription: 'Configure localized site name, site title, and site subtitle.',
      siteNameZh: 'Site Name (Chinese)',
      siteNameZhPlaceholder: 'TokenRouter',
      siteNameEn: 'Site Name (English)',
      siteNameEnPlaceholder: 'TokenRouter',
      siteTitleZh: 'Site Title (Chinese)',
      siteTitleZhPlaceholder: '统一的大模型接口',
      siteTitleEn: 'Site Title (English)',
      siteTitleEnPlaceholder: 'The unified interface for AI models',
      siteSubtitleZh: 'Site Subtitle (Chinese)',
      siteSubtitleZhPlaceholder:
        '无需管理多个模型订阅，一站式接入 Claude、GPT、Gemini 等主流 AI 服务',
      siteSubtitleEn: 'Site Subtitle (English)',
      siteSubtitleEnPlaceholder:
        'No need to manage multiple subscriptions. Access Claude, GPT, Gemini and more with a single API key',
      tablePreferencesTitle: 'Global Table Preferences',
      tablePreferencesDescription:
        'Configure default pagination behavior for shared table components',
      tableDefaultPageSize: 'Default Rows Per Page',
      tableDefaultPageSizeHint: 'Must be an integer between 5 and 1000',
      tablePageSizeOptions: 'Rows Per Page Options',
      tablePageSizeOptionsPlaceholder: '10, 20, 50, 100',
      tablePageSizeOptionsHint:
        'Use commas to separate integers between 5 and 1000; values are deduplicated and sorted on save',
      usageRankingLimit: 'Usage Ranking Count',
      usageRankingLimitHint:
        'Controls how many users appear on the Usage Ranking page for the selected time range, from 1 to 100',
      tableDefaultPageSizeRangeError: 'Default rows per page must be between {min} and {max}',
      tablePageSizeOptionsFormatError:
        'Invalid options format. Enter comma-separated integers between {min} and {max}',
      usageRankingLimitRangeError: 'Usage ranking count must be between {min} and {max}',
      apiEndpoints: {
        invalidName: 'Enter a name of 1–50 characters for endpoint #{n}.',
        invalidDescription: 'The description for endpoint #{n} must be 200 characters or fewer.',
        invalidAddress:
          'Endpoint #{n} needs an HTTP(S) URL or site path up to 2048 bytes, without credentials, query parameters or fragments.',
        title: 'API Endpoints',
        description:
          'API Keys shows these endpoints in order. Users choose a route each time if there are several. An empty list stays hidden and client setup uses the current site.',
        itemLabel: 'Endpoint #{n}',
        name: 'Name',
        namePlaceholder: 'e.g., OpenAI Compatible',
        endpointUrl: 'Endpoint URL',
        endpointUrlHint: 'Enter an HTTP(S) URL or a path on the current site, such as /proxy/v1.',
        endpointUrlPlaceholder: 'https://api.example.com/v1',
        descriptionLabel: 'Description',
        descriptionPlaceholder: 'e.g., Supports OpenAI format requests',
        add: 'Add Endpoint',
      },
      contactInfo: 'Contact Info',
      contactInfoPlaceholder: 'e.g., QQ: 123456789',
      contactInfoHint:
        'Contact details shown in the header Contact Us menu and on the user dashboard.',
      docUrl: 'Documentation URL',
      docUrlPlaceholder: 'https://docs.example.com',
      docUrlHint: 'Link to your documentation site. Leave empty to hide the documentation link.',
      siteLogo: 'Site Logo',
      uploadImage: 'Upload Image',
      remove: 'Remove',
      logoHint: 'PNG, JPG, or SVG. Max 300KB. Recommended: 80x80px square image.',
      generateFavicon: 'Generate favicon',
      faviconPending: 'Save settings to publish this favicon.',
      faviconFailed:
        'Could not generate the favicon. The site will keep using the logo. Try uploading a local image.',
      logoSizeError: 'Image size exceeds 300KB limit ({size}KB)',
      logoTypeError: 'Please select an image file',
      logoReadError: 'Failed to read the image file',
      homeContent: 'Home Page Content',
      homeContentPlaceholder:
        'Enter custom content for the home page. Supports Markdown & HTML. If a URL is entered, it will be displayed as an iframe.',
      homeContentHint:
        'Customize the home page content. Supports Markdown/HTML. If you enter a URL (starting with http:// or https://), it will be used as an iframe src to embed an external page. When set, the default status information will no longer be displayed.',
      homeContentIframeWarning:
        'iframe mode note: Some websites have X-Frame-Options or CSP security policies that prevent embedding in iframes. If the page appears blank or shows an error, please verify the target website allows embedding, or consider using HTML mode to build your own content.',
      hideCcsImportButton: 'Hide CCS Import Button',
      hideCcsImportButtonHint:
        'When enabled, the "Import to CCS" button will be hidden on the API Keys page',
    },
    purchase: {
      title: 'Recharge / Subscription Page',
      description:
        'Show a "Recharge / Subscription" entry in the sidebar and open the configured URL in an iframe',
      enabled: 'Show Recharge / Subscription Entry',
      enabledHint: 'Show the entry when a recharge / subscription URL is configured',
      url: 'Recharge / Subscription URL',
      urlPlaceholder: 'https://example.com/purchase',
      urlHint: 'Must be an absolute http(s) URL',
      iframeWarning:
        'iframe note: Some websites block embedding via X-Frame-Options or CSP (frame-ancestors). If the page is blank, provide an "Open in new tab" alternative.',
      integrationDoc: 'Payment Integration Docs',
      integrationDocHint: 'Covers endpoint specs, idempotency semantics, and code samples',
    },
    customMenu: {
      title: 'Custom Menu Pages',
      description:
        'Add custom iframe pages to the sidebar navigation. Each page can be visible to regular users or administrators.',
      itemLabel: 'Menu Item #{n}',
      name: 'Menu Name',
      namePlaceholder: 'e.g. Help Center',
      url: 'Page URL',
      urlPlaceholder: 'https://example.com/page',
      iconSvg: 'SVG Icon',
      iconSvgHint: 'Upload an SVG to display next to the menu name in the sidebar.',
      iconSvgPlaceholder: '<svg>...</svg>',
      iconPreview: 'Icon Preview',
      uploadSvg: 'Upload SVG',
      removeSvg: 'Remove',
      visibility: 'Visible To',
      visibilityHint: 'Choose who can see this link in the sidebar.',
      visibilityUser: 'Regular Users',
      visibilityAdmin: 'Administrators',
      add: 'Add Menu Item',
      remove: 'Remove',
      moveUp: 'Move Up',
      moveDown: 'Move Down',
    },
    payment: {
      title: 'Payment Settings',
      description: 'Configure payment system options',
      configGuide: 'Configuration Guide',
      enabled: 'Enable Payment',
      enabledHint: 'Enable or disable the payment system',
      enabledPaymentTypes: 'Enabled Providers',
      enabledPaymentTypesHint: 'Disabling a provider will also disable its instances.',
      baseCurrency: 'Pricing Base Currency',
      baseCurrencyHint:
        '3-letter ISO currency code used for balance top-ups, global limits, and unlabeled plans (default CNY)',
      exchangeRatesTitle: 'Settlement Exchange Rates',
      exchangeRatesHint:
        'Rates use 1 foreign unit = X {baseCurrency}. Automatic mode checks Frankfurter daily reference rates every 6 hours. Cross-currency methods need a valid rate.',
      exchangeMode: '{currency} rate mode',
      exchangeManualLabel: 'Manual rate for {currency}',
      exchangeAuto: 'Automatic',
      exchangeManual: 'Manual',
      exchangeSync: 'Sync now',
      exchangeSyncing: 'Syncing…',
      exchangeSaveFirst:
        'Save your rate settings first. New automatic currencies will sync after saving.',
      exchangeLastSuccess: 'Last successful sync: {time}',
      exchangeQuoteDate: 'Quote date: {date}',
      exchangeFallback: 'Using the saved manual rate until the first successful sync.',
      exchangePending: 'Pending sync',
      exchangeRetained: 'Using the last valid rate.',
      exchangeUnavailable: 'Related cross-currency payments are unavailable.',
      exchangeStale: 'This quote is over 7 days old. Please check the rate.',
      exchangeSyncSuccess: 'Exchange rates synced',
      exchangeSyncPartial: 'Some rates could not be synced. Check the affected currencies.',
      exchangeConfigChanged: 'Exchange rate settings changed. Refresh the page.',
      exchangeErrors: {
        unavailable: 'Rate provider unavailable.',
        missing: 'No quote for this currency.',
        invalid: 'Invalid quote or date.',
        older: 'The quote predates the saved rate.',
      },
      exchangeRatesEmpty:
        'No foreign settlement rates configured. Same-currency gateways work directly; add a rate before enabling foreign-currency gateways.',
      addExchangeRate: 'Add Currency Rate',
      quickAddExchangeRate: 'Add {currency} Rate',
      missingProviderRatesNotice:
        'Configured {currencies} provider instances have no exchange rate yet. Those methods remain disabled at checkout until a rate is configured.',
      removeExchangeRate: 'Remove rate',
      exchangeRatePlaceholder: 'e.g. 7.25',
      exchangeRatePositiveRequired:
        'Enter a valid exchange rate greater than 0 for {currency}, or remove its row.',
      exchangeRateCurrencyInvalid:
        'Exchange rate currency must be a 3-letter ISO code different from base currency {baseCurrency}.',
      minAmount: 'Minimum Amount',
      minAmountHint:
        'Minimum amount per balance top-up before fees. Leave blank or enter 0 for no minimum.',
      maxAmount: 'Maximum Amount',
      maxAmountHint:
        'Maximum amount per balance top-up before fees. Leave blank or enter 0 for no maximum.',
      dailyLimit: 'Daily Limit',
      dailyLimitHint:
        "Limit each user's daily purchases. Resets at midnight UTC. Leave blank or enter 0 for no limit.",
      balanceRechargeMultiplier: 'Balance Recharge Multiplier',
      balanceRechargeMultiplierHint:
        'Multiplies the recharge principal in the pricing base currency to calculate credited {unitName}. Credited balance stays consistent across settlement currencies.',
      balanceRechargePreview: 'Example: recharging 1 {baseCurrency} credits {amount} {unitName}.',
      subscriptionUsdToCnyRate: 'Subscription USD to CNY Rate',
      subscriptionUsdToCnyRateHint:
        'CNY charged per 1 USD of plan price on CNY channels (e.g. 7.15). 0 or empty = disabled, plan price is charged as-is. When enabled, all plan prices must be set in USD',
      subscriptionUsdToCnyRateDisabled: 'Disabled (price charged as-is)',
      rechargeFeeRate: 'Global Default Fee Rate',
      rechargeFeeRateHint:
        'Default percentage used when a payment method has no separate fee setting, 0 means no fee',
      rechargeFeePreview: 'Preview: Recharge {base}, fee {fee}',
      methodFeesTitle: 'Payment Method Fees',
      methodFeesHint:
        'When separate settings are enabled, the method charges fixed fee plus fee rate in its settlement currency. Otherwise it uses the global default rate.',
      paymentMethod: 'Payment Method',
      fixedFee: 'Fixed Fee',
      feeRate: 'Fee Rate',
      methodFeeResult: 'Fee Preview',
      methodFeeFallback: 'Uses global default fee rate',
      methodFeePreview: 'Preview: fee {fee} on {base}, pay {amount}',
      orderTimeout: 'Order Timeout',
      orderTimeoutHint: 'In minutes, minimum 1',
      maxPendingOrders: 'Max Pending Orders',
      maxPendingOrdersHint:
        'Counts orders awaiting payment or still processing. Users who reach their limit cannot place new orders.',
      cancelRateLimit: 'Limit Cancel Rate',
      cancelRateLimitHint:
        'When enabled, users who reach the cancellation limit within the configured time window cannot place new orders.',
      cancelRateLimitEvery: 'Every',
      cancelRateLimitAllowMax: 'allow max',
      cancelRateLimitTimes: 'cancels',
      cancelRateLimitWindow: 'Window',
      cancelRateLimitUnit: 'Unit',
      cancelRateLimitMax: 'Max Cancels',
      cancelRateLimitUnitMinute: 'Minutes',
      cancelRateLimitUnitHour: 'Hours',
      cancelRateLimitUnitDay: 'Days',
      cancelRateLimitWindowMode: 'Window Mode',
      cancelRateLimitWindowModeRolling: 'Rolling',
      cancelRateLimitWindowModeFixed: 'Fixed',
      alipayForceQRCode: 'Force Alipay QR Code',
      alipayForceQRCodeHint:
        'When enabled, mobile Alipay users always see a QR code instead of being redirected to the mobile payment page',
      alipayMobilePrecreateDeepLink: 'Mobile Alipay Precreate Handoff',
      alipayMobilePrecreateDeepLinkHint:
        'Use official Alipay precreate on mobile, open the Alipay app, and show the dynamic QR only if handoff fails. This takes priority over Force Alipay QR Code',
      helpText: 'Help Text',
      helpImageUrl: 'Help Image URL',
      manageProviders: 'Manage Providers',
      balancePaymentDisabled: 'Disable Balance Recharge',
      noLimit: 'Empty = no limit',
      helpImage: 'Help Image',
      helpImageHint: 'Show this image in payment help. You can set one image per language.',
      helpImagePlaceholder: 'Upload or enter image URL',
      helpTextHint: 'Markdown is supported, including links, bold text, and lists.',
      helpTextPlaceholder: 'Enter help text...',
      providerEasypay: 'EasyPay',
      providerAlipay: 'Alipay (Direct)',
      providerWxpay: 'WeChat Pay (Direct)',
      providerStripe: 'Stripe',
      providerAirwallex: 'Airwallex',
      providerEPUSDT: 'EPUSDT / GMPay (EPay protocol)',
      providerInfini: 'Infini',
      field_epusdtApiBaseHint:
        'Enter the EPUSDT HTTPS base URL, such as https://pay.example.com. Uses the EPay submit.php flow with MD5 signatures and the merchant API key secret.',
      typeDisabled: 'type disabled',
      enableTypesFirst: 'Enable at least one payment type above first',
      easypayRedirect: 'Redirect',
      paymentMode: 'Payment Mode',
      modeRedirect: 'Redirect',
      modeQRCode: 'QR Code',
      modePopup: 'Popup',
      validationNameRequired: 'Provider name is required',
      validationTypesRequired: 'Please select at least one supported payment type',
      validationFieldRequired: '{field} is required',
      validationEasyPayCustomMethodRequired:
        'Each custom EasyPay method requires both a payment type and an upstream type',
      validationEasyPayCustomMethodTypeInvalid:
        'Custom EasyPay payment types may only contain lowercase letters, digits, underscores, and hyphens',
      validationEasyPayCustomMethodUpstreamTypeInvalid:
        'EasyPay upstream types may only contain lowercase letters, digits, underscores, and hyphens',
      validationEasyPayCustomMethodReserved:
        'Custom EasyPay payment types cannot use built-in alipay or wxpay',
      validationEasyPayCustomMethodPrefixReserved:
        'Custom EasyPay payment types cannot start with alipay or wxpay',
      validationEasyPayCustomMethodDuplicate: 'Custom EasyPay payment types must be unique',
      testConnection: 'Test Connection',
      testingConnection: 'Testing...',
      connectionTestSuccess: 'EasyPay connection test succeeded',
      infiniConnectionTestSuccess: 'Infini connection test succeeded',
      field_apiBase: 'API Base URL',
      field_notifyUrl: 'Notify URL',
      field_returnUrl: 'Return URL',
      callbackBaseUrl: 'Callback Base URL',
      field_privateKey: 'Private Key',
      field_publicKey: 'Public Key',
      field_mpAppId: 'MP App ID',
      field_mchId: 'Merchant ID',
      field_apiV3Key: 'API v3 Key',
      field_publicKeyId: 'Public Key ID',
      field_certSerial: 'Certificate Serial',
      field_h5AppName: 'H5 App Name',
      field_h5AppUrl: 'H5 App URL',
      wxpayConfigHint:
        'WeChat Pay usually only needs App ID. Fill MP App ID, H5 App Name, and H5 App URL only when your Official Account or H5 flow specifically requires them.',
      wxpayAdvancedOptions: 'WeChat Pay Advanced Options',
      field_secretKey: 'Secret Key',
      field_clientId: 'Client ID',
      field_apiKey: 'API Key',
      field_publishableKey: 'Publishable Key',
      field_webhookSecret: 'Webhook Secret',
      field_countryCode: 'Country/region code',
      field_currency: 'Payment currency',
      field_accountId: 'Airwallex Account ID',
      field_airwallexApiBaseHint:
        'Must match the API key environment: use https://api-demo.airwallex.com/api/v1 for sandbox/demo keys, and https://api.airwallex.com/api/v1 for production keys. Mixed environments return credentials_invalid / Access Denied.',
      field_paymentCurrencyHint:
        'Default is CNY. Stripe and Airwallex can choose HKD, USD, or another listed currency supported by the account; WeChat Pay, Alipay, and EasyPay remain CNY.',
      field_accountIdHint:
        'Leave this empty unless you use multiple accounts, an organization-level key, or connected-account payments. A single-account scoped API key uses the selected account by default.',
      field_cid: 'Channel ID',
      field_cidAlipay: 'Alipay Channel ID',
      field_cidWxpay: 'WeChat Channel ID',
      easypayCustomMethods: 'Custom EasyPay methods',
      easypayMerchantOrderNoCompatibility: 'Accept merchant order number at checkout',
      easypayMerchantOrderNoCompatibilityHint:
        'Enable only if the provider returns the merchant order number as the transaction number at checkout. The first payment confirmation uses the transaction number verified by an order lookup.',
      easypayCustomMethodsHint:
        'Add provider-specific methods supported by this EasyPay endpoint. The payment type is stored on TokenRouter orders; the upstream type is sent as EasyPay type.',
      addCustomMethod: 'Add method',
      customMethodType: 'Payment type',
      customMethodUpstreamType: 'Upstream type',
      customMethodDisplayName: 'Display name',
      customMethodDisplayNamePlaceholder: 'e.g. Credit card',
      stripeAutoCreateInvoice: 'Automatically generate invoices',
      stripeAutoCreateInvoiceHint:
        'Stripe creates an invoice after payment. Turn this off for all active Stripe instances to skip the billing form. Receipts remain available. Changes apply only to new orders.',
      stripeWebhookHint: 'Configure the following URL as a Webhook endpoint in Stripe Dashboard:',
      stripeWebhookApiVersionHint:
        'Set this Webhook endpoint API version to match the integrated Stripe SDK. Recommended: {version}. A mismatch can cause webhook parsing errors.',
      airwallexWebhookHint:
        'Configure the following URL as a Webhook endpoint in Airwallex. Select at least Payment Intent -> Succeeded (payment_intent.succeeded), preferably also Payment Intent -> Cancelled (payment_intent.cancelled). Use the account default or latest stable API version.',
      airwallexGuideSummary:
        'When creating an Airwallex scoped API key, select Read and Write for Payment Acceptance under account-level permissions.',
      airwallexGuideNote:
        'Do not grant unrelated permissions such as Spend, Payouts, Transfers, Funds Splits, or POS Terminals unless you explicitly need them. For webhooks, select at least payment_intent.succeeded, preferably also payment_intent.cancelled, and use the account default or latest stable API version.',
      field_keyId: 'Key ID',
      field_merchantAlias: 'Merchant Alias',
      field_payMethods: 'Allowed Checkout Channels',
      field_infiniApiBaseHint:
        'Match the API key environment: use https://openapi.infini.money for production and https://openapi-sandbox.infini.money for sandbox.',
      field_infiniKeyIdHint:
        'Enter the 32-character Base58 Key ID issued in the Infini developer console.',
      field_infiniPrivateKeyHint:
        'Paste the unencrypted Ed25519 PKCS#8 PEM private key (-----BEGIN PRIVATE KEY-----) paired with the public key uploaded to Infini.',
      field_infiniCurrencyHint:
        'Defaults to USD. Infini Acquiring v2 supports USD, EUR, GBP, CAD, SGD, AUD, HKD, JPY, and KRW (JPY and KRW use whole-unit amounts).',
      field_infiniMerchantAliasHint:
        'Merchant name shown on Infini Hosted Checkout. Leave empty to use your account default.',
      field_infiniPayMethodsHint:
        'Restrict which payment channels appear on checkout. Leave all unselected to inherit your Infini merchant console defaults.',
      infiniPayMethodCrypto: 'Crypto',
      infiniPayMethodCard: 'Card',
      infiniPayMethodBinancePay: 'Binance Pay',
      infiniPayMethodApplePay: 'Apple Pay',
      infiniPayMethodGooglePay: 'Google Pay',
      infiniAcceptLatePayment: 'Recover late payments after expiry',
      infiniAcceptLatePaymentHint:
        'When enabled, confirmed full payments that settle after local expiry (order.late_payment) still recover the order and grant entitlements. Disable this option if Automatic Refund for Abnormal Payments is turned on in the Infini merchant console.',
      infiniWebhookHint:
        'Configure the following URL as a Webhook endpoint in the Infini merchant console and subscribe to order.processing, order.completed, and order.late_payment:',
      infiniGuideSummary:
        'Calls Infini Acquiring v2 Hosted Checkout with Ed25519 PKCS#8 request signatures and verifies webhook deliveries with HMAC-SHA256.',
      infiniGuideNote:
        'Infini does not expose an automated refund API; issue refunds from the Infini merchant console when needed. Turn off late-payment recovery below if Automatic Refund for Abnormal Payments is enabled in Infini.',
      limitsTitle: 'Limits',
      limitSingleMin: 'Min per order',
      limitSingleMax: 'Max per order',
      limitDaily: 'Daily limit',
      limitsHint: 'All empty = use global config; partially filled = empty means no limit',
      limitsUseGlobal: 'Use global',
      limitsNoLimit: 'No limit',
      productNamePrefix: 'Product Name Prefix',
      productNamePrefixHint:
        'Add your site or brand name before the product name on payment orders.',
      productNameSuffix: 'Product Name Suffix',
      productNameSuffixHint: 'Append text such as a unit to the product name on payment orders.',
      preview: 'Preview',
      loadBalanceStrategy: 'Load Balance Strategy',
      loadBalanceStrategyHint:
        'Round Robin rotates among eligible provider instances. Least Daily Amount favors the instance with the lowest total order amount today.',
      strategyRoundRobin: 'Round Robin',
      strategyLeastAmount: 'Least Daily Amount',
      providerManagement: 'Provider Management',
      providerManagementDesc: 'Manage payment provider instances',
      createProvider: 'Add Provider',
      editProvider: 'Edit Provider',
      deleteProvider: 'Delete Provider',
      deleteProviderConfirm: 'Are you sure you want to delete this provider?',
      providerName: 'Provider Name',
      providerKey: 'Provider Type',
      selectProviderKey: 'Select Provider Type',
      providerConfig: 'Credentials',
      paymentGuideTrigger: 'View payment guide',
      guideOpenLabel: 'Enable: ',
      guideCallLabel: 'Call: ',
      guideFallbackLabel: 'Fallback: ',
      alipayGuideSummary:
        'Desktop prefers QR precreate and falls back to cashier; mobile prefers WAP checkout.',
      alipayGuideFaceToFaceTitle: 'Face-to-face / QR Payment',
      alipayGuideFaceToFaceOpen: 'Enable face-to-face or QR payment capability.',
      alipayGuideFaceToFaceCall:
        'Desktop orders call alipay.trade.precreate first and render the QR code directly.',
      alipayGuideFaceToFaceFallback:
        'If unavailable or failed, the flow falls back to website checkout automatically.',
      alipayGuidePagePayTitle: 'Website Payment',
      alipayGuidePagePayOpen: 'Enable website payment.',
      alipayGuidePagePayCall:
        'When face-to-face is unavailable on desktop, the flow calls alipay.trade.page.pay and still renders the returned link as a QR code.',
      alipayGuidePagePayFallback:
        'The cashier link stays available so users can reopen the checkout page manually.',
      alipayGuideWapTitle: 'WAP Payment',
      alipayGuideWapOpen: 'Enable mobile website payment.',
      alipayGuideWapCall:
        'Mobile orders call alipay.trade.wap.pay first and jump to Alipay checkout.',
      alipayGuideWapFallback:
        'If mobile payment is unavailable or fails, the frontend switches to QR payment and shows a notice.',
      wxpayGuideSummary:
        'Desktop prefers Native QR; mobile routes to JSAPI or H5 based on browser context.',
      wxpayGuideNote:
        'The current form defaults to one shared App ID, which fits the common single-subject web, mobile, and Official Account setup.',
      wxpayGuideNativeTitle: 'Native / QR Payment',
      wxpayGuideNativeOpen: 'Enable Native or QR payment capability.',
      wxpayGuideNativeCall:
        'Desktop orders use Native by default and the frontend renders the QR payload.',
      wxpayGuideNativeFallback: 'Mobile flows also fall back here when JSAPI or H5 cannot be used.',
      wxpayGuideJsapiTitle: 'JSAPI / Official Account',
      wxpayGuideJsapiOpen:
        'Enable Official Account payment and ensure the browser is inside WeChat with an available OpenID.',
      wxpayGuideJsapiCall:
        'Inside WeChat, the app calls JSAPI after authorization and launches WeChat Pay directly.',
      wxpayGuideJsapiFallback:
        'If configuration is missing, the bridge is unavailable, or launch fails, the flow falls back to QR payment.',
      wxpayGuideH5Title: 'H5 Payment',
      wxpayGuideH5Open: 'Enable H5 payment.',
      wxpayGuideH5Call:
        'On mobile browsers outside WeChat, the app calls H5 payment when a client IP is available.',
      wxpayGuideH5Fallback:
        'If H5 is unavailable or order creation fails, the flow falls back to QR payment.',
      noProviders: 'No provider instances configured',
      supportedTypes: 'Supported Payment Types',
      supportedTypesHint: 'Comma-separated, e.g. alipay,wxpay',
      refundEnabled: 'Allow Refund',
      allowUserRefund: 'Allow User Refund',
      enableConflict:
        '{method} already has an enabled provider instance: {provider}. Disable the existing instance before switching.',
    },
    balanceNotify: {
      title: 'Balance Low Notification',
      description: 'Send email notification when user balance falls below threshold',
      enabled: 'Enable Balance Low Notification',
      enabledHint:
        'Email users when a charge takes their balance below the threshold. Users can unsubscribe.',
      threshold: 'Default Threshold',
      thresholdHint: 'Used when user has not set a custom value',
      thresholdPlaceholder: 'Enter amount',
      rechargeUrl: 'Recharge Page URL',
      rechargeUrlPlaceholder: 'https://example.com/payment',
      rechargeUrlHint: 'A top-up button will appear in the email when set',
    },
    quotaNotify: {
      title: 'Provider Quota Notification',
      description: 'Notify admins when provider quota usage reaches alert threshold',
      enabled: 'Enable Provider Quota Notification',
      enabledHint:
        "Email the enabled recipients below when a provider's remaining quota reaches its alert threshold.",
      emails: 'Notification Emails',
      emailsHint: 'Leave empty to disable notifications',
      addEmail: 'Add Email',
      emailPlaceholder: 'Enter email address',
    },
    subscriptionExpiryNotify: {
      title: 'Subscription Expiry Reminder',
      description: 'Control whether users receive subscription expiry reminder emails.',
      enabled: 'Enable Subscription Expiry Reminder',
      enabledHint: 'When enabled, the system sends reminders 7, 3, and 1 day before expiry.',
    },
    smtp: {
      title: 'SMTP Settings',
      description: 'Configure email sending for verification codes',
      testConnection: 'Test Connection',
      testing: 'Testing...',
      host: 'SMTP Host',
      hostHint: 'Enter the outgoing mail server hostname without a protocol or port.',
      hostPlaceholder: 'smtp.gmail.com',
      port: 'SMTP Port',
      portHint: 'Use the port your mail provider specifies for the selected encryption mode.',
      portPlaceholder: '587',
      username: 'SMTP Username',
      usernameHint:
        'Enter the account used to sign in to the mail server, usually a full email address.',
      usernamePlaceholder: "your-email{'@'}gmail.com",
      password: 'SMTP Password',
      passwordPlaceholder: '********',
      passwordHint: 'Leave empty to keep existing password',
      passwordConfiguredPlaceholder: '********',
      passwordConfiguredHint: 'Password configured. Leave empty to keep the current value.',
      fromEmail: 'From Email',
      fromEmailHint:
        'Use a sender address your mail provider allows. Recipients see it in the From field.',
      fromEmailPlaceholder: "noreply{'@'}example.com",
      fromName: 'From Name',
      fromNameHint:
        'Display this name beside the sender address. You can set a different name for each email language.',
      fromNamePlaceholder: 'TokenRouter',
      useTls: 'Use TLS',
      useTlsHint: 'Enable TLS encryption for SMTP connection',
    },
    testEmail: {
      title: 'Send Test Email',
      description: 'Send a test email to verify your SMTP configuration',
      recipientEmail: 'Recipient Email',
      recipientEmailHint: 'Send a test message here using the SMTP settings currently in the form.',
      recipientEmailPlaceholder: "test{'@'}example.com",
      sendTestEmail: 'Send Test Email',
      sending: 'Sending...',
      enterRecipientHint: 'Please enter a recipient email address',
    },
    emailTemplates: {
      listUnavailable: 'Could not load the email template list.',
      templateUnavailable: 'Could not load this email template.',
      title: 'Email Templates',
      description:
        'Customize notification email subjects and HTML content for each event and locale.',
      event: 'Event',
      eventHint: 'Choose the event that sends the email. Each event has its own template.',
      locale: 'Locale',
      localeHint: 'Edit only this language version of the selected event.',
      localeEn: 'English',
      localeZh: 'Chinese',
      subject: 'Subject',
      subjectHint: 'The subject shown in the inbox can include the placeholders listed below.',
      subjectPlaceholder: 'Enter the email subject',
      html: 'HTML Template',
      htmlHint:
        'Edit the message body. Preview the layout with sample values in place of placeholders.',
      htmlPlaceholder: 'Edit the email HTML template',
      placeholders: 'Available Placeholders',
      placeholdersHelp:
        'Click a placeholder to copy it. The backend replaces these values when sending emails.',
      livePreview: 'Live Preview',
      previewSecurityHint:
        'Preview HTML is generated by the backend preview endpoint and displayed in a sandboxed iframe with scripts disabled.',
      preview: 'Preview / Refresh',
      previewing: 'Previewing...',
      restoreOfficial: 'Restore Official',
      restoring: 'Restoring...',
      restoreConfirm:
        'Restore the official template for this event and locale? Your custom version will be replaced.',
      restoreSuccess: 'Official template restored',
      placeholderCopied: 'Placeholder copied',
      validationRequired: 'Subject and HTML template are required',
      empty: 'No email template events or locales are available yet.',
      noPreview: 'Refresh the preview to see the rendered email subject.',
      customized: 'Customized',
    },
    opsMonitoring: {
      title: 'Ops Monitoring',
      description: 'Enable ops monitoring for troubleshooting and health visibility',
      disabled: 'Ops monitoring is disabled',
      enabled: 'Enable Ops Monitoring',
      enabledHint: 'Enable the ops monitoring module (admin only)',
      realtimeEnabled: 'Enable Realtime Monitoring',
      realtimeEnabledHint: 'Enable realtime QPS/metrics push (WebSocket)',
      metricsInterval: 'Metrics Collection Interval (seconds)',
      metricsIntervalHint: 'How often to collect system/request metrics (60-3600 seconds)',
    },
    overloadCooldown: {
      title: '529 Overload Cooldown',
      description:
        'Configure provider scheduling pause strategy when upstream returns 529 (overloaded)',
      enabled: 'Enable Overload Cooldown',
      enabledHint: 'Pause provider scheduling on 529 errors, auto-recover after cooldown',
      cooldownMinutes: 'Cooldown Duration (minutes)',
      cooldownMinutesHint: 'Duration to pause provider scheduling (1-120 minutes)',
      saveFailed: 'Failed to save overload cooldown settings',
    },
    openAI403Cooldown: {
      title: 'ChatGPT 403 Cooldown',
      description:
        'Configure temporary scheduling pause when ChatGPT providers receive upstream 403',
      enabled: 'Enable 403 Cooldown',
      enabledHint:
        'Briefly pause ChatGPT provider scheduling on 403 errors, auto-recover after cooldown',
      cooldownMinutes: 'Cooldown Duration (minutes)',
      cooldownMinutesHint: 'Duration to pause ChatGPT provider scheduling (1-120 minutes)',
      errorOnThresholdEnabled: 'Mark error after threshold',
      errorOnThresholdEnabledHint:
        'Set provider status to error when 403 responses reach the threshold within the window',
      thresholdCount: '403 Threshold',
      thresholdCountHint: 'Mark error after this many 403 responses in the window (1-20)',
      thresholdWindowMinutes: 'Threshold Window (minutes)',
      thresholdWindowMinutesHint: 'Time window for counting 403 responses (1-1440 minutes)',
      saveFailed: 'Failed to save ChatGPT 403 cooldown settings',
    },
    rateLimit429Cooldown: {
      title: '429 Default Cooldown',
      description:
        'Configure the default provider cooldown when upstream returns 429 without an explicit reset time',
      enabled: 'Enable 429 Default Cooldown',
      enabledHint:
        'Pause provider scheduling when a 429 has no reset time, then auto-recover after cooldown',
      cooldownSeconds: 'Cooldown Duration (seconds)',
      cooldownSecondsHint:
        'Default cooldown duration (1-7200 seconds); explicit upstream reset times still take precedence',
      saveFailed: 'Failed to save 429 default cooldown settings',
    },
    streamTimeout: {
      title: 'Stream Timeout Handling',
      description: 'Configure provider handling strategy when upstream response times out',
      enabled: 'Enable Stream Timeout Handling',
      enabledHint: 'Automatically handle problematic providers when upstream times out',
      timeoutSeconds: 'Timeout Threshold (seconds)',
      timeoutSecondsHint:
        'Stream data interval exceeding this time is considered timeout (30-300s)',
      action: 'Action',
      actionTempUnsched: 'Temporarily Unschedulable',
      actionError: 'Mark as Error',
      actionNone: 'No Action',
      actionHint: 'Action to take on the provider after timeout',
      tempUnschedMinutes: 'Pause Duration (minutes)',
      tempUnschedMinutesHint: 'Duration of temporary unschedulable state (1-60 minutes)',
      thresholdCount: 'Trigger Threshold (count)',
      thresholdCountHint: 'Number of timeouts before triggering action (1-10)',
      thresholdWindowMinutes: 'Threshold Window (minutes)',
      thresholdWindowMinutesHint: 'Time window for counting timeouts (1-60 minutes)',
      saveFailed: 'Failed to save stream timeout settings',
    },
    rectifier: {
      title: 'Request Rectifier',
      description:
        'Automatically fix request parameters and retry when supported upstreams return specific Thinking signature or budget errors. This global setting applies to eligible gateway retry flows.',
      enabled: 'Enable Request Rectifier',
      enabledHint: 'Master switch - disabling turns off all rectification features',
      thinkingSignature: 'Thinking Signature Rectifier',
      thinkingSignatureHint:
        'Automatically strip signatures and retry when upstream returns thinking block signature validation errors',
      thinkingBudget: 'Thinking Budget Rectifier',
      thinkingBudgetHint:
        'Automatically set budget to 32000 and retry when upstream returns budget_tokens constraint error (≥1024)',
      apikeySignature: 'API Key Signature Rectifier',
      apikeySignatureHint:
        'Automatically strip signatures and retry when API Key providers receive signature-related errors (built-in patterns always apply)',
      apikeyPatterns: 'Custom Match Patterns',
      apikeyPatternsHint:
        'Additional keywords matched against the response body (case-insensitive). Built-in patterns always apply; use these for supplementary matching.',
      apikeyPatternPlaceholder: 'e.g., thinking_error',
      addPattern: 'Add Pattern',
      saveFailed: 'Failed to save rectifier settings',
    },
    emailOAuth: {
      title: 'Email OAuth Sign-in',
      description:
        'After GitHub or Google email OAuth is enabled, the system reads a verified email, signs in matching users, and sends missing users through local registration completion.',
      githubHint:
        'GitHub OAuth App needs read:user user:email scopes. Use the backend callback URL below.',
      clientIdHint: 'Use the client ID from the OAuth app registered for this site.',
      secretConfiguredPlaceholder: 'Secret configured. Leave empty to keep the current value.',
      clientSecretHint:
        'The server uses this secret to obtain access tokens. Leave blank to keep the saved value.',
      backendCallbackUrl: 'Backend Callback URL',
      backendCallbackUrlHint: "Register this full URL as the OAuth app's callback URL.",
      generateAndCopy: 'Generate and copy',
      frontendCallbackUrl: 'Frontend Callback URL',
      frontendCallbackUrlHint:
        'After authorization, the server redirects the browser to this path on your site.',
      googleHint:
        'Google OAuth client needs openid email profile scopes and the backend callback URL registered in credentials.',
      googleGuide:
        'Setup guide: Google Cloud Console → APIs & Services → OAuth consent screen, then Credentials → Create Credentials → OAuth client ID, choose Web application, and add the URL below to Authorized redirect URIs.',
      googleOneTapHint:
        'Show the browser-managed Google account chooser to signed-out users on the home and login pages.',
      copy: 'Copy',
      googleOneTapOriginHint:
        "Add this origin to the OAuth client's Authorized JavaScript origins in Google Cloud. Production requires HTTPS.",
      originCopied: 'JavaScript origin copied.',
      callbackCopied: 'Callback URL generated and copied.',
      githubGuideBeforeLink: 'Setup guide: GitHub Settings → Developer settings →',
      githubGuideAfterLink:
        '→ New OAuth App. Use your site origin as Homepage URL and the backend callback URL below as Authorization callback URL.',
    },
    homeFeaturedModels: {
      title: 'Home featured models',
      description:
        'Choose up to 12 models for the "Supported AI Models" section of the homepage. Cards appear in the order shown here. Leave the list empty to hide the section.',
      clear: 'Clear',
      add: 'Add model',
      remove: 'Remove model',
      select: 'Select a model',
      empty: 'No models available (no public groups in the marketplace)',
    },
    homeFooter: {
      groupIndex: 'Group #{index}',
      title: 'Footer settings',
      description:
        'Each group needs a title and at least one link with a name and URL. With no valid groups, the homepage shows the default quick links.',
      useDefault: 'Use default template',
      addGroup: 'Add group',
      removeGroup: 'Remove group',
      groupTitle: 'Group title',
      groupTitlePlaceholder: 'Group title, e.g. Product',
      addLink: 'Add link',
      removeLink: 'Remove link',
      linkLabel: 'Label',
      linkUrl: 'URL',
      linkUrlPlaceholder: 'https://... or /models',
      extraText: 'Footer text',
      extraTextHint:
        'Appears below the copyright notice. Enter multiple lines if needed. Blank lines are ignored.',
      extraTextPlaceholder: 'e.g. ICP number or custom copyright, multiline supported',
    },
    loginAgreement: {
      documentIndex: 'Document #{index}',
      documentSlugDuplicate: 'Login agreement document routes cannot be duplicated: /legal/{id}',
      title: 'Login agreement',
      description:
        'Control whether the login page requires users to accept Markdown policy documents first.',
      mode: 'Display mode',
      modeModal: 'Modal',
      modeCheckbox: 'Checkbox',
      modeCheckboxHint: 'The checkbox appears below the login button and gates all login actions.',
      modeModalHint:
        'The modal opens on the login page and gates all login actions until accepted.',
      updatedAt: 'Updated date',
      updatedAtHint: 'Changing the date or content requires fresh consent.',
      documents: 'Agreement documents',
      documentsHint: 'Document titles are customizable and content is saved as Markdown.',
      addDocument: 'Add document',
      untitledDocument: 'Untitled document',
      documentTitle: 'Document title',
      documentTitlePlaceholder: 'Example: Terms of Service',
      documentSlug: 'Route slug',
      documentSlugHint:
        'Use a unique combination of lowercase letters, numbers, hyphens or underscores. Changing it changes the document URL.',
      documentContent: 'Markdown content',
      documentContentPlaceholder: 'Write the final Markdown content here.',
      documentsRequired: 'At least one document is required when login agreement is enabled.',
      documentTitleRequired: 'Login agreement document title cannot be empty.',
    },
    wechatConnect: {
      title: 'WeChat Connect',
      description:
        'Third-party login configuration for WeChat Open Platform or Official Account / Mini Program.',
      enabledLabel: 'Enable WeChat Connect',
      enabledHint: 'Enable this to configure WeChat OAuth callbacks and authorization.',
      appIdLabel: 'App ID',
      appIdPlaceholder: 'WeChat App ID',
      appSecretLabel: 'App Secret',
      appSecretConfiguredPlaceholder: 'Secret configured. Leave empty to keep the current value.',
      appSecretPlaceholder: 'WeChat App Secret',
      appSecretConfiguredHint: 'Secret configured. Leave empty to keep the current value.',
      appSecretHint: 'Enter a new secret to replace the current WeChat credential.',
      modeLabel: 'Mode',
      openModeLabel: 'Use Open outside WeChat',
      openModeHint: 'Use Open Platform QR authorization outside the WeChat browser.',
      mpModeLabel: 'Use MP inside WeChat',
      mpModeHint: 'Use Official Account authorization inside the WeChat browser.',
      redirectUrlLabel: 'Redirect URL',
      redirectUrlPlaceholder: 'https://your-site.com/api/v1/auth/oauth/wechat/callback',
      generateAndCopy: 'Generate & Copy (current site)',
      redirectUrlSetAndCopied: 'Redirect URL generated and copied to clipboard',
      frontendRedirectUrlLabel: 'Frontend redirect URL',
      frontendRedirectUrlPlaceholder: '/auth/wechat/callback',
      frontendRedirectUrlHint:
        'Usually the frontend route callback path; keep it aligned with the backend.',
      pcApp: 'PC App',
      pcAppHint:
        'Desktop browsers sign in through WeChat Open Platform QR login. This can coexist with Official Account or Mobile App.',
      pcAppId: 'PC App ID',
      pcAppIdHint: 'Use the website app ID from WeChat Open Platform.',
      pcAppIdPlaceholder: 'WeChat Open Platform PC App ID',
      pcAppSecret: 'PC App Secret',
      pcAppSecretPlaceholder: 'WeChat Open Platform PC App Secret',
      mp: 'Official Account',
      mpHint:
        'Only available inside the WeChat browser. It is shown as unavailable outside WeChat.',
      mpAppId: 'Official Account App ID',
      mpAppIdHint: 'Use the official account app ID for authorization inside WeChat.',
      mpAppSecret: 'Official Account App Secret',
      mobile: 'Mobile App',
      mobileHint:
        'Native mobile clients start authorization through the WeChat SDK. The web UI does not launch this flow directly.',
      mobileAppId: 'Mobile App ID',
      mobileAppIdHint: "Use the mobile app ID configured in the native client's WeChat SDK.",
      mobileAppSecret: 'Mobile App Secret',
      unionIdHint:
        'When PC App is enabled together with Official Account or Mobile App, they should belong to the same WeChat Open Platform account so UnionID can merge identities reliably.',
      browserRedirectUrl: 'Browser Redirect URL',
      browserRedirectUrlHint:
        'Used by PC App and Official Account browser callbacks. Native mobile SDK flows do not start from this browser callback directly.',
      mpMobileConflict: 'Official Account and Mobile App cannot be enabled at the same time.',
    },
    authSourceDefaults: {
      title: 'Auth Source Defaults',
      description:
        'Configure per-source default balance, concurrency, subscriptions, and grant rules.',
      requireEmailLabel: 'Require email on third-party signup',
      requireEmailHint:
        'When enabled, Linux DO, OIDC, and WeChat signups must provide an email before account creation.',
      enabledHint:
        'These defaults apply when a new user registers through this source. Grant on first bind only applies when an existing user binds this source.',
      sources: {
        email: {
          title: 'Email signup',
          description: 'Default quota grants for email-password signups.',
        },
        linuxdo: {
          title: 'Linux DO signup',
          description: 'Default quota grants for Linux DO signups.',
        },
        oidc: {
          title: 'OIDC signup',
          description: 'Default quota grants for OIDC signups.',
        },
        wechat: {
          title: 'WeChat signup',
          description: 'Default quota grants for WeChat signups.',
        },
        github: {
          title: 'GitHub',
          description: 'GitHub email OAuth signup or first bind.',
        },
        google: {
          title: 'Google',
          description: 'Google email OAuth signup or first bind.',
        },
        dingtalk: {
          title: 'DingTalk',
          description: 'Applied on first signup or first bind through DingTalk.',
        },
      },
      grantOnFirstBindLabel: 'Grant on first bind',
      grantOnFirstBindHint:
        'Grant default entitlements when an existing user first binds this source.',
      defaultSubscriptionsLabel: 'Default subscriptions',
      defaultSubscriptionsHint:
        'Applies only to this auth source. Leave empty to skip source-specific subscriptions.',
      noSourceSubscriptions: 'No source-specific default subscriptions configured.',
    },
    paymentVisibleMethods: {
      methodLabel: '{title} visible method',
      methodHint: 'Controls whether checkout shows this method and which source key it exposes.',
      sourceLabel: 'Payment source',
      sourceHint:
        'Choose an explicit source before enabling the method. Not configured methods are not exposed.',
      sourceRequiredError: 'Select a payment source before enabling {title}.',
      sources: {
        unconfigured: 'Not configured',
        officialAlipay: 'Official Alipay',
        easypayAlipay: 'EasyPay Alipay',
        officialWxpay: 'Official WeChat Pay',
        easypayWxpay: 'EasyPay WeChat Pay',
      },
    },
    openaiQuotaAutoPause: {
      title: 'OpenAI provider quota auto-pause',
      description:
        'When an OpenAI provider reaches its 5h / 7d usage threshold, the scheduler skips it automatically and resumes once the window rolls over. Per-provider thresholds take precedence over this global default.',
      default5h: 'Default 5h usage threshold (%)',
      default7d: 'Default 7d usage threshold (%)',
      thresholdHint: 'Value 0-100; leave blank or 0 to disable the global default threshold.',
      rangeError: 'OpenAI quota auto-pause threshold must be between 0 and 100',
    },
    usageRecords: {
      title: 'Usage Records',
      description: 'Settings for usage and failed-request records visible to end users.',
    },
    apiCostGuard: {
      title: 'API Cost Guard',
      description:
        'Estimate conversation and image costs before forwarding. Temporary holds limit concurrent spending. Creative Studio reserves funds independently.',
      enabled: 'Enable API Cost Guard',
      enabledHint:
        'Covers text conversations, Images generation and edits, Gemini generation and each Responses turn. Optional image tools use the conversation estimate.',
      maxRequestCost: 'Max Single-Request Cost',
      maxRequestCostHint:
        'Reject a request if the estimate at the first funding rate or the combined reservation exceeds this limit. Actual charges can be higher. Set to 0 to disable the cap.',
      overdraftTolerance: 'Overdraft Tolerance',
      overdraftToleranceHint:
        'Extra balance headroom allowed for concurrent holds before rejecting new requests. Default is 10.',
      estimateMultiplier: 'Estimate Multiplier',
      estimateMultiplierHint:
        'Scale factor applied to the pre-flight cost estimate (range 0.1 to 5.0, default 1.0). Higher values reserve more headroom.',
      maxRequestCostError: 'Max single-request cost must be a non-negative number',
      overdraftToleranceError: 'Overdraft tolerance must be a non-negative number',
      estimateMultiplierError: 'Estimate multiplier must be between 0.1 and 5.0',
    },
    user_error_view: {
      label: 'Allow users to view their own error requests',
      description:
        'When enabled, users can see a redacted view of their failed requests on the usage page (no internal/upstream details). Requires ops monitoring enabled to have data.',
    },
    saveSettings: 'Save Settings',
    unsavedChanges: 'You have unsaved changes',
    discardChanges: 'Discard',
    saving: 'Saving...',
    settingsSaved: 'Settings saved successfully',
    smtpConnectionSuccess: 'SMTP connection successful',
    testEmailSent: 'Test email sent successfully',
    failedToLoad: 'Failed to load settings',
    failedToSave: 'Failed to save settings',
    failedToTestSmtp: 'SMTP connection test failed',
    failedToSendTestEmail: 'Failed to send test email',
  },
  // Error Passthrough Rules
  errorPassthrough: {
    title: 'Error Passthrough Rules',
    description: 'Configure how upstream errors are returned to clients',
    createRule: 'Create Rule',
    editRule: 'Edit Rule',
    deleteRule: 'Delete Rule',
    noRules: 'No rules configured',
    createFirstRule: 'Create your first error passthrough rule',
    allPlatforms: 'All Platforms',
    passthrough: 'Passthrough',
    custom: 'Custom',
    code: 'Code',
    body: 'Body',
    skipMonitoring: 'Skip Monitoring',
    skipSLA: 'Skip SLA only',

    // Columns
    columns: {
      priority: 'Priority',
      name: 'Name',
      conditions: 'Conditions',
      platforms: 'Platforms',
      behavior: 'Behavior',
      status: 'Status',
      actions: 'Actions',
    },

    // Match Mode
    matchMode: {
      any: 'Code OR Keyword',
      all: 'Code AND Keyword',
      anyHint: 'Status code matches any error code, OR message contains any keyword',
      allHint: 'Status code matches any error code, AND message contains any keyword',
    },

    // Form
    form: {
      name: 'Rule Name',
      namePlaceholder: 'e.g., Context Limit Passthrough',
      priority: 'Priority',
      priorityHint: 'Lower values have higher priority',
      description: 'Description',
      descriptionPlaceholder: 'Describe the purpose of this rule...',
      matchConditions: 'Match Conditions',
      errorCodes: 'Error Codes',
      errorCodesPlaceholder: '422, 400, 429',
      errorCodesHint: 'Separate multiple codes with commas',
      keywords: 'Keywords',
      keywordsPlaceholder: 'One keyword per line\ncontext limit\nmodel not supported',
      keywordsHint: 'One keyword per line, case-insensitive',
      matchMode: 'Match Mode',
      platforms: 'Platforms',
      platformsHint: 'Leave empty to apply to all platforms',
      responseBehavior: 'Response Behavior',
      passthroughCode: 'Passthrough upstream status code',
      responseCode: 'Custom status code',
      passthroughBody: 'Passthrough upstream error message',
      customMessage: 'Custom error message',
      customMessagePlaceholder: 'Error message to return to client...',
      skipMonitoring: 'Skip monitoring',
      skipMonitoringHint:
        'When enabled, errors matching this rule will not be recorded in ops monitoring',
      skipSLA: 'Skip SLA counting only',
      skipSLAHint:
        'When enabled, matched errors are still recorded in ops monitoring for troubleshooting, but excluded from SLA and error rate metrics',
      enabled: 'Enable this rule',
    },

    // Messages
    nameRequired: 'Please enter rule name',
    invalidResponseCode: 'Enter an integer between 400 and 599 for the error status code.',
    conditionsRequired: 'Please configure at least one error code or keyword',
    ruleCreated: 'Rule created successfully',
    ruleUpdated: 'Rule updated successfully',
    ruleDeleted: 'Rule deleted successfully',
    deleteConfirm: 'Are you sure you want to delete rule "{name}"?',
    failedToLoad: 'Failed to load rules',
    failedToSave: 'Failed to save rule',
    failedToDelete: 'Failed to delete rule',
    failedToToggle: 'Failed to toggle status',
  },
  // TLS fingerprint routing
  tlsFingerprintRouters: {
    title: 'TLS Routers',
    description:
      'Match request User-Agent values in order and choose TLS fingerprint profiles plus upstream client headers.',
    createRouter: 'Create Router',
    editRouter: 'Edit Router',
    deleteRouter: 'Delete Router',
    copyYaml: 'Copy YAML',
    copyYamlSuccess: 'TLS router YAML copied to clipboard',
    noRouters: 'No TLS routers configured',
    createFirstRouter: 'Create your first TLS router',
    columns: {
      name: 'Name',
      description: 'Description',
      rules: 'Rules',
      status: 'Status',
      actions: 'Actions',
    },
    form: {
      pasteYaml: 'Paste YAML config',
      pasteYamlPlaceholder: 'Paste TLS router YAML config here...',
      pasteYamlHint: 'Paste a copied TLS router YAML config to auto-fill the form.',
      parseYaml: 'Parse YAML',
      yamlParsed: 'YAML parsed successfully, fields auto-filled',
      yamlParseFailed: 'Failed to parse YAML: name field not found',
      name: 'Router Name',
      description: 'Description',
      enabled: 'Enable router',
      chatgptOAuthTokenSettings: 'ChatGPT OAuth Token Requests',
      chatgptOAuthTokenSettingsHint:
        'Applies only to OpenAI/ChatGPT OAuth exchange and refresh token requests for providers bound to this TLS router.',
      chatgptOAuthTokenUserAgent: 'Token User-Agent',
      chatgptOAuthTokenUserAgentHint:
        'For exchange/refresh token, an empty value falls back to the OpenAI Codex UA when token TLS profile is enabled.',
      chatgptOAuthTokenProfile: 'Token TLS Profile',
      chatgptOAuthTokenProfileHint:
        'Disabled keeps the existing token request behavior. Selecting a profile sends exchange/refresh token through DoWithTLS.',
      chatgptOAuthTokenProfileDisabled: 'Do not enable token-specific TLS profile',
      codexInviteResetSettings: 'Codex Invite Reset Requests',
      codexInviteResetSettingsHint:
        'Applies only to Codex Desktop invite reset status, invite, and consume requests for providers bound to this TLS router.',
      codexInviteResetUserAgent: 'Invite Reset User-Agent',
      codexInviteResetUserAgentHint: 'Leave empty to fall back to the Codex Desktop User-Agent.',
      codexInviteResetProfile: 'Invite Reset TLS Profile',
      codexInviteResetProfileHint:
        'Disabled falls back to the provider TLS profile. Selecting a profile sends invite reset requests through DoWithTLS.',
      codexInviteResetProfileDisabled: 'Use provider TLS profile',
      rules: 'Routing Rules',
      addRule: 'Add Rule',
      noRules: 'No rules yet. Misses will fall back to the provider fixed profile.',
      ruleTitle: 'Rule {index}',
      ruleName: 'Rule Name',
      profile: 'TLS Profile',
      matchType: 'Match Type',
      pattern: 'Pattern',
      upstreamUserAgent: 'Upstream User-Agent',
      upstreamUserAgentHint:
        'Leave empty to use the provider custom UA, inbound UA, or system fallback.',
      upstreamOriginator: 'Upstream Originator',
      upstreamOriginatorHint: 'Leave empty to use the inbound originator or system default.',
      ruleEnabled: 'Enable rule',
      caseSensitive: 'Case sensitive',
      patternRequired: 'Rule pattern is required',
      regexInvalid: 'Invalid regular expression',
    },
    matchTypes: {
      contains: 'Contains',
      prefix: 'Prefix',
      exact: 'Exact',
      regex: 'Regex',
    },
    deleteConfirmMessage:
      'Are you sure you want to delete TLS router "{name}"? Providers using it will fall back to their fixed TLS profile.',
    createSuccess: 'TLS router created successfully',
    updateSuccess: 'TLS router updated successfully',
    deleteSuccess: 'TLS router deleted successfully',
    loadFailed: 'Failed to load TLS routers',
    saveFailed: 'Failed to save TLS router',
    toggleFailed: 'Failed to toggle TLS router',
    deleteFailed: 'Failed to delete TLS router',
  },
  // TLS Fingerprint Profiles
  tlsFingerprintProfiles: {
    title: 'TLS Fingerprint Profiles',
    description:
      'Manage TLS fingerprint profiles for simulating specific client TLS handshake characteristics',
    createProfile: 'Create Profile',
    editProfile: 'Edit Profile',
    deleteProfile: 'Delete Profile',
    copyYaml: 'Copy as YAML',
    noProfiles: 'No profiles configured',
    createFirstProfile: 'Create your first TLS fingerprint profile',

    columns: {
      name: 'Name',
      description: 'Description',
      grease: 'GREASE',
      alpn: 'ALPN',
      actions: 'Actions',
    },

    collector: {
      title: 'Built-in Fingerprint Collector',
      description:
        'Start a temporary HTTPS collector from this page to capture real Claude Code and Codex CLI ClientHello data.',
      running: 'Running',
      stopped: 'Stopped',
      start: 'Start',
      stop: 'Stop',
      listenAddress: 'Listen Address',
      publicBaseURL: 'Public URL',
      certificate: 'Certificate',
      generatedCert: 'Temporary self-signed CA',
      configuredCert: 'Configured certificate',
      createSession: 'Create Session',
      refreshCaptures: 'Refresh Captures',
      captureURL: 'Capture URL',
      expiresAt: 'Expires At',
      claudeCommand: 'Claude Code',
      codexCommand: 'Codex CLI Command',
      codexConfig: 'Codex CLI Config',
      copyCA: 'Copy CA',
      downloadCA: 'Download CA',
      captures: 'Captures',
      captureCount: '{count} records',
      noCaptures:
        'No captures yet. Run a client with the command above and results will appear here.',
      copyYaml: 'Copy YAML',
      applyCapture: 'Fill Form',
      unknownClient: 'Unknown Client',
      statusFailed: 'Failed to load collector status',
      startSuccess: 'Collector started',
      stopSuccess: 'Collector stopped',
      actionFailed: 'Collector action failed',
      sessionCreated: 'Capture session created',
      sessionFailed: 'Failed to create capture session',
      applied: 'Capture filled into the form',
      copied: 'Copied to clipboard',
      copyFailed: 'Copy failed',
    },

    form: {
      pasteYaml: 'Paste YAML Configuration',
      pasteYamlPlaceholder: 'Paste YAML output from TLS Fingerprint Collector here...',
      pasteYamlHint:
        'Paste the YAML copied from TLS Fingerprint Collector to auto-fill all fields.',
      openCollector: 'Open Collector',
      parseYaml: 'Parse YAML',
      yamlParsed: 'YAML parsed successfully, fields auto-filled',
      yamlParseFailed: 'Failed to parse YAML: name field not found',
      name: 'Profile Name',
      namePlaceholder: 'e.g. macOS Node.js v24',
      description: 'Description',
      descriptionPlaceholder: 'Optional description for this profile',
      enableGrease: 'Enable GREASE',
      enableGreaseHint: 'Insert GREASE values in TLS ClientHello extensions',
      cipherSuites: 'Cipher Suites',
      cipherSuitesHint: 'Comma-separated hex values, e.g. 0x1301, 0x1302, 0xc02c',
      curves: 'Elliptic Curves',
      curvesHint: 'Comma-separated curve IDs',
      pointFormats: 'Point Formats',
      signatureAlgorithms: 'Signature Algorithms',
      alpnProtocols: 'ALPN Protocols',
      alpnProtocolsHint: 'Comma-separated, e.g. h2, http/1.1',
      supportedVersions: 'Supported TLS Versions',
      keyShareGroups: 'Key Share Groups',
      pskModes: 'PSK Modes',
      extensions: 'Extensions',
    },

    deleteConfirm: 'Delete Profile',
    deleteConfirmMessage:
      'Are you sure you want to delete profile "{name}"? Providers using this profile will fall back to the built-in default.',
    createSuccess: 'Profile created successfully',
    updateSuccess: 'Profile updated successfully',
    deleteSuccess: 'Profile deleted successfully',
    loadFailed: 'Failed to load profiles',
    saveFailed: 'Failed to save profile',
    deleteFailed: 'Failed to delete profile',
  },
}
