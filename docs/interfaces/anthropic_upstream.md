# Anthropic 上游

本文记录 Anthropic 平台的提供商类型、认证凭据、协议转换、模型与缓存策略、Bedrock 区域路由、请求指纹、配额调度和错误处理。

完整平台支持矩阵见[上游提供商能力矩阵](upstream_provider_matrix.md)，动态模型清单由[统一模型目录](model_catalog_and_marketplace.md#model_catalog_resolution)解析。

## 章节导航

- [提供商与认证](#anthropic_account_and_transport)：OAuth、Setup Token、API Key、Bedrock 与 Vertex 凭据及授权端点。
- [协议分派与流解析](#协议分派与流解析)：原生与 OpenAI 兼容转换、SSE 帧限制、用量归一化与内容过滤。
- [模型与请求策略](#模型与请求策略)：模型链、推理档位与通用请求策略。
- [Claude 提示词缓存策略](#claude_cache_ttl_policy)：分组级缓存断点策略、写入模式、TTL 覆写优先级与计费归属。
- [Bedrock 模型与来源区域](#bedrock_region_routing)：区域推理 ID 解析、强制全局、GovCloud 与诊断边界。
- [Claude 请求指纹](#claude_billing_fingerprint)：CLI UA 校验、Auto mode 分类与 `cc_version` 同步。
- [配额、调度与错误处理](#配额调度与错误处理)：筛选、粘性、等待队列、错误分类与排查线索。
- [平台执行边界](#anthropic_native_execution)：直通恢复边界、缓存键兼容、缓冲复用与模块归属。

<a id="anthropic_account_and_transport"></a>
## 提供商与认证

Anthropic 管理端正式支持五类提供商：

| 类型 | 上游认证方式 | 关键约束 |
| --- | --- | --- |
| `oauth` | access token + refresh token | 后台刷新服务与请求路径均自动刷新快过期凭据 |
| `setup-token` | 推理范围 setup token | 按保存的 access token 转发，不支持自动刷新 |
| `apikey` | Anthropic API Key 或 Bearer 方案 | 支持自定义 base URL 与 Header override |
| `bedrock` | `sigv4`（AWS 凭据与区域签名）或 `apikey` | 支持全局端点开关与独立模型映射 |
| `service_account` | Google Service Account 换取 Vertex token | 携带 project 与 location 等 Vertex 上下文 |

凭据与端点规则：

- 凭据解析顺序：Messages 及其协议转换入口按固定分支顺序解析 Claude/Vertex 令牌、普通 API Key、存量 Grok 凭据与 Bedrock 签名；OAuth 与 `setup-token` 的刷新资格分开判断。
- Claude 浏览器 OAuth 端点（三域名职责独立、不可互换）：
  - 授权：`https://claude.com/cai/oauth/authorize`
  - 令牌交换：`https://platform.claude.com/v1/oauth/token`
  - 回调地址：`https://platform.claude.com/oauth/code/callback`
- 未支持类型：`upstream` 及其他历史类型即使可由通用导入器保存，Anthropic 平台也没有为其实现正式 token provider，分类见[上游提供商能力矩阵](upstream_provider_matrix.md)。
- 传输安全：所有 base URL、代理和自定义 Header 均受[上游传输安全](../operations/upstream_transport_security.md)约束。

## 协议分派与流解析

### 入口与协议转换

- 原生入口：`POST /v1/messages` 与 `POST /v1/messages/count_tokens`。
- 兼容入口：OpenAI Chat Completions（含带顶层 `input` 的 Cursor 请求）、Responses 与 Gemini GenerateContent（含非 Bedrock `:countTokens`）选定提供商后，单步编码为 Anthropic Messages 并由合并读取器将缓冲或 SSE 响应转回原协议。
- 协议门禁：四个文本入口的开放状态由分组 `allowed_protocols` 控制（见[统一协议能力](protocol_capabilities.md)）。协议关闭时，在读取正文和调度之前返回对应客户端格式的 `403`，不产生上游 attempt 或结算。
- 模型日期规则：OAuth 和 `setup-token` 不自动补全 Claude 日期，提供商测试与正式转发均使用映射后的型号；Vertex 仅把调用方指定的日期转为 `@日期` 格式；Bedrock 保留同一型号的区域资源编码。
- 传输通道差异（beta、模型名、错误结构和 usage 差异在转换后保留）：
  - API Key、OAuth 与 `setup-token`：走标准 Anthropic HTTP。
  - Bedrock：走独立签名与二进制 EventStream 转 SSE 桥，出站前剥离顶层 `speed`。
  - Service Account：走 Vertex Claude，出站前剥离顶层 `speed`。
- 流式换号窗口：转换流在首个语义帧或不可重试终态前暂存非语义前导帧以保留切号窗口；每次 attempt 从原请求重建转换状态。
- 原生签名 `400` 重试：非直通原生 `/v1/messages` 与 `/v1/messages/count_tokens`（非 Bedrock）遇签名 `400` 时，按报错指明的首个失效 `messages.<M>` 索引保留前序消息与缓存前缀（该范围无思考块时回退至首条消息），通过 `jsontext` 无损剥离历史思考块。
- 顶层 `thinking` 降级与负缓存：末尾预填、未闭合工具循环失去前导思考块或无历史思考块可删时一并移除顶层 `thinking`；重试成功后按 `(provider_id, api_key_id, model)` 写入进程内 2 小时 TTL 缓存，供后续轮次首跳前预剥离被拒签名摘要。
- 跨协议签名 `400` 重试：Responses、Chat 和 Gemini 转 Messages 时，官方与兼容端点均以已读到的完整合法 JSON 对象为准。即使读体末尾报错，只要匹配签名错误且能无损剥离历史签名，就在原提供商重试一次。截断、重名键或无关错误不触发签名重试。签名修复额度按请求和提供商共享。同号普通重试从原始输入重新编码并重放已确认的修复，换号不继承剥离结果。

### SSE 帧解析与用量归一化

Messages 上游转 Responses、Chat Completions 或 Gemini GenerateContent 时，流式和非流式客户端共用同一套 SSE 帧解析：

- 帧边界：按空行划分事件并合并多行 `data:`，支持省略 `event:`、冒号后无空格与帧内注释。事件类型优先读 JSON `type`，缺失时读 `event:`；末尾缺少空行时，正常 EOF 仍交付最后一帧。
- 帧大小上限：单帧累计字节受部署配置 `MaxLineSize` 限制，默认 500 MiB。缓冲每行前累计 `data`、`event`、注释与换行符字节，空行后重置；超限时释放缓冲并返回错误，同时保留已观测用量。
- 连接中断处理：异常断开时，完整 JSON 仍用于提取 usage 与停止原因，截断 JSON 丢弃，读取错误随结果返回。未收到停止原因且读取失败时，流式响应发出协议错误事件，非流式返回 `502`。
- 交付状态：HTTP 输出层在完整 JSON 或流式终态写出成功后标记已交付，外层据此跳过补发错误；读取错误继续返回给日志与用量处理，可用 `errors.Is` 检查原始错误。
- 用量与缓存归一：先归一化兼容缓存别名和 `cache_creation` 的 5m/1h 分档，再交给客户端转换和计费。仅含缓存读写而普通输入/输出为零的观测同样有效；缺失正数写入总量时由已报告分档补齐，已有聚合数不与分档重复相加。
- OpenAI 兼容总输入：包含普通输入、缓存读取与缓存写入，详见[客户端用量与缓存](protocol_capabilities.md#client_usage_cache)。

### 跨协议转 Messages 与原生重放规则

Responses、Chat 或 Gemini GenerateContent 转换为 Anthropic Messages 以及原生 Messages 重放遵循统一连续性与合法化规则（详见[推理连续性](../architecture/protocol_conversion.md#reasoning_continuity)）：

- 推理信封还原：同方案 `trc1:anthropic` 信封解封还原 `thinking` 文本与签名（或 `redacted_thinking.data`）；`passback` 模型在工具轮输出无签名明文思考。
- 异源信封与原生重放：异源信封、跨协议裸令牌与标准 Claude 明文推理在编码时丢弃；原生 `/v1/messages` 与 `count_tokens` 出站前解封同源信封并清理残留信封。
- 专属块与空文本清理：异源协议专属条目（如 `compaction`、`web_search_call`）与空字符串文本块在编码时丢弃，紧邻同角色消息合并并保持非空内容块与合法图片。
- 工具降级与配对：`custom`、`namespace`、`tool_search` 客户端工具降级为标准 `tool` 并在响应侧还原；函数调用与结果按调用 ID 配对为 `tool_use` 与紧邻 `user` 消息首部的 `tool_result`，孤儿项自动裁剪。

## 模型与请求策略

模型名依次经过 Key 重定向、分组映射和提供商映射，可请求列表取分组策略与当前提供商能力的交集。Bedrock 和 Vertex 的供应商模型标识可与客户端 Anthropic 名称不同，计费模型可由价格配置单独指定。

模型名称与通用候选来自[统一模型目录](model_catalog_and_marketplace.md#model_catalog_resolution)。提供商白名单为空时允许任意型号（格式、认证与协议仍各自检查），默认测试型号用于探测请求。

通用请求策略（开关来自全局运行设置、分组或提供商 extra，分层分工见[网关策略控制](../domains/gateway_policy_controls.md)）：

| 分组策略字段 | 可选值与默认值 | 控制目标 | 处置语义与优先级 |
| --- | --- | --- | --- |
| `anthropic_fast_policy` | `filter`（默认）、`follow_request`、`force_fast`、`block` | Fast Mode（`fast-mode-2026-02-01` beta 头与 `speed: "fast"`） | 覆盖常规、直通、Bedrock、Vertex 与兼容平台 `anthropic_messages`：`block` 返回本地 `400`，`filter` 与 Key `force_off` 全通道移除 beta 头与 `speed`（含提供商覆写）；`force_fast` 与 Key `force_on` 仅在支持该能力的官方 API Key 通道注入 |
| `anthropic_context_1m_policy` | `pass`（默认）、`filter`、`block` | 1M 上下文（`context-1m-2025-08-07` beta 头） | 覆盖常规、直通、Bedrock、Vertex 与兼容平台 `anthropic_messages`：`pass` 放行，`filter` 全通道移除对应 beta 头（含提供商覆写），`block` 返回本地 `400` 拒绝 |

- 推理与内容：保持 thinking、tool use、图片和长上下文在协议转换中的完整性。四个文本入口均对客户端推理档位执行分组映射、上限或拒绝；`xhigh` 与 `max` 转换后保持独立，原始档位和实际转发档位分别记入用量，计价规则见[路由与结算](../domains/routing_and_billing.md)。
- 缓存与附加策略：支持分组级 prompt caching 断点管理、写入模式切换与 TTL 覆写（见 [Claude 提示词缓存策略](#claude_cache_ttl_policy)），以及可选 web search 模拟、Claude Code 客户端约束、metadata/header 策略和长上下文计价。

<a id="claude_cache_ttl_policy"></a>
### Claude 提示词缓存策略

网关统一管理 Claude 提示词缓存断点与生命周期，覆盖原生 Messages、直通、Bedrock、Vertex、跨协议转 Anthropic、兼容平台托管 Claude（OpenCode、OpenAI 兼容）及 `/v1/messages/count_tokens` 与 `:countTokens`。

| 配置项 | 可选值与默认值 | 作用与优先级 |
| --- | --- | --- |
| 分组 `anthropic_cache_breakpoint_policy` | `passthrough`（默认）、`converted_only`、`inject_if_missing`、`rewrite` | 控制断点管理范围：`converted_only` 仅对跨协议转换请求（Responses/Chat/Gemini 转 Anthropic）补全缓存断点；`inject_if_missing` 仅在客户端原本未携带 `cache_control` 时补充；`rewrite` 重写消息或全部断点 |
| 分组 `anthropic_cache_breakpoint_mode` | `explicit`（默认）、`top_level` | 断点写入方式（`passthrough` 时不生效）：`explicit` 在 `tools`、`system` 与 `messages` 上写入块级断点（兼容性最好，支持 Bedrock 及兼容中继）；`top_level` 写入顶层自动缓存 `cache_control` 并占用 4 个断点配额中的 1 槽 |
| 分组 `anthropic_cache_ttl_policy` | `follow_request`（默认）、`5m`、`1h` | 控制已有及新写入 `ephemeral` 断点的生命周期。设为 `5m` 或 `1h` 时优先于 API Key 级 `force_claude_1h_cache`；设为 `follow_request` 时沿用 API Key `force_claude_1h_cache` |
| API Key `force_claude_1h_cache` | `false`（默认）、`true` | 仅当分组 `anthropic_cache_ttl_policy = follow_request` 时生效，将请求中已有的 `ephemeral` 断点改写为 `"ttl": "1h"`，不额外合成断点 |

执行顺序与边界规则：

- 断点线格式：新写入的断点默认使用省略 `ttl` 的 `{"type":"ephemeral"}`。有效 TTL 动作为 `5m` 时删除 `ephemeral` 断点上的 `ttl` 字段（匹配 Anthropic、Vertex、各版本 Bedrock 与兼容中继的通用 5m 默认值）；有效动作为 `1h` 时写入 `"ttl": "1h"`。
- 显式断点布局：`explicit` 模式依次在 `tools`、`system` 与末尾可缓存 `messages` 块放置断点，跳过 `thinking`、`redacted_thinking` 与空白文本块，遵守 4 断点上限与混合 1h/5m 前缀排序规则。
- 顶层自动断点：`top_level` 模式在根对象写入 `cache_control`，同样计入 4 槽断点上限。
- OAuth 伪装协同：Anthropic OAuth 伪装在策略执行前注入系统与工具断点；策略层按伪装前客户端是否自带 `cache_control` 判定 `inject_if_missing` 与 `rewrite`。
- 模型与平台资格：按最终映射后的上游模型与原厂归属（含 `reference_model` 继承的签名规则与家族身份）判断资格；配置了 Claude `reference_model` 的自定义中继别名同样命中分组缓存断点与 TTL 策略。
- 非 Claude 家族与旧型号兼容：GLM、Kimi、DeepSeek、MiniMax、Qwen Thinking 等原样回传家族及 Kimi、Zhipu、DeepSeek 等非 Claude 平台保留原 `cache_control`；Bedrock 与分组兼容预处理在策略之后按型号能力剥离旧型号不支持的 `ttl` 字段。
- 认证快照下发：分组缓存策略与 Key 级 `force_claude_1h_cache` 随认证快照下发（见[提供商调度与缓存一致性](../architecture/provider_scheduling_and_cache.md#认证快照)）。
- 分档计费：严格按上游实际返回的 `5m` / `1h` 写入用量分档结算，不改写响应或内部计费桶；`1h` 按 `5m` 费率计费需在共享价格配置中设单价（见[缓存写入分档](../domains/routing_and_billing.md#cache_write_pricing)）。
- 历史兼容字段：`usage_logs.cache_ttl_overridden` 列仅作历史只读展示，新请求固定为 `false`。

<a id="bedrock_region_routing"></a>
### Bedrock 模型与来源区域

Bedrock 先执行提供商模型映射，再解析区域。已登记的 Claude 基础模型或完整推理 ID 按精确推理 ID、来源区域与 `aws_force_global` 解析目标：

| 规则 / 场景 | 区域与模型 ID 解析行为 |
| --- | --- |
| 禁止推断前缀 | 不可按 `ap-`、`us-` 拼接或由相邻型号推断。支持日本/澳大利亚地域推理的型号在大阪、墨尔本分别使用 `jp.`、`au.`；旧型号可能仍用带独立区域限制的 `apac.` |
| 未开启 `aws_force_global` | 默认别名与地域预设仅使用当前来源区域已核实的地域推理；在已核实支持单区域调用的来源区域保留手动裸基础 ID；无有效目标时不自动回退至全球或其他地域 |
| 开启 `aws_force_global` | 仅选择支持当前来源区域的 `global.` ID；HTTP 端点与 SigV4 签名始终使用提供商 `aws_region`（空值默认 `us-east-1`），推理范围与签名区域互不混淆 |
| GovCloud 隔离 | GovCloud 的精确 ID 与来源区域单独核对，商业区域规则与全局推理均不适用 |
| 未收录与自定义 ARN | 未知完整供应商 ID、其他平台模型与自定义 ARN 按手动值透传上游验证；不迁移旧数据，不兼容历史错误的 `-v1` 写法，合法版本与日期后缀保持原样 |

诊断与运行时执行边界：

- 核验表与三类诊断：规则表维护于 `backend/internal/upstream/bedrock/model_routing.go`（附来源 URL 与核对日期），严格区分「已确认不支持」「来源区域未收录」「文档未给出精确地域 ID」，不将未核实信息报成官方不支持，也不自动合成 ID。
- 共享解析结果：调度、可请求模型列表、正式 Bedrock 转发与管理端提供商测试共用同一解析结果；无有效路由的提供商在模型筛选阶段排除，不影响同组其他有效提供商。
- 测试与二次校验：管理员测试展示具体模型与来源区域诊断，仅在该区域已支持全局时提示开启强制全局；请求路径二次校验失败时不调上游、不标凭据失效、不重试，返回脱敏标准错误（静态校验不替代 AWS IAM、SCP 与模型权限检查）。

<a id="claude_billing_fingerprint"></a>
### Claude 请求指纹

网关联合 `User-Agent`、`x-anthropic-billing-header`（`cc_entrypoint`）、必需头、`metadata.user_id` 与系统提示词识别 Claude Code 请求（准入见[网关策略控制](../domains/gateway_policy_controls.md#认证与隐私)）：

| 形态值 | `User-Agent` 特征 | `cc_entrypoint` 特征 |
| --- | --- | --- |
| `cli` | `(external, cli)`、`(external, ssh-remote)`、`(external, local_projects)` 或裸 `claude-cli/<major>.<minor>.<patch>` | `cli`、`ssh-remote`、`local_projects` |
| `desktop` | `(external, claude-desktop*)`、`(external, local-agent*)`、`(external, claude-coworker*)` | `claude-desktop`、`claude-desktop-3p*`、`local-agent*`、`local_agent`、`claude-coworker`、`claude-coworker-terminal` |
| `vscode` | `(external, claude-vscode)`、`(external, vscode)`、`(external, *jetbrains)` | `claude-vscode`、`vscode`、`jetbrains`、`claude-jetbrains` |
| `sdk` | `(external, sdk-cli)`、`(external, sdk-ts)`、`(external, sdk-py)` 或含 `agent-sdk/<ver>` | `sdk-cli`、`sdk-ts`、`sdk-py`、`sdk` |
| `other` | 其他符合 `[a-z][a-z0-9_-]{0,47}` 的官方外部或内部入口标记 | `claude-code-github-action`、`mcp`、`bench`、`claude-security`、`remote*`、`claude-in-slack`、`claude-in-teams` 及其他合法入口标识 |

校验与出站指纹同步规则：

- 基线版本与跨信号一致性：生产默认 CLI 版本与手动覆盖最低兼容版本独立维护。OAuth 用量查询优先使用提供商指纹，缺失时跟随运行时 CLI 版本。`User-Agent` 子形态与 `cc_entrypoint` 同时给出明确类别但不一致时判为伪造；`cc_entrypoint=unknown` 时由 `User-Agent` 决定形态。
- 缓存指纹格式净化：OAuth 提供商缓存指纹仅接受 `<product>/<major>.<minor>.<patch>`，拒绝本地构建后缀、超长值与主版本异常的哨兵值；历史非法缓存值在读取时修正并保留原 `ClientID`。
- 无计费块系统提示词：客户端设 `CLAUDE_CODE_ATTRIBUTION_HEADER=0` 省略计费归因块时，校验器除匹配官方短提示词模板外，还识别多段官方系统提示词的固定首段前缀。
- Auto mode 安全监视器：兼容旧版 `## HARD BLOCK` 标题布局与带 `<category>` 标签的 `**HARD BLOCK**` 布局，扫描全部文本 `system` 块校验固定前缀、最小长度与全套结构标记，允许前后附带独立会话上下文块。
- `cc_version` 与后缀同步：Messages 和 CountTokens 的 OAuth 出站 `x-anthropic-billing-header` 中 `cc_version` 须与最终 UA 一致（开启伪装取运行时 CLI 默认头或合法版本覆盖，普通转发取提供商缓存 UA）。
- 指纹后缀重算：同步版本时由版本与首条用户消息幂等重算 3 位十六进制指纹后缀，在构造最终出站正文前完成且不改动用户消息。

## 配额、调度与错误处理

### 资格筛选与配额

- 候选筛选：提供商依次通过状态、分组、模型、endpoint、凭据、限流与并发检查。粘性会话优先复用原提供商，在提供商失效、模型限流或策略变化时丢弃旧绑定并重选。等待队列只等待可恢复的并发或限流条件，永久性凭据错误直接返回。
- 配额与倍率：API Key 与 Bedrock 支持本地提供商配额和亲和策略；上游用量/配额、优先级与近期错误可参与资格或调度，但与用户余额、订阅无关。Anthropic 不采集上游站点倍率，本地 `rate_multiplier` 仅用于结算。
- 跨平台同组：Antigravity 提供商可与 Anthropic 提供商在同一分组参与调度，无需额外开关，见[上游提供商能力矩阵](upstream_provider_matrix.md#跨层约束)。

### 错误分类与诊断

| 错误 / 阶段 | 分类、冷却与换号行为 |
| --- | --- |
| 凭据快过期或刷新失败 | 请求前优先刷新快过期凭据；刷新失败更新提供商错误状态并同步调度快照 |
| `401` / `403` | 区分令牌失效、权限不足与 beta/模型拒绝 |
| `429` | 区分提供商级、模型级与共享容量限流并分别记录冷却窗口 |
| 可重试 `5xx` 与网络错误 | 仅在响应未向客户端输出前切换其他提供商 |

- 错误脱敏与策略：最终错误先经平台分类，再应用[网关错误响应策略](gateway_error_policy.md)。上游错误正文、凭据、内部 project/region 与上游标识默认不返回客户端。
- 排查入口：按 request ID 关联 requested/upstream model、提供商 attempt、令牌刷新、代理/TLS 路由、限流恢复时间与结算记录。

<a id="anthropic_native_execution"></a>
## 平台执行边界

- 协议与转换归属：Anthropic 报文、Beta 常量与 thinking/tool 字节修复归 `protocol/anthropic`；跨协议转换与原生信封解封归 `protocol/convert` 与 `protocol/codec/*`；客户端 UA 解析归 `gateway/clientmeta`。
- 平台与凭据归属：`provider.anthropic.claude_cli_version`（进程初始化解析一次）、默认 Header、指纹常量、Beta 白名单与请求构造归 `upstream/anthropic`；Claude 令牌读写与刷新协调归 `provider`。
- Bedrock 隔离：签名、区域与 AWS EventStream 隔离在 `upstream/bedrock`，与 `upstream/anthropic` 互不引用。
- 直通与标准恢复分离：API Key 直通路径与标准路径的恢复策略独立，API Key 直通不做 400 请求体降级，也不触发上游接受回调。
- 指纹存储兼容：Redis 的 `fingerprint:` 与 `masked_session:` 键格式、TTL、UA 升级与遮罩规则保持向后兼容。
- 流缓冲与重试窗口：流处理池化复用 64 KiB Scanner 缓冲，提取 usage 前归一化兼容 `cached_tokens` 别名；输出层分别记录 HTTP 提交与正文交付，仅发心跳时保留重试窗口（见[SSE 保活](../architecture/gateway_request_lifecycle.md#sse_keepalive)）。
- 关停排空：进程停止时等待在途同步尝试释放响应体，超时时不报告已排空。
- Thinking 协议族分类：模型按路由解析结果（含 `reference_model` 继承的编码规则与目标家族）分为官方严格校验（预过滤时 `thinking` 校验非空 `signature`、`redacted_thinking` 校验非空 `data`）、第三方原样回传与未知模型保守处理三支。
- OAuth 工具名还原：响应与 SSE 侧仅对非空映射的 `tool_use.name` 还原混淆名称，保持 `thinking` 与 `signature` 字节原样不变。
- Vertex 与执行回报：Vertex 交换使用 `upstream/vertex` 与 `upstream/internal/googleauth`，缓存协调见[Vertex 服务账号与对象流](gemini_upstream.md#vertex_service_account_execution)。
- 执行结果语义：单次执行独立上报已观测用量（含明确零值）、语义输出、终态与旧版 TTFT，结算资格由完成器按入口规则判断。

相关文档：[网关请求生命周期](../architecture/gateway_request_lifecycle.md)、[提供商调度与缓存一致性](../architecture/provider_scheduling_and_cache.md)、[提供商维护](../operations/provider_maintenance.md)。
