# 接口文档目录

> 上级目录：[工程文档](../index.md)

## 范围

本分类记录对外 HTTP/MCP/插件接口契约、启动与运行时配置、协议能力与模型市场目录，以及各第三方上游平台的协议适配规范。内部领域状态机见[领域](../domains/index.md)，部署迁移与运行维护见[运维](../operations/index.md)。

## 文档

### 平台接口、配置与集成

- [HTTP 接口](http_api.md)：全局中间件链、公共/用户/管理/支付/网关路由族、认证凭据矩阵、核心业务接口约定、面板写幂等、错误 envelope 与已移除接口。读取时机：新增或调整 HTTP 路由、鉴权中间件、面板幂等、响应错误格式或兼容头时读取。
- [配置](configuration.md)：v4 版本化 YAML 配置、旧版本自动迁移备份、`${VAR}` 环境变量引用、PostgreSQL 在线运行时设置与首次初始化边界。读取时机：新增或废弃配置键、修改文件加载校验、系统设置面板或部署环境变量时读取。
- [MCP 管理接口](mcp_management.md)：管理操作目录校验、专用 MCP 令牌、OAuth 2.1 应用授权（含 CIMD）、四个通用工具、高危操作浏览器确认与文件交付。读取时机：新增管理 API（同步操作目录）、修改 `/mcp` 鉴权、OAuth 授权或确认流时读取。
- [插件契约](plugin_contracts.md)：`plugin-sdk` manifest schema、`.tar.gz` 包结构、Ed25519 签名索引、宿主-插件 gRPC 协议、Web SDK `HostApi` 与管理 HTTP 接口。读取时机：修改插件 SDK、manifest 字段、打包验签、gRPC 回调方法或插件管理 API 时读取。
- [tf CLI 网页导入](tf_cli_web_import.md)：控制台跳转 `localhost` 回环协议、URL fragment 会话传递、服务端会话证明、两次用户确认与 CSP/CORS 安全头。读取时机：修改 Keys 页一键导入、回环地址校验、导出会话证明或相关浏览器安全头时读取。
- [用户侧国际化](user_localization.md)：支持语言目录、用户语言偏好解析顺序、法务/公告/套餐等运营多语言内容版本与前端加载回退。读取时机：修改 `Accept-Language` 解析、用户语言设置、多语言编辑器或双语词条校验时读取。

### 网关协议、目录与通用契约

- [上游提供商能力矩阵](upstream_provider_matrix.md)：十二个平台、七类认证类型与全部公开网关协议的支持等级（正式支持、兼容保留、不支持）及跨层硬约束。读取时机：新增平台或认证方式、修改提供商创建/导入校验或核对协议支持承诺时读取。
- [统一协议能力](protocol_capabilities.md)：26 项协议目录、提供商 `upstream_protocols` 原生集合、分组 `allowed_protocols` 与 `protocol_fallbacks` 单步转换、客户端缓存用量口径与旧字段兼容。读取时机：修改协议目录、默认原生能力、单步转换矩阵或跨协议缓存 token 映射时读取。
- [模型目录与市场](model_catalog_and_marketplace.md)：可请求模型解析、`models.dev` v2 同步与原厂归属筛选、目录价格换算与本地补充、公开/个人模型广场报价、属性档案合并及分组可用性探针。读取时机：修改 `/v1/models`、模型目录同步、价格/属性配置、客户端配置导出、模型广场或分组探针时读取。
- [网关错误响应策略](gateway_error_policy.md)：最终客户端错误匹配优先级、HTTP 状态码与消息改写、`skip_monitoring`/`skip_sla` 观测豁免及规则缓存同步。读取时机：修改错误透传规则、平台错误封装映射或错误监控跳过逻辑时读取。
- [API Key 上游用量查询](upstream_usage.md)：第三方中转与国产平台余额/额度查询适配器、管理端单查与批查接口、归一化视图、前端会话缓存及低余额邮件告警。读取时机：修改 API Key 提供商用量查询、新增用量适配器或调整余额提醒监控时读取。

### 上游平台适配

- [OpenAI 上游](openai_upstream.md)：OAuth 与 API Key 凭据、Codex 指纹、Responses HTTP/WS 与连接池、持续推理与音视频、Images/GIF 回填、Fast/推理上限策略、远程压缩与容错。读取时机：修改 OpenAI/Codex 认证、Responses/Chat/Images/WS 转发、连接池或配额恢复时读取。
- [Anthropic 上游](anthropic_upstream.md)：OAuth/Setup Token/API Key/Bedrock/Vertex 认证与区域模型路由、Claude 请求指纹、Fast/1M/提示词缓存分组策略、Messages 转换与限流冷却。读取时机：修改 Anthropic/Bedrock/Vertex 认证、beta header、thinking、缓存断点/TTL 或错误分类时读取。
- [Gemini 上游](gemini_upstream.md)：Code Assist OAuth/AI Studio API Key/Vertex 凭据与 project/tier 解析、`v1beta` 原生与跨协议转换、`thoughtSignature` 连续性与流尾帧收集。读取时机：修改 Gemini/Vertex 认证、模型动作路由、思考预算/等级或签名重放时读取。
- [Antigravity 上游](antigravity_upstream.md)：专用入口强制平台过滤、`v1internal` 单跳转换管线、Claude 与 Gemini 双模型族 schema/签名隔离、身份补丁与可恢复错误同号重试。读取时机：修改 Antigravity OAuth、`/antigravity/*` 入口、模型编码或恢复重试时读取。
- [Grok / xAI 上游](grok_upstream.md)：OAuth 与 API Key 认证、文本/Responses/搜索/语音/图片/异步视频适配、付费媒体资格探测与模型禁用参数清理。读取时机：修改 Grok 凭据、聊天与媒体转发、视频任务轮询或配额探测时读取。
- [Qoder 原生上游](qoder_upstream.md)：桌面 `device_token` 与旧凭据兼容、账号级模型快照与别名索引、站点思考与上下文上限、COSY 报文转换与 Credits 额度探测。读取时机：修改 Qoder 登录刷新、账号模型同步、请求编码或配额查询时读取。
- [OpenCode 上游](opencode_upstream.md)：Zen 按量与 Go 订阅双模式、协议端点分派、原厂归属计费映射与 Go 用量探测。读取时机：修改 OpenCode 提供商模式、端点路由、连通性测试或用量查询时读取。
- [Jev 与 SystemOne](jev_upstream.md)：Jev API Key 认证、`/v1/systemone` JSON/multipart 决策报文与 Box 校验、畸形用量防护、模型同步与 TypeSafe 品牌映射。读取时机：修改 Jev 提供商、SystemOne 决策接口或决策计费保护时读取。
