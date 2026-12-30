# 网关策略控制

本文说明分组、价格配置、提供商和全局运行设置共同决定的网关策略：每项策略的归属层级、生效优先级及失败处理。平台协议转换、提供商调度算法和具体 HTTP 字段见对应文档。

## 章节导航

- [策略层级](#gateway_policy_layers)：配置在 API Key、分组、价格配置、提供商和全局之间的归属。
- [分组模型与功能策略](#group_routing_policy)：`routing_policy`、模型白名单、图片策略与历史字段兼容。
- [协议与能力准入](#协议与能力准入)：客户端入口协议、单步转换路线与媒体/作业准入。
- [模型路由](#模型路由)：模型解析链、跨分组 fallback 与分组调度器覆盖。
- [认证与隐私](#认证与隐私)：OAuth-only、隐私确认、提供商白名单与会话隔离。
- [推理与 Header](#推理与-header)：reasoning effort、Fast 档位判定与出站 Header 安全。
- [重试与降级](#重试与降级)：同组重试、跨组 fallback 与错误响应规则的边界。

<a id="gateway_policy_layers"></a>
## 策略层级

| 层级 | 管理的策略 | 职责范围之外 |
| --- | --- | --- |
| API Key | 分组选择、[复合前缀与模型重定向](api_key_routing.md)、Key 限额、Fast 偏好、强制 Claude 1 小时缓存（分组 TTL 为 `follow_request` 时生效） | 上游提供商凭据和平台 |
| Group | 组内提供商关联、调度器选择与稀疏覆盖、客户端协议与媒体准入、Claude Code 客户端门禁、跨组 fallback、OAuth 与隐私、推理上限、模型可见性、OpenAI/Anthropic 特性策略与 RPM | 上游凭据与提供商私有 token |
| PricingConfig | 可被多分组复用的价卡、价格引用、计费设置、计费模型来源和提供商成本配置 | 模型权限、请求模型改写和功能开关 |
| Provider | 凭据、代理、模型映射与白名单、重试状态码、临时不可调度、Header override、Claude Code 客户端形态限制和 capability | 超出分组对用户公开的能力范围 |
| Setting/config | 高级调度评分参数、跨分组运行策略、兼容开关、默认 Header 与 UA、缓存和安全策略 | 分组调度器选择及各提供商运行状态 |

层级归属约束：

- 每个分组最多关联一个价格配置，并可单独关联一份模型属性配置（仅影响模型展示和客户端配置导出，属展示配置）。
- 可请求模型和请求参数由请求策略决定，提供商资格由分组和提供商策略决定，价格配置只参与计费。
- 字段归属决定缓存失效范围、管理权限和审计来源；不要为表单便利将同一字段复制成多份互相覆盖的配置。

<a id="group_routing_policy"></a>
## 分组模型与功能策略

`groups.routing_policy` 保存模型映射、模型白名单、白名单检查阶段、网页搜索模拟和 Bedrock CC 兼容设置。

生效与历史字段兼容：

- 开关语义：管理表单无策略总开关，保存后直接生效；模型白名单保留独立开关。存储中的 `enabled` 字段仅兼容历史停用草稿：保存前不参与请求处理，重新编辑保存时写入 `true`，只打开弹窗不改服务端值；未配置策略的存量分组不受限。
- 透传保留字段：`features`、`supported_model_scopes` 与 `mcp_xml_inject` 在表单不展示也不提交，运行时均不读取（路由不按模型系列过滤；Antigravity Claude 转换在工具名以 `mcp__` 开头时默认开启注入）。编辑其他策略时既有值原样保留。

模型映射、白名单与媒体策略：

- 模型映射：`model_mapping` 是跨平台模型名映射表，按[模型 ID 映射](routing_and_billing.md#model_id_patterns)选择规则，每阶段只改写一次。
- 模型白名单：`allowed_models` 为模型列表，`restriction_model_source` 可选 `requested`、`group_mapped` 或 `upstream`（选 `upstream` 时逐提供商校验）。开启限制且白名单为空时拒绝所有模型。模型目录共用该策略，修改、停用或删除价格配置不影响模型权限和请求改写。
- 分组 `default_image_model` 留空继承后端协议目录默认值。按最终有效分组解析缺省 Images 型号及 Responses 托管图片工具，保留显式选型和已确认的转换型号。图片能力、GIF、出站及计费共用解析结果。复合 Key 仍须先选组。
- 图片与网页搜索：Codex 图片行为在分组「协议与访问」配置，优先级依次为分组协议设置、提供商设置、全局默认值（忽略 `routing_policy` 中旧桥接默认值）。网页搜索按全局门禁、提供商覆盖顺序判断。
- [Codex 模型清单](../interfaces/model_catalog_and_marketplace.md#codex_model_catalog)开关与自定义模型列表独立。复合 Key 按已授权绑定分别读取，关闭不会修改请求协议权限或别名。复制分组继承该设置，更新后沿用分组认证缓存失效流程。
- 快照读取：策略经分组管理保存，普通 Key 和复合 Key 快照分别深拷贝。请求优先读取匹配分组的可信认证快照，回退与管理查询读取目标分组策略；读取或解码失败时，模型白名单按原样生效。

## 协议与能力准入

分组没有平台字段，协议能力按入口和转换目标控制：

- 客户端入口与转换：`allowed_protocols` 控制客户端入口，`protocol_fallbacks` 按入口保存有序转换目标（未配置自动匹配，空数组仅原生协议，非空限定目标与顺序）。
- 提供商原生协议：提供商 `credentials.upstream_protocols` 只勾选原生协议；完整的 26 项协议目录和默认值见[统一协议能力](../interfaces/protocol_capabilities.md)。
- 硬资格规则：候选先匹配原生协议，既无原生协议又无允许的单步转换路线时不参与评分；模型、配额、媒体和会话约束照常生效。换号时重新解析，请求失败后不临时换用其他协议。转换目标无需同时作为客户端入口开放。
- 媒体与已有任务：Images 生成和编辑单独控制。Responses 图片工具使用 `responses_image_policy`，支持继承、开启桥接、关闭桥接、屏蔽四种状态（分组优先，继承时沿用提供商和全局设置）。已有视频任务资源按任务归属授权，新建入口开关不影响它们。

## 模型路由

模型名按以下顺序逐层解析：

1. 复合 Key 前缀解析。
2. Key 级重定向（按统一优先级单跳匹配）。
3. 分组路由（`routing_policy.model_mapping`，精确名称或单星通配符；Messages 与其他文本入口共用，无协议专用覆盖层）。
4. 提供商映射与白名单。

请求模型、上游模型和计费模型分别记录，响应模型名按客户端协议恢复。分组管映射、白名单与功能，价格配置管价格，提供商管供应商与站点差异；可见模型仅包含当前可请求结果，未知或有歧义价格显示为未定价。

分组选择与普通 Key：

- 客户端受限解析：逐组读取分组并按固定短路顺序执行客户端识别；通用入口返回读取原错，OpenAI 快照入口可保留未解析分组。
- 多跳串联与复查：受限分组之间可按各自放行的客户端形态串联多跳回退；强制平台旁路及最终分组的资金和权限复查由各入口负责。
- 普通 Key 创建和调用必须选定分组，系统不自动创建或查找默认分组，未关联分组的提供商不进入候选池。Key 的 `fallback_when_group_unavailable` 只允许回退到管理员配置的不可用回退分组。

跨分组 fallback：

| 类型 | 触发与解析位置 | 共同约束 |
| --- | --- | --- |
| 客户端限制 fallback | 在入口完成（Messages 与计数入口先识别官方 Claude Code 客户端形态，其他协议按空形态在通用协议门禁解析回退链）；支持受限分组间按允许形态多跳串联，每跳重检权限、协议和资金，成功后同步替换有效 Key、资金来源和请求分组，初始回退不额外累计 RPM | 目标分组重新检查 Key、模型、协议、权限、计费和 `scheduler_type`；强制平台入口保留平台条件，提供商列表按目标分组重算；出现循环、目标失效或整条链路均不匹配当前客户端形态时终止 |
| unavailable fallback | 按分组显式配置的不可用回退链执行 | 同上 |

选择器只校验已授权的当前分组，回退链由入口处理。

分组调度器与稀疏覆盖：

- 调度器模式：`scheduler_type` 默认 `basic`，设为 `advanced` 时启用分层评分与 Top-K 抽样（见[调度器模式](../architecture/provider_scheduling_and_cache.md#advanced_scheduler_selection)）；全局参数不改变 `basic` 分组模式。
- 高级调度覆盖项：`advanced` 分组可在 `advanced_scheduler_overrides` 覆盖 `preset`、`priority_mode`（`tiered_spillover` 或 `weighted`）、Top-K、评分权重及粘性与订阅开关。
- 平滑与逃逸覆盖：同对象还可覆盖错误率与 TTFT 的 EWMA alpha（`(0, 1]`），以及 sticky escape 开关和阈值（TTFT 为正，错误率在 `[0, 1]`）。
- 覆盖继承边界：未出现字段依次继承数据库通用设置和 `scheduling.advanced` 默认值；已出现字段（含 `false` 和 `0`）以分组值为准，空对象恢复全部继承。`basic` 分组不读取该对象，切为 `advanced` 后重新生效。

## 认证与隐私

- 目录、请求调度和调度诊断共用 `ProviderRequirements`。开启 `require_oauth_only` 仅允许 OAuth 与 Setup Token，排除 API Key、服务账号和 Bedrock 等其他凭据；`require_privacy_set` 要求上游隐私状态已确认。OpenAI 与 Antigravity 隐私检查和设置可在创建、刷新或维护流程触发，热路径读取已验证状态，刷新成败以刷新结果为准。
- 客户端判定与传输选择：OpenAI 客户端访问判定在 HTTP 与自动探针共用同一套规则（按需读取 Header，TLS 路由只传匹配结果）；WS 传输选择共用唯一 egress 决策，并在调用时读取配置和动态客户端放行设置。
- 提供商模型白名单：缺失或为空时允许任意模型 ID（含统一目录未收录型号）；非空时在提供商映射后校验最终模型，支持末尾通配符和 `*`。OAuth、站点及端点资格分别检查，OAuth 和 API Key 透传模式同样执行这些规则。
- 会话隔离与防伪造：不同提供商、团队和用户上下文彼此隔离不复用。OAuth passthrough、Claude Code 客户端形态限制和客户端白名单须与提供商类型及请求指纹联合校验，客户端仅伪造 User-Agent 无法通过官方客户端判定。

Claude Code 官方客户端形态准入在分组与提供商两层共用五类标准形态（指纹识别规则见 [Claude 请求指纹](../interfaces/anthropic_upstream.md#claude_billing_fingerprint)）：

| 形态值 | 覆盖的官方入口 |
| --- | --- |
| `cli` | 交互式终端 CLI、SSH 远端、本地项目及旧版裸 `claude-cli/<ver>` |
| `desktop` | Claude Desktop、Local Agent 及 Coworker 桌面与内嵌终端 |
| `vscode` | VS Code 与 JetBrains IDE 扩展 |
| `sdk` | `claude -p` 非交互 `sdk-cli`、TypeScript / Python Agent SDK 及带 `agent-sdk/<ver>` 的自定义入口 |
| `other` | GitHub Actions、MCP、评测、安全任务、远端会话、Slack / Teams 集成及其他通过完整校验的合法官方入口 |

分组与提供商协同规则：

- 目录按分组和提供商允许的形态取交集。任一侧限制 Claude Code 时，只有至少一种形态能同时通过两侧的 Messages 入口可见；该路线不贡献 Responses 等其他入口的属性。实际请求仍校验具体形态。
- 分组门禁：`groups.claude_code_only` 开启时，仅允许匹配 `groups.claude_code_allowed_clients` 的原生 Anthropic Messages 请求进入（保存时至少勾选一类；历史 `null` 按五类全放行兼容，显式空数组拒绝全部请求）。
- 分组不匹配回退：形态不匹配且配置了 `fallback_group_id` 时，沿回退链寻找首个放行当前形态或未开启限制的分组。
- 提供商门禁：全部 `anthropic` 平台提供商，以及 `credentials.upstream_protocols` 含 `anthropic_messages` 的其他平台 `apikey` 提供商支持在 `extra` 配置 `claude_code_only` 与 `claude_code_allowed_clients`。
- 混部与探测旁路：开启提供商门禁后仅在原生 Messages 入口且形态命中列表时参与候选（过滤原因为 `claude_code_client_required`），支持同组混部自动分流；管理端健康探测与调度诊断默认旁路该过滤。

## 推理与 Header

- [持续推理](../interfaces/openai_upstream.md#responses_native_features)由分组独立授权，不参与固定档位排序或组合模型映射。
- [固定推理档位](routing_and_billing.md#group_reasoning_effort)对组内所有提供商统一执行。显式档位先映射再检查上限，超限可降档或拒绝。OpenAI 的持续推理开关单独生效。
- 档位快照：HTTP 在策略改写点记录客户端档位并固化策略快照；WS 每轮区分客户端原始档位与最终转发档位（桥接默认值不计入客户端请求，且任何阶段不从模型名后缀推断档位）。
- 组合映射衔接：提供商组合映射消费策略后的有效档位，详见[提供商组合映射](routing_and_billing.md#provider_effort_model_mapping)；异步完成只读取固化值。
- Fast / Ultra Fast 判定：分组和 Key 两层加速规则统一解析，HTTP 报文、WS 帧和模型广场报价共用判定结果，协议拒绝、HTTP/SSE 错误与 WS 错误帧由各协议适配层输出。
- Fast 短路与复核：分组 `force_off` 或禁用档位 `block`/`filter` 直接终止（跳过 Key 查价）；`downgrade` 降为 `priority` 或 Key 强制档位仍须满足分组范围，见 [Fast 与 Ultra Fast 策略](../interfaces/openai_upstream.md#openai_fast_policy)。
- Anthropic 加速与长上下文：分组通过 `anthropic_fast_policy` 与 `anthropic_context_1m_policy` 独立控制 Claude Fast Mode 与 1M 上下文 Beta。
- Anthropic 缓存断点与 TTL：分组通过 `anthropic_cache_breakpoint_policy`、`anthropic_cache_breakpoint_mode` 与 `anthropic_cache_ttl_policy` 控制提示词缓存断点、写入模式与 TTL 覆写。
- Anthropic 策略生效范围：上述五项策略在常规、直通、Bedrock、Vertex 与兼容平台 `anthropic_messages` 出站前统一执行；`block`/`filter` 全通道强制，`force_fast` 仅按通道能力启用，详见[Anthropic 上游](../interfaces/anthropic_upstream.md#模型与请求策略)。
- Header 策略：由平台默认值、全局设置和允许的提供商 override 组合，认证头、hop-by-hop 头、Host 和长度等受保护头不可随意覆盖。
- 平台兼容与缓存：Anthropic beta/cache、OpenAI UA、Claude Code 模拟、dateline 与 metadata 在适配层处理并经出站校验；`force_claude_1h_cache` 优先级见 [Claude 提示词缓存策略](../interfaces/anthropic_upstream.md#claude_cache_ttl_policy)。

## 重试与降级

- HTTP 文本使用同一个换号上限，默认 10 次。执行前确定有效分组、资金来源和路由，执行中提示词过长直接作为请求错误返回。客户端限制与分组不可用回退仅发生在准入阶段。
- 同号重试绑定原提供商并重新检查资格，目标不可用时消耗普通换号额度。每个提供商独立计次，截止时间和错误上限只能缩小剩余额度。初次派发加 10 次换号、每号最多 3 次重试时，普通派发最多 44 次。
- 真实配额耗尽、凭据阻断和强制停调优先于池配置及容量提示。这些提供商在当前请求内不能同号重试，也不能通过 `503` 重选重新进入候选。临时限流的重发须满足池配置与截止时间，等待超过 8 秒时换号或终止。媒体和 WS 保留各自的重放边界。
- 当前请求排除和跨请求冷却分别处理。例如 Grok 公共池返回 `subscription:free-usage-exhausted` 时，当前请求直接换号或终止。公共池继续遵循原有健康策略，单个成员额度耗尽不触发默认整池冷却。
- 503 的触发条件和退避见[提供商选择与故障转移](../architecture/gateway_request_lifecycle.md#account_selection_and_failover)。

- 池模式默认同提供商重试状态码为 `401`、`403`、`429`、`502`、`503`。提供商显式配置的列表会替换默认列表，显式空数组关闭按状态码匹配。当高级调度选出的目标节点已处于运行时降级状态且分组内存在其他候选时，网关自动抑制该次请求的同提供商池重试并立即切换备选节点。
- 换号取决于平台错误分类、临时不可调度规则、响应是否已开始、attempt 上限和上下文截止时间。
- 切换限制：同分组内不同平台的提供商可竞争同一模型，但 `previous_response_id`、WS 状态、thinking 签名及已开始的流会限制可切换范围。
- 阶段边界：重试发生在同分组内 attempt 之间，fallback 是显式跨分组策略，错误响应规则仅改变最终返回内容。修改这些阶段时须确保不重复扣费、不重复写流，且不把本地策略拒绝记为提供商故障。

相关文档：[提供商调度与缓存一致性](../architecture/provider_scheduling_and_cache.md)、[网关错误响应策略](../interfaces/gateway_error_policy.md)、[路由与结算](routing_and_billing.md)。
