// landing.ts supplies Simplified Chinese text for the public homepage and setup wizard.

export default {
  // Home Page
  home: {
    viewOnGithub: '在 GitHub 上查看',
    viewDocs: '查看文档',
    docs: '文档',
    switchToLight: '切换到浅色模式',
    switchToDark: '切换到深色模式',
    dashboard: '控制台',
    login: '登录',
    getStarted: '立即开始',
    goToDashboard: '进入控制台',
    exploreMarketplace: '浏览模型广场',
    viewAll: '查看全部',
    nav: {
      searchModels: '搜索模型、服务商和能力',
      models: '模型',
    },
    // User benefits section
    heroBadge: '统一接入、智能路由、按量计费',
    heroTitle: '统一的大模型接口',
    heroSubtitle: '一个密钥，畅用多个 AI 模型',
    heroDescription: '无需管理多个订阅提供商，一站式接入 Claude、GPT、Gemini 等主流 AI 服务',
    tags: {
      subscriptionToApi: '订阅转 API',
      stickySession: '会话保持',
      realtimeBilling: '按量计费',
    },
    // User problems section
    painPoints: {
      title: '你是否也遇到这些问题？',
      items: {
        expensive: {
          title: '订阅费用高',
          desc: '每个 AI 服务都要单独订阅，每月支出越来越多',
        },
        complex: {
          title: '多提供商难管理',
          desc: '不同平台的提供商、密钥分散各处，管理起来很麻烦',
        },
        unstable: {
          title: '服务不稳定',
          desc: '单一提供商容易触发限制，影响正常使用',
        },
        noControl: {
          title: '用量无法控制',
          desc: '不知道钱花在哪了，也无法限制团队成员的使用',
        },
      },
    },
    // Solutions section
    solutions: {
      title: '我们帮你解决',
      subtitle: '简单三步，开始省心使用 AI',
    },
    features: {
      unifiedGateway: '一键接入',
      unifiedGatewayDesc: '获取一个 API 密钥，即可调用所有已接入的 AI 模型，无需分别申请。',
      multiProvider: '多提供商路由',
      multiProviderDesc: '在多个上游提供商之间调度请求，支持自动切换和负载均衡。',
      balanceQuota: '用多少付多少',
      balanceQuotaDesc: '按实际使用量计费，支持设置配额上限，团队用量一目了然。',
      dataPolicies: '数据策略可控',
      dataPoliciesDesc: '在统一入口管理模型、额度和访问范围，让团队请求走向可信的服务。',
      browseAll: '浏览全部',
      learnMore: '了解更多',
      viewUsage: '查看用量',
      usageChart: '用量趋势',
    },
    // Comparison section
    comparison: {
      title: '为什么选择我们？',
      headers: {
        feature: '对比项',
        official: '官方订阅',
        us: '本平台',
      },
      items: {
        pricing: {
          feature: '付费方式',
          official: '固定月费，用不完也付',
          us: '按量付费，用多少付多少',
        },
        models: {
          feature: '模型选择',
          official: '单一服务商',
          us: '多模型随意切换',
        },
        management: {
          feature: '提供商管理',
          official: '每个服务单独管理',
          us: '统一密钥，一站管理',
        },
        stability: {
          feature: '服务稳定性',
          official: '单提供商易触发限制',
          us: '多提供商池，自动切换',
        },
        control: {
          feature: '用量控制',
          official: '无法限制',
          us: '可设配额、查明细',
        },
      },
    },
    providers: {
      title: '已支持的 AI 模型',
      description: '一个 API，多种选择',
      supported: '已支持',
      soon: '即将推出',
      claude: 'Claude',
      gpt: 'GPT',
      gemini: 'Gemini',
      antigravity: 'Antigravity',
      more: '更多',
      empty: '暂无可展示的模型',
      unavailable: '模型数据暂不可用',
      groups: '个服务组',
      modelCount: '模型',
    },
    featured: {
      byAuthor: '由 {author} 开发',
      modalities: '输入 / 输出',
      maxDiscount: '最高优惠',
    },
    stats: {
      todayTokens: '今日总 Token 量',
      totalTokens: '历史总 Token 量',
      totalUsers: '总注册用户量',
      supportedModels: '已接入模型',
      providerTypes: '类模型',
      unavailable: '统计数据暂不可用',
    },
    steps: {
      title: '开始使用',
      signup: {
        title: '注册账号',
        description: '先注册个人账号，团队可以之后再建。',
      },
      recharge: {
        title: '充值余额',
        description: '在控制台充值，调用模型时按用量扣费。',
      },
      apiKey: {
        title: '创建 API 密钥',
        description: '在控制台创建密钥，用它发出第一条请求。',
        docs: '查看 API 文档',
      },
    },
    footer: {
      allRightsReserved: '保留所有权利。',
      quickLinks: '快速链接',
      poweredBy: '基于 {name} 构建',
    },
  },
  // Setup Wizard
  setup: {
    title: 'TokenRouter 安装向导',
    description: '配置您的 TokenRouter 实例',
    database: {
      title: '数据库配置',
      description: '连接到您的 PostgreSQL 数据库',
      host: '主机',
      port: '端口',
      username: '用户名',
      password: '密码',
      databaseName: '数据库名称',
      sslMode: 'SSL 模式',
      passwordPlaceholder: '密码',
      ssl: {
        disable: '禁用',
        require: '要求',
        verifyCa: '验证 CA',
        verifyFull: '完全验证',
      },
    },
    redis: {
      title: 'Redis 配置',
      description: '连接到您的 Redis 服务器',
      host: '主机',
      port: '端口',
      username: '用户名（可选）',
      password: '密码（可选）',
      database: '数据库',
      usernamePlaceholder: '默认用户留空',
      passwordPlaceholder: '密码',
      enableTls: '启用 TLS',
      enableTlsHint: '连接 Redis 时使用 TLS（公共 CA 证书）',
    },
    admin: {
      title: '管理员账户',
      description: '创建您的管理员账户',
      email: '邮箱',
      password: '密码',
      confirmPassword: '确认密码',
      passwordPlaceholder: '至少 8 个字符',
      confirmPasswordPlaceholder: '确认密码',
      passwordMismatch: '密码不匹配',
    },
    ready: {
      title: '准备安装',
      description: '检查您的配置并完成安装',
      database: '数据库',
      redis: 'Redis',
      adminEmail: '管理员邮箱',
    },
    status: {
      testing: '测试中...',
      success: '连接成功',
      testConnection: '测试连接',
      installing: '安装中...',
      completeInstallation: '完成安装',
      completed: '安装完成！',
      redirecting: '正在跳转到登录页面...',
      restarting: '服务正在重启，请稍候...',
      timeout: '服务重启时间超出预期，请手动刷新页面。',
    },
  },
}
