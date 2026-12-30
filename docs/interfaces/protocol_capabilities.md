# 统一协议能力

本文定义提供商的原生协议集合、分组的客户端准入和单步转换配置。平台认证、载荷转换、模型和媒体资格见各平台文档。

<a id="protocol_catalog"></a>
## 能力目录

26 项协议能力目录由后端单一数据源维护。管理员接口 `GET /api/v1/admin/protocol-capabilities` 返回 `protocols`、`providers`、`groups` 和 `auxiliary_operations`：

- `providers`：按平台、类型和认证方式列出原生协议选项。
- `groups`：单元素数组，包含一个不带 `platform` 的通用 profile，列出所有分组可用入口、默认集合、转换目标和默认映射。`defaults` 只含 Messages、Responses、Chat 三个文本入口，`default_fallbacks` 为 `{}`。
- `probe_protocols`：来自提供商测试能力，包含 Messages、Responses、Chat Completions、Gemini GenerateContent、SystemOne 和图片生成。探针协议下拉取它与分组当前 `allowed_protocols` 的交集，并提供「自动」选项；Compact 等专项测试不在此集合中。
- 只读共享：目录不含凭据，前端共用该只读结果，不维护独立平台白名单。

Responses WebSocket 的客户端许可在分组协议控制中设置，提供商协议集合声明上游能力；连接方式和在线调参见 [Responses 长连接与在线参数](openai_upstream.md#responses_ws_runtime)。

- 契约稳定性：提供商与分组共用协议 ID；路由门禁与目录展示复用同一份 HTTP 方法、路径、别名与 WebSocket 声明。内部路由元数据不对外返回，协议 ID、JSON 字段与持久化格式保持稳定。
- 路由校验与表单默认值：路由层仅规范化别名前缀，文本入口按原生错误格式校验（Compact 在 Responses 子路径后检查）。新建分组按目录初始化默认准入与转换，编辑保留显式空集合，目录不可用时禁止提交分组。

### 客户端协议控制项（25 项）

| ID | 界面名称 | 主要入口 | 候选提供商的适配器范围 |
| --- | --- | --- | --- |
| `anthropic_messages` | Anthropic Messages | `POST /v1/messages` | 现有的十一个文本平台 |
| `openai_responses` | OpenAI Responses | `POST /v1/responses` | 现有的十一个文本平台 |
| `openai_chat_completions` | Chat Completions | `POST /v1/chat/completions` | 现有的十一个文本平台 |
| `gemini_generate_content` | Gemini GenerateContent | `POST /v1beta/models/{model}:generateContent`、`:streamGenerateContent` | 现有的十一个文本平台 |
| `systemone` | SystemOne | `POST /v1/systemone` | Jev、OpenCode |
| `openai_embeddings` | Embeddings | `POST /v1/embeddings` | OpenAI |
| `openai_images_generations` | Images 图片生成 | `POST /v1/images/generations` | OpenAI、Grok、Gemini |
| `openai_images_edits` | Images 图片编辑 | `POST /v1/images/edits` | OpenAI、Grok、Gemini |
| `grok_videos_generations` | 视频生成 | `POST /v1/videos/generations` | Grok |
| `grok_videos_edits` | 视频编辑 | `POST /v1/videos/edits` | Grok |
| `grok_videos_extensions` | 视频扩展 | `POST /v1/videos/extensions` | Grok |
| `grok_tts` | 语音合成 TTS | `POST /v1/tts` | Grok |
| `grok_stt` | 语音识别 STT | `POST /v1/stt` | Grok |
| `grok_custom_voices` | 自定义声音 | `/v1/custom-voices` 和它的子资源 | Grok |
| `grok_voice_realtime` | 实时语音 | `GET /v1/realtime`，WebSocket | Grok |
| `openai_responses_websocket` | Responses WebSocket | `GET /v1/responses`，WebSocket | OpenAI、Grok |
| `openai_responses_compact` | Responses Compact | `POST /v1/responses/compact` | OpenAI；Grok 使用现有的兼容实现 |
| `openai_alpha_search` | Alpha Search | `POST /v1/alpha/search` | OpenAI、DeepSeek |
| `deepseek_search` | DeepSeek Search | `POST /v1/tools/search` | DeepSeek |
| `deepseek_fetch` | DeepSeek Fetch | `POST /v1/tools/fetch` | DeepSeek |
| `deepseek_ocr` | DeepSeek OCR | `POST /v1/tools/ocr` | DeepSeek |
| `deepseek_tts` | DeepSeek TTS | `POST /v1/tools/tts` | DeepSeek |
| `deepseek_asr` | DeepSeek ASR | `POST /v1/tools/asr` | DeepSeek |
| `grok_web_search` | 网页搜索 | `POST /v1/web_search` | Grok |
| `grok_x_search` | X 搜索 | `POST /v1/x_search` | Grok |

- 适配器范围列表示候选提供商与转换器的实际支持范围，所有分组均可配置这些入口；开放入口不会自动产生可用提供商。
- 图片生成与编辑分开控制，视频生成、编辑和扩展分开控制；HTTP 与 SSE 共用所属协议控制项，Responses WebSocket 因独立传输和会话要求单独控制。
- 无 `/v1` 前缀别名、`/backend-api/codex/*` 别名和 `/antigravity/*` 强制平台入口映射到相同协议 ID，不增加控制项；`POST /v1/videos` 归入视频生成。

### 上游专用协议（1 项）

以下一项仅出现在提供商原生支持集合中，无公共客户端 URL，与上述 25 项合计组成 26 项能力目录：

| ID | 界面名称 | 实际的上游接口 | 适用的提供商 |
| --- | --- | --- | --- |
| `qoder_chat` | Qoder 原生对话 | Qoder COSY 的 `agent_chat_generation` SSE 接口 | Qoder Cosy |

- 平台变体归属：Antigravity 对 Google 内部接口的封装归入 `gemini_generate_content` 平台适配，无单独复选框；Bedrock、Vertex Anthropic 等认证与端点变体同理归入对应协议族。

<a id="account_native_protocols"></a>
## 提供商原生集合

提供商负责历史字段转换、缺省值与原生协议保存校验；选路阶段基于脱敏提供商快照与分组协议策略做纯函数匹配：

- 纯计算约束：候选解析不读取凭据、配置或请求 Context，每次判断重新计算，显式空集合不被默认值补齐。Key 和分组映射先于此步骤，权限、资金检查和重试按既定顺序执行。
- 模型与协议解析：单次尝试同时确定提供商一跳模型映射与目标协议。按模型声明协议的提供商（如 OpenCode）先按最终模型收窄可用协议再匹配转换规则；其余提供商所有模型共用已启用协议。
- `credentials.upstream_protocols` 校验：原生协议 ID 数组，空数组表示不再承接新调用。创建、编辑、复制、导入和批量编辑共用校验，拒绝重复、未知或认证方式不支持的项，失败返回 HTTP 400 / `UPSTREAM_PROTOCOLS_INVALID`。
- 批量原子更新与连接方式：批量更新先验证全部提供商，再经单条 SQL 原子写补丁。显式协议集合在旧 WS 桥接配置转换前完成类型、重复项和选项校验；连接方式的完整保存、批量更新和 Extra 按键更新共用枚举校验，非法值写入前报错。
- 自定义 `api_base_urls`：支持 `chat_completions`、`anthropic`、`responses` 键（OpenCode 另有 `gemini`、`systemone`），与原生协议集合独立编辑。
- 旧地址迁移：Kimi、Zhipu、DeepSeek、MiniMax 旧配置中的固定协议 `base_url` 迁入对应地址槽，顶层 `base_url` 继续用于模型同步与用量查询。

OpenAI API Key 图片流模式：

- `credentials.images_generations_mode` 与 `credentials.images_edits_mode` 分别声明生成和编辑端点接受的模式：`non_streaming`、`streaming`、`both`（默认 `both`）。模式配置不开启协议，关闭协议时已保存模式保留。
- 创建、编辑、批量更新、复制和导入共用校验，非法枚举或不适用提供商类型返回 `IMAGE_STREAM_MODE_INVALID`。两个字段按独立顶层键合并，批量修改生成模式不覆盖编辑模式。
- 客户端 `stream` 决定返回 JSON 或 SSE：选中提供商原生支持则直用，否则网关自动双向转换（属 Images 协议内部处理，不受分组 `protocol_fallbacks` 控制）。
- 平台差异：OpenAI OAuth 继续使用 Responses 图片工具适配，Grok 使用自有媒体执行器，见 [图片结果回填与模式转换](openai_upstream.md#images_url_backfill)。

各平台原生协议如下：

| 平台与认证类型 | 原生协议 |
| --- | --- |
| OpenCode API Key | 按模型声明的 Messages、Responses、Chat、GenerateContent 或 SystemOne（见 [OpenCode 上游](opencode_upstream.md#opencode_routing)） |
| Jev API Key | SystemOne（同步文本、图片决策及 Box 定位；图片和 Box 需显式实验启用头） |
| OpenAI API Key | Responses、Chat、Embeddings、Images 生成与编辑、Responses WebSocket、Compact、Alpha Search（无 Messages 原生项） |
| OpenAI OAuth | Responses、WebSocket、Compact、Alpha Search（PAT 无 Alpha Search；无 Messages 原生项） |
| Grok | HTTP Responses、Chat、Images、视频和 Voice（WebSocket、搜索和 Compact 为转换入口） |
| Kimi、Zhipu、DeepSeek、MiniMax API Key | Messages 和 Chat；Kimi、DeepSeek 与 MiniMax 另有 Responses；DeepSeek 另有 Alpha Search 与 Search / Fetch / OCR / TTS / ASR 五个独立工具端点 |
| Gemini（OAuth、API Key、Vertex SA）、Antigravity OAuth | GenerateContent（Antigravity API Key 和历史 `upstream` 类型无可用协议） |
| Qoder | 专用 Chat（`qoder_chat`） |

<a id="group_protocol_routes"></a>
## 分组准入与转换

分组配置含 `allowed_protocols`（空数组关闭全部新入口）、`protocol_fallbacks`（缺键=按目录自动转换，`[]`=仅原生，非空=限定有序目标）与 `responses_image_policy`。

内部执行计划同时保留客户端协议、业务操作和上游协议。业务操作决定请求、任务、会话或资源的处理边界。Gemini 的生图与编辑根据候选模型和参考图判定，Images 使用 Responses 工具时仍属于生图。业务操作不增加分组配置项。

候选路由按以下顺序解析：

1. 优先尝试候选提供商已启用的原生协议。
2. 否则选择第一个可执行且允许的单步转换目标（须在提供商启用，且存在对应平台和认证方式的单步转换器；转换目标无需同时开放为客户端入口）。
3. 找不到可行路线的候选在评分前排除，换号时重新解析；转换后模型、额度、媒体资格、WebSocket 模式和会话约束照常生效。

- 单步文本转换：支持转换及自动顺序以目录 `fallback_targets` 为准，管理员可缩小集合、调序或关闭，但仅支持一步转换。同分组不同候选可解析出不同目标协议（如 Chat 请求在 OpenAI 原生处理、Anthropic 转 Messages、Gemini 转 GenerateContent）。
- 同协议工具适配：Responses HTTP 与 WS HTTP 桥命中仅支持普通函数的上游时，就地降级并还原 `custom`、`namespace`、`tool_search`，其余字段与流事件原样透传（见[工具适配](../architecture/protocol_conversion.md#tool_adaptation)）。
- [生图转换](../architecture/protocol_conversion.md#image_conversion)：Images 生成与编辑可转 Gemini GenerateContent。Gemini 显式指定输出模态时，列表中包含 `IMAGE` 才进入生图路线。省略模态时，`imageConfig` 表示生图，否则依据候选目标协议和映射后模型的属性，仅在明确只输出图片时补判。输入带图本身不构成生图意图，计数动作不参与。
- 生图基础资格按已选入口、上游协议和最终型号解析。必须确认图片输出，编辑和重绘还要求允许图片输入。未声明可选限制时保留候选，已声明的操作集合和数量上限必须满足。目录按至少一张输出、编辑至少一张输入评估，实际请求按所选参考图数量复核。生图探针校验单张生成资格。
- Gemini 生图按实际参考图选择 OpenAI API Key 或 Grok 的 Images 生成或编辑，也可直接使用 OpenAI OAuth 的 Responses 图片工具。允许列表中的 Responses 只在该 OAuth 图片路线或普通文本转换中适用。缺键自动发现新增路线，显式空数组维持原生限定。
- [OAuth Images](../architecture/protocol_conversion.md#hosted_images) 和 [OpenAI、Grok WS](../architecture/protocol_conversion.md#responses_bridge) 可转 HTTP Responses。
- [Grok 搜索、Compact 与 PAT Alpha Search](../architecture/protocol_conversion.md#special_operations) 的转换目标为 HTTP Responses。
- 跨提供商切换约束：选中后按解析路线执行，换号后重验模型和路线。`previous_response_id`、WebSocket 会话、签名及已开始的流会限制跨提供商切换。

`responses_image_policy` 与 Images 入口互相独立，分组设置优先，作用于客户端 Responses 和 WebSocket，不影响 Images 内部生成的 Responses 请求：

| 策略值 | 行为 |
| --- | --- |
| `inherit` | 沿用提供商和全局设置 |
| `enabled` | 条件满足时注入桥接 |
| `disabled` | 不主动注入，允许客户端自带图片工具 |
| `block` | 使用现有工具剥离 |

关闭生成入口后，已有视频任务的读取、下载和删除权限保持不变；自定义声音子资源归属声音协议。辅助操作归属如下：

| 操作 | 管理方式 |
| --- | --- |
| `/messages/count_tokens` | 归属 Messages，按平台原有支持情况或本地估算 |
| `/responses/input_tokens` | 归属 Responses，按原有端点能力限制 |
| Gemini `:countTokens` | 归属 Gemini GenerateContent，按候选目标协议转发上游计数、走本地估算，或在 Bedrock 与 Qoder 上返回 404 |
| 原生 V2 压缩、HTTP continuation | Responses 独立能力设置，不算新协议 |
| Responses 图片工具 | 使用上文 `responses_image_policy` |
| `/models`、`/usage` | 本地模型和用量接口，按现有认证权限处理 |
| 视频状态和内容查询 | 按已创建任务归属和供应商绑定处理 |
| 自定义声音读取、修改、删除、音频下载 | 归属自定义声音协议及其资源权限 |

<a id="client_usage_cache"></a>
## 客户端用量与缓存

每次上游尝试独立采集用量；客户端响应、使用记录和结算共用同一次成功尝试的归一化用量，粘性会话换号不改变普通输入与缓存读取归类。完成快照在采集时绑定输入口径。含缓存的总输入只拆分一次，原生分桶单独保留，不从客户端协议或提供商名称推算。各协议输入桶口径如下：

| 协议 | 输入与缓存字段口径 |
| --- | --- |
| Anthropic Messages | `input_tokens` 仅含普通输入；缓存读写分放 `cache_read_input_tokens` 与 `cache_creation_input_tokens`（分档明细在 `cache_creation`） |
| OpenAI Chat / Responses | `prompt_tokens` / `input_tokens` 包含普通输入、缓存读取与缓存写入三桶之和 |
| Gemini | `promptTokenCount` 包含三桶之和，`cachedContentTokenCount` 映射缓存读取（流式与非流式一致，不单独暴露缓存写入） |

- 用量证据独立保存计数、输入口径和字段状态。Messages 和 Responses 读取器区分缺失、非法与有效上报，显式零值属于有效上报。无效尾帧不覆盖之前有效证据。状态只供内部观测，不改变计价单位、金额计算或客户端字段。
- 转换求和与强制 TTL：跨协议转换只相加一次，缓存写入总量与 TTL 分档不重复计数；强制覆盖缓存 TTL 时以正数 `cache_creation_input_tokens` 为权威总量，缺失正数总量才取非负分档之和。
- OpenAI Responses 提示缓存：原生路由保留 `prompt_cache_options` 和内容块上的 `prompt_cache_breakpoint`，显式缓存 TTL 被上游拒绝时兼容重试保留该语义。
- Responses 缓存写入计费：读取 `input_tokens_details.cache_write_tokens_details` 的 `30m` 与 `12h` 计数交由[缓存写入分档](../domains/routing_and_billing.md#cache_write_pricing)归档；外层写入总数为 0 时由正数分档之和回填。
- Responses 缓存写入输出：合成客户端报文时仅在 `30m` 与 `12h` 均非负且相加等于外层总数时输出 `cache_write_tokens_details`；流式合并保留已观测分档，终态明确全零时按既有规则清空或保留整份快照。
- OpenAI 兼容别名：支持标准嵌套明细与顶层别名（含 DeepSeek `prompt_cache_hit_tokens`、`prompt_cache_miss_tokens`）；标准嵌套优先，显式零不替换，未报告数不估算。
- 转换读取器合并：计费累加器与客户端输出解码器共用严格无重名键 JSON 校验与归一化规则；仅含输出数的尾帧保留既有输入与缓存计数，OpenAI 全零快照清空旧值，Responses 终态优先取内嵌 `response.usage` 并补齐未报项。
- 图片桶与容错：OpenAI 结算快照与客户端输出用量均保留图片输入、输出桶；图片明细缺失沿用已有观察、显式零更新对应桶，hosted image 明细仅补同一 envelope 的零图片计数，畸形或重名键 JSON 不更新快照。
- 跨协议透传与尾帧：Messages 转 Chat 保留缓存写入总数，转 Responses 按上述双键之和规则输出明细；Chat 流式转换按 `stream_options.include_usage` 控制尾帧，SSE 汇总 JSON 仅在已有观测可补齐终态用量时修补计数。

## 上游响应模型观测

管理员用量记录在响应改写之前按上游原始响应格式采集模型名，覆盖 8 个适用平台的原生、透传和转换分支：

| 协议或平台 | 采集字段与时机 |
| --- | --- |
| Responses | JSON `model`、流式 `response.model`；原生 V2 压缩随 Responses 处理；旧版 Compact 仅在响应含模型声明时采集，标准 `response.compaction` 无模型字段留空 |
| Responses WebSocket | 连接池、透传、HTTP 桥接和 Grok 兼容路径每轮单独保存观测 |
| Chat | 顶层 `model` |
| Messages | `model`、`message_start.message.model` |
| Gemini / Bedrock / Vertex / Antigravity | Gemini `modelVersion`；Bedrock 在 EventStream 解码后读取；Vertex 复用对应原生协议；Antigravity 在内部响应解包后读取 |
| SystemOne | 响应模型恢复之前采集顶层 `model`，缺失或非法用量仍可交付答案（见 [Jev 用量与价格](jev_upstream.md#systemone_usage)） |
| Qoder | 解包外层 SSE `body` 后采集首个非空内层 `model` 字段（转换前读取） |

Qoder 已在解包外层 SSE `body` 后将首个非空内层 `model` 写入 `UpstreamResponseModel`，转换后生成的客户端模型名不算观测结果。Realtime、Embeddings、独立搜索、媒体和计数接口不在采集范围。模型声明只反映直接上游返回的身份，无法据此确定中转背后实际运行的模型。

## 旧字段输入与升级切换

- 提供商兼容输入：历史 `api_protocol`、OpenAI 文本路由与工作负载字段仅在接收旧输入时转换，保存与导出统一用原生集合。旧缺省 `payg + chat_completions` 转为仅 Chat；Kimi、Zhipu、DeepSeek、MiniMax 新建默认启用全部原生项。
- 分组兼容输入：旧 `allowed_client_protocols` 仅修改文本入口，旧媒体开关仅作兼容输入且响应不返回；数据库保留派生布尔镜像供既有任务和计价读取。
- 分组保存校验：先校验原始协议集合（重复或未知项返回 HTTP 400 / `INVALID_ALLOWED_CLIENT_PROTOCOLS`），再合并受支持的旧字段补丁并校验转换目标与图片策略。
- 废弃字段与同步切换：旧分组 `platform`、`is_default`、按平台嵌套模型策略和标量转换目标明确返回 400。存量入口许可和转换限制由迁移保留，新建默认值不扩大已有分组开放范围；数据库、认证缓存和调度快照需一并切换，步骤见[部署与数据库迁移](../operations/deployment_and_migrations.md)。

相关文档：[提供商能力矩阵](upstream_provider_matrix.md)、[分组策略](../domains/gateway_policy_controls.md)、[调度缓存](../architecture/provider_scheduling_and_cache.md)。
