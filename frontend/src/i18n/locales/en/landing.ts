// landing.ts supplies English text for the public homepage and setup wizard.

export default {
  // Home Page
  home: {
    viewOnGithub: 'View on GitHub',
    viewDocs: 'View Documentation',
    docs: 'Docs',
    switchToLight: 'Switch to Light Mode',
    switchToDark: 'Switch to Dark Mode',
    dashboard: 'Dashboard',
    login: 'Login',
    getStarted: 'Get Started',
    goToDashboard: 'Go to Dashboard',
    exploreMarketplace: 'Browse Models',
    viewAll: 'View all',
    nav: {
      searchModels: 'Search models, providers, and capabilities',
      models: 'Models',
    },
    // User-focused value proposition
    heroBadge: 'Unified access, smart routing, usage-based billing',
    heroTitle: 'The unified interface for AI models',
    heroSubtitle: 'One Key, All AI Models',
    heroDescription:
      'No need to manage multiple subscriptions. Access Claude, GPT, Gemini and more with a single API key',
    tags: {
      subscriptionToApi: 'Subscription to API',
      stickySession: 'Session Persistence',
      realtimeBilling: 'Pay As You Go',
    },
    // Pain points section
    painPoints: {
      title: 'Sound Familiar?',
      items: {
        expensive: {
          title: 'High Subscription Costs',
          desc: 'Paying for multiple AI subscriptions that add up every month',
        },
        complex: {
          title: 'Provider Chaos',
          desc: 'Managing scattered providers and API keys across different platforms',
        },
        unstable: {
          title: 'Service Interruptions',
          desc: 'Single providers hitting rate limits and disrupting your workflow',
        },
        noControl: {
          title: 'No Usage Control',
          desc: "Can't track where your money goes or limit team member usage",
        },
      },
    },
    // Solutions section
    solutions: {
      title: 'We Solve These Problems',
      subtitle: 'Three simple steps to stress-free AI access',
    },
    features: {
      unifiedGateway: 'One-Click Access',
      unifiedGatewayDesc:
        'Get a single API key to call all connected AI models. No separate applications needed.',
      multiProvider: 'Multi-provider routing',
      multiProviderDesc:
        'Route requests across upstream providers with load balancing and automatic failover.',
      balanceQuota: 'Pay What You Use',
      balanceQuotaDesc:
        'Usage-based billing with quota limits. Full visibility into team consumption.',
      dataPolicies: 'Custom Data Policies',
      dataPoliciesDesc:
        'Manage models, quotas, and access scope in one place so team requests only use trusted services.',
      browseAll: 'Browse all',
      learnMore: 'Learn more',
      viewUsage: 'View usage',
      usageChart: 'Usage trend',
    },
    // Comparison section
    comparison: {
      title: 'Why Choose Us?',
      headers: {
        feature: 'Comparison',
        official: 'Official Subscriptions',
        us: 'Our Platform',
      },
      items: {
        pricing: {
          feature: 'Pricing',
          official: 'Fixed monthly fee, pay even if unused',
          us: 'Pay only for what you use',
        },
        models: {
          feature: 'Model Selection',
          official: 'Single provider only',
          us: 'Switch between models freely',
        },
        management: {
          feature: 'Provider Management',
          official: 'Manage each service separately',
          us: 'Unified key, one dashboard',
        },
        stability: {
          feature: 'Stability',
          official: 'Single provider rate limits',
          us: 'Multi-provider pool, auto-failover',
        },
        control: {
          feature: 'Usage Control',
          official: 'Not available',
          us: 'Quotas & detailed analytics',
        },
      },
    },
    providers: {
      title: 'Supported AI Models',
      description: 'One API, Multiple Choices',
      supported: 'Supported',
      soon: 'Soon',
      claude: 'Claude',
      gpt: 'GPT',
      gemini: 'Gemini',
      antigravity: 'Antigravity',
      more: 'More',
      empty: 'No models to display yet',
      unavailable: 'Model data is temporarily unavailable',
      groups: 'service groups',
      modelCount: 'Models',
    },
    featured: {
      byAuthor: 'by {author}',
      modalities: 'Input / Output',
      maxDiscount: 'Max. discount',
    },
    stats: {
      todayTokens: 'Today Total Tokens',
      totalTokens: 'Historical Total Tokens',
      totalUsers: 'Registered Users',
      supportedModels: 'Supported Models',
      providerTypes: 'model types',
      unavailable: 'Stats are temporarily unavailable',
    },
    steps: {
      title: 'How it works',
      signup: {
        title: 'Sign up',
        description: 'Start with a personal account. You can create a team later.',
      },
      recharge: {
        title: 'Top up your balance',
        description: 'Top up in the dashboard and pay as you go.',
      },
      apiKey: {
        title: 'Create an API key',
        description: 'Use a key from the dashboard to send your first request.',
        docs: 'Read the API docs',
      },
    },
    footer: {
      allRightsReserved: 'All rights reserved.',
      quickLinks: 'Quick links',
      poweredBy: 'Powered by {name}',
    },
  },
  // Setup Wizard
  setup: {
    title: 'TokenRouter Setup',
    description: 'Configure your TokenRouter instance',
    database: {
      title: 'Database Configuration',
      description: 'Connect to your PostgreSQL database',
      host: 'Host',
      port: 'Port',
      username: 'Username',
      password: 'Password',
      databaseName: 'Database Name',
      sslMode: 'SSL Mode',
      passwordPlaceholder: 'Password',
      ssl: {
        disable: 'Disable',
        require: 'Require',
        verifyCa: 'Verify CA',
        verifyFull: 'Verify Full',
      },
    },
    redis: {
      title: 'Redis Configuration',
      description: 'Connect to your Redis server',
      host: 'Host',
      port: 'Port',
      username: 'Username (optional)',
      password: 'Password (optional)',
      database: 'Database',
      usernamePlaceholder: 'Leave empty for default user',
      passwordPlaceholder: 'Password',
      enableTls: 'Enable TLS',
      enableTlsHint: 'Use TLS when connecting to Redis (public CA certs)',
    },
    admin: {
      title: 'Admin Account',
      description: 'Create your administrator account',
      email: 'Email',
      password: 'Password',
      confirmPassword: 'Confirm Password',
      passwordPlaceholder: 'Min 8 characters',
      confirmPasswordPlaceholder: 'Confirm password',
      passwordMismatch: 'Passwords do not match',
    },
    ready: {
      title: 'Ready to Install',
      description: 'Review your configuration and complete setup',
      database: 'Database',
      redis: 'Redis',
      adminEmail: 'Admin Email',
    },
    status: {
      testing: 'Testing...',
      success: 'Connection Successful',
      testConnection: 'Test Connection',
      installing: 'Installing...',
      completeInstallation: 'Complete Installation',
      completed: 'Installation completed!',
      redirecting: 'Redirecting to login page...',
      restarting: 'Service is restarting, please wait...',
      timeout: 'Service restart is taking longer than expected. Please refresh the page manually.',
    },
  },
}
