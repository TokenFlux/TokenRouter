# 协议转换与中间表示

本文记录协议转换的运行契约。方案取舍与切换验收见[协议转换为何采用单一 IR](../decisions/protocol_conversion_ir_refactor.md)，分组准入与路线表见[统一协议能力](../interfaces/protocol_capabilities.md#group_protocol_routes)。

线上流量经 `protocol/convert` 与 `protocol/codec/*` 完成跨协议转换、原生重放解封和同协议 Responses 工具适配，流控边界见[转发与流式输出](gateway_request_lifecycle.md#protocol_conversion_boundary)。

覆盖上游包括 OpenAI 兼容平台、Anthropic（含 Vertex 与 Bedrock）、Gemini（AI Studio、Code Assist OAuth、Vertex 与 OpenCode Gemini）、Antigravity 和 Qoder。

## 章节导航

- [中间表示与不变量](#ir_model)：核对消息结构、用量分桶或流事件顺序时读取。
- [文本协议映射](#text_protocol_mapping)：核对各协议的消息边界、工具配对与流式增量时读取。
- [图像生成与编辑](#image_conversion)：生图意图、IR 载荷、跨协议损失与交付边界。
- [托管图片工具](#hosted_images)：核对 OAuth 图片回执、恢复窗口与部分结算。
- [独立搜索与压缩](#special_operations)：核对搜索来源和 Grok 摘要重放。
- [Responses 兼容输入](#responses_bridge)：核对 Cursor 原文和 WebSocket 传输适配。
- [扩展机制与防滥用规则](#extension_mechanisms)：处理协议特有条目、未知字段或普查快照时读取。
- [信息丢失上报](#loss_accounting)：增改编码器取舍规则或语义摘要校验时读取。
- [上游方言能力](#dialect_capabilities)：按端点能力裁剪工具、推理预算或采样参数时读取。
- [转换引擎与管线](#conversion_pipeline)：跟进请求与流式转换步骤或输出标记时读取。
- [推理连续性](#reasoning_continuity)：维护 `trc1:` 信封、`CallMemory` 或原生路径重放时读取。
- [工具身份降级与还原](#tool_adaptation)：修改跨协议或同协议客户端工具适配时读取。
- [网关接线形态](#gateway_integration)：核对各上游协议族的合并入口、流控不变量或原生重放边界时读取。
- [新增协议步骤](#adding_a_protocol)：接入新协议编解码器与测试套件时读取。

<a id="ir_model"></a>
## 中间表示与不变量

`protocol/ir` 采用「消息加有序 `Part`」的单一规范结构，与供应商线格式解耦。单协议编解码器覆盖 `openai_chat_completions`、`anthropic_messages`、`openai_responses`、`gemini_generate_content`、Images 生成与编辑及仅用于上游侧的 `qoder_chat`。

| 核心结构 | 职责与结构约束 |
| --- | --- |
| `Request` | 承载模型、带外 `System`、有序 `Messages`、工具声明、`Namespaces`、采样与推理配置、结构化输出和会话标识 |
| `Message` | 取值 `system`、`developer`、`user`、`assistant`、`tool` 五种角色，保留消息内 `Parts` 原始顺序 |
| `Part` | 按 `Kind` 精确激活一个载荷分支（`text`、`reasoning`、`tool_call`、`tool_result`、`tool_reference`、`media`、`refusal`、`opaque`），assistant 或响应 `text` 可带 `ReplayToken`，各分支可附 `CacheMark` 与 `Extra` |
| `Response` | 承载响应标识、有序 `Parts`、归一化结束原因 `Finish`、客户端可见 `Usage` 和 `ServiceTier` |
| `Usage` | 保存互不相交的输入桶（新鲜 `Input`、`CacheRead`、`CacheWrite` 及 TTL 分档）和包含 `Reasoning` 的 `Output`，换算口径见[客户端用量与缓存](../interfaces/protocol_capabilities.md#client_usage_cache) |

`ir.Validate` 与 `ir.ValidateResponse` 约束 `tool` 消息只含 `tool_result`，其 `Content` 仅含 `text`、`media` 与专属于此处的 `tool_reference`；`ir.Link` 按时间序将结果关联至同 `CallID` 的前序调用。

流式响应在解码后统一表示为顺序化的 `ir.Event` 序列，`ir.ValidateStream` 强制执行以下七条不变量：

1. 首事件固定为唯一的 `response_start`。
2. 任意时刻最多打开一个 `Part`，块序号 `Index` 从 `0` 起连续递增。
3. `part_delta` 仅在对应 `Part` 打开期间发出，且增量字段与 `Part.Kind` 一致。
4. `part_end` 携带该 `Part` 的完整最终快照（全文、完整参数、推理分段与重放令牌）。
5. `usage` 事件仅出现在 `response_start` 之后，每次均携带按协议规则合并稀疏帧后的完整快照。
6. 全流恰好以一个 `response_end` 或 `error` 收尾，终态前所有已打开 `Part` 均已闭合，终态后无后续事件。
7. 上游异常中断时，`StreamDecoder.Close(cause)` 先闭合未完结 `Part`（工具调用标 `Incomplete: true`），再发出 `error`。

解码器按上游提供的索引或条目标识关联交错到达的增量。

- 并行工具顺序化：上游并行工具参数交错时，流解码器经 `ir.Sequencer` 缓冲非活动槽位事件，在当前 `Part` 闭合后按槽位升序释放。
- Responses 条目关联：优先按非空 `item_id` 关联槽位（兼容跨条目复用 `output_index` 或未声明 `output_item.added` 的前置空占位），并在 `response.completed` 终态快照中补齐未流式输出的条目。

<a id="text_protocol_mapping"></a>
## 文本协议映射

客户端编解码器解码请求、编码响应。上游编解码器编码请求、解码响应。两侧各自处理本协议的报文结构，`convert` 在两者之间处理方言、工具身份和重放令牌。

| 协议 | 解码到 IR | 编码上游请求时的约束 |
| --- | --- | --- |
| Messages | 同一 `user` 消息按连续的 `tool_result` 和普通内容切段，分别形成 `tool` 与 `user` 消息，保留段序 | 系统与开发者指令归入 `system`，合并相邻同角色轮次。工具结果放在调用后紧邻的用户轮开头，图片留在结果块内 |
| Responses | `instructions` 独立保留。连续的推理、可合并的助手消息与调用归入助手轮，连续的工具结果归入工具轮，保留条目 ID 和顺序 | 按顺序展开 `input`，区分条目 `id` 和配对用的 `call_id`。工具调用和结果须按种类与调用 ID 对应 |
| Chat Completions | 将 `reasoning_content`、正文、拒答与工具调用分开，兼容旧式 `function_call` 和 `function` 消息 | 跨协议设置推理历史策略时合并相邻助手轮，让推理和工具调用同轮。按调用顺序紧接工具回复，附件移到后续用户轮并标明归属 |
| Gemini GenerateContent | `model` 对应助手，用户轮中的 `functionResponse` 拆为工具结果。区分普通文本、`thought` 和各自携带的签名 | 指令归入 `systemInstruction`，连续结果按调用顺序配对，媒体作为同一用户轮的相邻部件。模型与流模式取自[客户端入口](../interfaces/gemini_upstream.md#gemini_protocol_dispatch) |
| Qoder | 仅用作上游，解码结构化调用和文本编码的工具调用 | 客户端须提交完整历史。状态字段、孤立结果和能力拒绝条件见[无状态历史](../interfaces/qoder_upstream.md#qoder_execution_boundary) |

目标协议要求的移位、重排、配对修复和附件迁移都按[原始坐标记账](#loss_accounting)。同协议直编保留本协议允许的结构，例如连续的 Chat 助手消息。跨协议默认值只在转换管线注入。

流式转换还要保留客户端拼接增量所依赖的信息。

- **Messages** 只给实际输出的块分配连续索引。签名在对应的 `content_block_stop` 前发出，异常时也先关闭活动块。
- **Responses** 的 `sequence_number` 连续递增。连续文本与拒答共用消息条目，每个内容块递增 `content_index`。工具参数增量省略 `name`，防止客户端合并时覆盖已有名称。
- **Chat** 按 `index` 跟踪调用，名称到达前暂存参数，后续空 ID 或空名称不能覆盖已有值。向客户端输出时首片声明身份，后续参数片仅携带索引和参数增量。
- **Gemini** 区分相邻批次重发和同名并行调用。已闭合调用收到补签时按上游 ID 更新绑定，重复前缀、缺失 ID 和尾帧处理见[流生命周期](../interfaces/gemini_upstream.md#gemini_stream_lifecycle)。

<a id="image_conversion"></a>
## 图像生成与编辑

| 环节 | 跨模块契约 |
| --- | --- |
| 输入 | Images JSON、multipart 文件和创作台临时素材直接形成 `ir.Request`。网关单独持有原始正文、Content-Type、上传标记与会话摘要 |
| 选路 | 请求仅携带无正文的生图意图与硬约束参与选号。按[协议准入](../interfaces/protocol_capabilities.md#group_protocol_routes)确认单个目标协议和最终模型 |
| 转换 | 每次尝试从原始请求或 IR 快照进行尺寸、比例与模型能力适配，保留独立的 mask、显式零值和有序参考图。二进制载荷只读借用，原生透传保留原报文 |
| 结果 | 图片结果沿用 `ir.Response`、`PartMedia` 与 `Usage`。任务直接消费已解码文件，HTTP 客户端使用自身的 JSON 或 SSE 编码器 |

- Gemini 准入只读取输出配置、角色与媒体元数据，跳过文本和内联数据。准入与完整解码共用[输出判定](../interfaces/protocol_capabilities.md#group_protocol_routes)和 IR 参考图选择规则。原生请求保留原文，跨协议执行才解码完整对话。
- 生图使用 `convert` 同步编码请求。单图转换使用最终结果输出，OAuth Images 使用[托管图片工具](#hosted_images)的渐进输出。输入校验、协议方言、`Loss` 和客户端编码共用 IR。每次尝试只复制可变参数，编码直接返回字节与 Content-Type，HTTP 读取器独立管理流、容量与交付。
- Images JSON 与 SSE 由 `protocol/codec/images` 解码为可借用原文的结果。完成事件按 ID 或内容去重，重复事件仍可更新用量。原生调用按客户端模式透传或改写，单图消费者验证文件后只交付一份 `ir.Response`。
- Gemini 多轮转 Images 按角色合并可见文本。当轮有图时按顺序保留全部参考图，否则继承最近一张模型成图。合并、未选历史图、尺寸近似及无法表达的可选参数按原始位置计入 `Loss`。图片输入数量只计算最终提交的参考图。
- 跨协议参考图支持上传文件、内联 data URL 与 `inlineData`。远程 URL、厂商文件 ID、蒙版、动画、指定多张和预览均须有兼容路线。转换不主动下载用户输入。上游输出 URL 走[隔离下载](../interfaces/openai_upstream.md#images_url_backfill)。
- Gemini 与 Images 之间的生图转换按最终图片交付。过滤预览、思考图和重复完成事件，保留真实 MIME、尺寸、质量及用量。Images 返回 Base64 或 data URL，Gemini 返回内联媒体。文本目标才将图片降级为 Markdown。
- 单图转换与创作台按文件实际格式检查尺寸和容器边界。Gemini 从首候选末尾选取有效非思考图，OpenAI 和 Grok 优先使用有效内联图片，缺失时可安全回填输出 URL。单图最多计一张，损坏文件不作为有效成图。
- 取得成图后，传输、解码、容量或交付失败均不得重新生图。网关将生成证据与交付、结算资格分别判断。单图转换取得有效结果后，即使上游未报告 token 用量也只提交一次结算。模型估算张数不能单独证明成图。
- 缓存读取仅在归一化时从包含缓存的输入中扣除一次，图片缓存为缓存读取的子集。创作台资金行为见[任务生命周期](../domains/creative_studio.md#creative_task_lifecycle)。

<a id="hosted_images"></a>
### 托管图片工具

OpenAI OAuth 的 Images 生成和编辑由 Responses 工具承载。请求沿用 `EncodeImageRequest`，由 Responses 编解码器识别预览、已完成条目和终态。`convert.HostedImages` 按一次尝试保留 `ir.ImageOutput`，由 Images 编解码器按客户端模式交付。HTTP 读取器管理容量、取消、保活和断连排水。

| 证据 | 对客户端和恢复的影响 |
| --- | --- |
| 心跳、未收齐的 SSE 事件、单独的 token 用量 | 不证明成图。是否重试仍取决于原错误分类和交付状态 |
| 预览图 | SSE 立即发送并保留原始索引。已开始交付就不能切号，预览不计成图 |
| 完整的 `response.output_item.done` 或 `response.completed` 含非空成图 | 即使尚在等待终态，也立即关闭同号和换号重试。异常中断只认完整帧，暂存证据本身不触发扣费 |
| 要求多图但只完成部分 | 按已完成张数提交一次，向客户端返回少图错误。已计数的流式部分失败保留完成结果，OAuth 的其他非流式失败不新增结算 |

- SSE 物理行可以混用 LF、CR 与 CRLF。传输异常只采信由空行结束的完整事件。读取到正常 EOF 时仍可接收最后一帧。Responses 的 `created_at` 允许小数，Images 按整秒返回。
- 终态有成图时，JSON 以该列表为准。SSE 先按终态顺序交付，再补入未重复的已完成条目。两次上报同一条目 ID 时以终态为准，事件还按图片内容去重，格式标记变化不增加张数。JSON 终态列表中不同 ID 的独立结果保留各自张数。
- 空终态后仍可接收完整的补发成图条目。已取得有效成图的终态忽略异常尾帧。只有创作台等显式启用中断恢复的消费者能从异常中断中接收完整帧。
- URL 模式的 JSON 每项只写 URL，SSE 同时提供 Base64 和 URL。每个 OAuth 完成事件可带同一份工具用量，整轮只计一次。客户端工具回执与归一化用量独立，完整合法的工具计数整体优先于普通 Responses 用量。
- GIF 校验、下载与主控模型规则见[图片与 GIF](../interfaces/openai_upstream.md#images_url_backfill)。请求和响应的取舍按[实际派发](#loss_accounting)记录。

<a id="special_operations"></a>
## 独立搜索与压缩

- 独立搜索用 `ir.SearchRequest` 表达查询和工具选项，`ir.SearchOutput` 分开保存回答与来源。Grok Web 和 X 搜索只允许工具来源或引用中出现的 URL，回答中的结构化结果只能补充已验证来源。X 搜索保留账号、时间与显式关闭的媒体理解选项。独立搜索按条目解码，异常的推理、工具或引用条目不影响其他有效来源。
- PAT Alpha Search 将命令、设置和近期输入按各自的上限编入提示，发生截断时分别记录 `search_input_truncated`。优先拼接 SSE 文本增量，缺失时取终态正文。引用在全流去重。独立搜索的计次规则由入口保留。
- Grok Compact 在已适配工具的历史后增加摘要消息。上游使用非流式 Responses 请求，禁用存储和工具调用，要求返回加密推理。响应经 IR 取最后一段有效密文，按顺序拼接可见摘要。缺密文时返回失败。
- 下一轮将压缩条目转换为推理密文和可选摘要上下文，保留其他历史与用量原文。失效密文沿用[同号恢复](../interfaces/grok_upstream.md#协议与转发规则)。原生 OpenAI 压缩仍按[远程压缩协议](../interfaces/openai_upstream.md#远程压缩协议)处理。

<a id="responses_bridge"></a>
## Responses 兼容输入

- Cursor 在 Chat 入口只提交 `input` 且目标接受原生 Responses 时，用 Responses 解码并校验历史，按原文删除不兼容字段。保留原生工具身份，不为未发送的降级请求建立反向映射。响应仍按 Chat 编码，`include_usage` 只影响客户端输出。Grok 和其他要求完整转换的目标沿用目标方言。
- Responses WebSocket 转 HTTP 在重建续接历史后删除传输字段并强制流式。保留其他成员和数字精度。连接层负责预热和提交时机，`convert` 管理工具声明及还原映射。单纯传输变化不标记 `ir_converted`，详见[同协议工具适配](#tool_adaptation)。

<a id="extension_mechanisms"></a>
## 扩展机制与防滥用规则

解码器保留线报文中的全部信息，按适用范围将协议特有内容放入三类容器：

| 容器 | 存放内容 | 消费与写出边界 |
| --- | --- | --- |
| 建模字段加方案标记 | 语义相同但取值互不通用的跨轮状态，当前为 `ReplayToken`（签名与加密推理载荷） | `convert` 按目标 `Dialect.ReplayScheme` 与提供商归属决定还原或丢弃 |
| `OpaqueItem` | 仅来源协议可表达的完整条目或托管工具声明（如 `compaction`、`web_search_call`、`server_tool_use`） | 同源编码器原样写回，异源编码器丢弃并记录 `opaque_item_dropped` 或 `hosted_tool_dropped` |
| `Extra` | 已建模 JSON 对象上未声明的额外成员（`Origin` 加 `map[string]jsontext.Value`） | 同源编码器整体写回，异源编码器丢弃并记录 `extra_dropped` |

编解码器在私有线结构体上通过 `encoding/json/v2` 的 `json:",embed"` 自动收集未知成员，保留原始数字字面量与字符编码，`Extra.IsZero` 确保空映射在序列化时省略。

请求解码显式开启 `jsontext.AllowInvalidUTF8(true)` 兼容非 UTF-8 历史字节，同时保持默认重名键拒绝，与网关入口 `wirejson` 校验一致。

为防止无类型扩展退化为隐式耦合通道，仓库通过测试执行三条约束：

1. 源码扫描测试禁止 `protocol/codec`、`protocol/qoder` 与 `protocol/convert` 的生产代码出现 `.Members[` 按键读写，任何需按名读取的字段必须先提升为建模字段。
2. 普查快照测试遍历真实客户端录制语料，将落入 `Extra` 与 `OpaqueItem` 的 JSON 路径写入 `testdata/golden/census/<protocol>.txt`，使新版客户端字段在评审时可见。
3. 新增 IR 建模字段须满足至少两个协议存在等价概念，或某一目标编码器必须读取该字段才能生成合法上游请求。

<a id="loss_accounting"></a>
## 信息丢失上报

解码阶段零丢失，信息取舍只允许发生在 `convert` 的跨协议变换与目标协议编码器中。每次字段丢弃、结构近似、指令移位、块重排、工具配对修复或确定性 ID 改写，都会生成一条带 `LossKind`、IR 路径 `Path` 和可选 `Detail` 的 `ir.Loss`。

请求变换若增删或移动了顶层工具与消息片段，`convert` 会把目标编码器产出的 `Loss.Path` 映射回原始客户端请求坐标。[定律 Q4 与 S4](../operations/development_workflow.md#protocol_conversion_laws)用语义摘要检查是否存在未申报的变更。

跨协议请求在同一提供商重试时，每次派发单独计数。Claude 签名、Gemini 思考签名和 Grok 密文被拒后，重试请求按实际删除或替换的非空令牌记录 `replay_token_dropped`。首次失败的尝试保留原计数。

Antigravity 恢复重试把工具历史转为文本时记录 `tool_history_inlined`。工具结果中的文本合并进用户消息，附件按原顺序保留。每个子块丢弃的缓存标记按原始 `result.content[i]` 单独计数。

网关按单次上游尝试采集有界、不含提示词或令牌原文的 `protocol_conversion` 诊断快照，覆盖以下三类触发模式：

| `mode` | 触发条件 | 记录内容 |
| --- | --- | --- |
| `ir_converted` | 跨协议对话、生图、独立搜索与 Grok Compact 的语义转换 | `client_protocol`、`upstream_protocol`、`dialect`、`replay_scheme` 及请求加响应合并的 `loss_counts` |
| `tool_adapted` | 同协议 Responses 实际降级了 `custom`、`namespace` 或 `tool_search` 客户端工具（排除 WS 桥普通函数跨轮继承） | 同协议对、方言与实际改写的计数。OpenAI OAuth 展平命名空间时，原样保留的命名空间不计入损失 |
| `native_replay` | 原生 Messages、Responses（HTTP 与 WS）或 Gemini GenerateContent 在协议令牌路径实际解封或剥离了 `trc1:` 信封（正文字面量不触发） | 原生协议对、方言、`replay_scheme` 及异源剥离时的 `loss_counts` |

诊断快照的落库与合并约束：

- 无损零开销：纯无损原生透传的 `usage_logs.protocol_conversion` 写 SQL `NULL`，`request_records.record.attempts[*]` 省略该字段，且该字段仅对管理员接口暴露。
- 叠加优先级：同一尝试同时触发工具适配与信封重放时，按 `ir_converted` > `tool_adapted` > `native_replay` 选定 `mode` 并累加 `loss_counts`。
- 重试与异常关闭：同提供商恢复重试（如 Gemini 签名修复与 Antigravity 重编）以实际发出的重试载荷损失替换被拒草稿；流式或缓冲中途异常关闭仍刷入已产生的封装损失。

<a id="dialect_capabilities"></a>
## 上游方言能力

同一线协议在不同上游平台与模型下具有不同的能力边界。编解码器通过纯数据 `ir.Dialect`（在 `convert.Dialect` 重导出）接收目标端点约束，内部禁止按平台名分支：

| 字段组 | 主要字段 | 控制行为 |
| --- | --- | --- |
| 工具能力 | `Tools`、`ToolNameMaxBytes`、`GoogleSearchStandaloneOnly`、`PreserveSearchToolMode` | 声明原生支持的 `function`、`custom`、`namespace`、`client_search`、`hosted_web_search` 掩码、函数名字节上限及 Google Search 独占和自动模式约束 |
| 连续性与推理历史 | `ReplayScheme`、`ProviderID`、`ReasoningHistory`、`PlaceholderToken` | 指定端点签发与接受的令牌方案、账号绑定提供商 ID、明文推理回传范围（`none`、`tool_turns`、`all`）及无签名调用占位符 |
| 推理预算与档位 | `Reasoning`、`StripEffort` | 提供模型支持的思考开关、档位集合、预算上下限与输出余量，并在需要时剥离出站线级 `effort` |
| Schema 与参数过滤 | `SchemaDialect`、`DropTemperature`、`DropTopP`、`DropTopK`、`OmitStopSequences` | 选择 JSON Schema 清洗方言（标准透传、Gemini 大写类型子集、Antigravity 小写七键白名单加描述约束提示）并按模型属性剔除禁用的采样和停止序列参数 |
| 协议附加开关 | `OmitStoreAndInclude`、`AllowBillingHeader`、`StatelessResponses` | 控制跨协议 Responses 默认字段注入、客户端计费头文本保留，以及面向无状态上游的 Responses 来源状态与工具配对门禁 |

<a id="conversion_pipeline"></a>
## 转换引擎与管线

每次跨协议文本请求尝试都从客户端原始字节和当次路由创建 `Exchange`。换号时重新解析目标协议与方言。响应回显读取原始请求快照，避免把降级后的工具声明、上游模型名和强制流式设置暴露给客户端。

| 上游输入 | 客户端输出 | 转换方式 |
| --- | --- | --- |
| 完整 JSON | JSON | `Response` 解码完整响应，还原工具与推理状态后编码 |
| SSE | SSE | `Stream` 增量解码，按客户端协议生成帧及输出标记 |
| SSE | JSON | `Buffer` 复用流解码、工具还原和信封封装，使用 `ir.Accumulator` 折叠事件，成功关闭后编码完整响应 |

读取器在正常结束时调用 `Close(nil)`，异常中断时调用 `Close(err)`。两种路径都会将响应侧已产生的损失汇入本次尝试。`Buffer` 遇到异常时返回错误，避免把截断内容交付为完整响应。网关负责 HTTP 提交、保活、重试和结算。

```mermaid
flowchart LR
    reqBytes["客户端请求字节"] --> decReq["客户端 DecodeRequest + Validate"]
    decReq --> irPipe["IR 管线：解封令牌 / 清标记 / 降级工具 / 选令牌 / 方言规则 / Link"]
    irPipe --> encReq["上游 EncodeRequest (Deterministic)"]
    encReq --> upBytes["上游请求字节 + []ir.Loss"]
    upSSE["上游 SSE 帧"] --> decStream["上游 StreamDecoder (Sequencer)"]
    decStream --> irStream["标方案 -> 别名还原 -> raiseTools -> sealCarriers"]
    irStream --> encStream["客户端 StreamEncoder + 结构化输出标记"]
    encStream --> clientSSE["客户端 SSE 帧 (Semantic / Terminal)"]
```

完整文本转换由 `Exchange.UpstreamRequest` 执行一次并缓存请求副本。[保留原文的兼容输入](#responses_bridge)在创建交换时准备请求，后续读取诊断或编码响应不再重复转换。

1. 调用客户端 `DecodeRequest`（Gemini 缺省模型由 `Options.ClientModel` 回填），校验 `ir.Validate` 并快照剥离前的 `RequestInfo`：
   - `/v1/chat/completions` 上无 `messages` 但带顶层 `input` 的 Cursor 请求先提取 Chat 控制项再交 Responses 解码器，响应视图保持 Chat。
   - Cursor `input` 请求或转往无状态上游（Chat、Messages、Gemini、Antigravity、Qoder）的 Responses 请求若带非空 `previous_response_id`，本地直接返回 HTTP `400 invalid_request_error` 以防静默丢失历史。
2. `openCarriers` 解包历史 `trc1:` 信封，并按客户端调用 ID 从 `CallMemory` 取回上游调用 ID 与调用级令牌。
3. `stripClientMarkers` 在跨协议且 `!Dialect.AllowBillingHeader` 时移除 `x-anthropic-billing-header:` 系统文本并上报 `client_marker_dropped`。
4. `lowerTools` 将目标方言不支持的客户端工具声明与历史调用降级为普通函数，生成可跨轮传递的 `ToolMap`。
5. `selectReplayTokens` 按目标 `ReplayScheme`、`ProviderID` 和 `ReasoningHistory` 筛选重放令牌与明文推理。
6. 应用 `Dialect` 采样、停止词、`StripEffort` 与跨协议默认参数（单协议直编不注入跨协议默认值以保持往返不动点）：
   - Messages 或 Gemini `thinkingBudget: 0` 关闭思考转往 Responses/Chat 时，经 `Dialect.Reasoning` 校验能力，仅在模型支持 `"none"` 时输出 `effort="none"`，否则按能力回退 `"minimal"`、最低推理档位或直接省略。
7. 执行 `ir.Link` 补齐工具结果归属。
8. 调用上游协议 `EncodeRequest`，开启 `json.Deterministic(true)` 保证键序确定，缺失历史条目 ID 一律由内容 SHA-256 派生，保证相同输入在同版本内逐字节稳定以命中提示缓存。

响应方向上，`Stream.Write` 与 `Stream.Close` 对每个上游帧依次执行五步：

1. 上游 `StreamDecoder` 产出顺序化 `ir.Event`，并为解码出的令牌打上 `Dialect.ReplayScheme` 与 `Dialect.ProviderID`。
2. 按需将上游工具别名还原为降级后的声明名，再由 `raiseTools` 按请求阶段生成的 `ToolMap` 还原客户端工具种类、命名空间与参数解包。
3. `sealCarriers` 封装跨轮连续性与降级媒体：
   - Chat、Messages 与普通 Responses 客户端将模型生成的 Base64 图片部件渲染为 `![image](data:<mime>;base64,<data>)` 可见文本（记 `media_unsupported`），并把普通文本附带的重放签名拆入尾随空推理块。
   - 调用级令牌写入 `CallMemory`，跨协议推理令牌或无令牌明文推理封为 `trc1:` 信封；目标无 `ReplayScheme` 或面向 Chat 客户端时丢弃签名并记 `replay_token_dropped`。
4. 客户端 `StreamEncoder` 编码目标协议 SSE 帧，从保留的原始 `ir.Request` 回显客户端模型、工具声明和 `IncludeUsage` 控制项。
5. 直接依据结构化 `ir.Event` 与编码器状态标注每帧的 `Semantic`（有效内容或调用）和 `Terminal`（正常或异常终态），供外层读取循环控制前导帧暂存窗口与首包计时，无需二次反解析输出 JSON。

<a id="reasoning_continuity"></a>
## 推理连续性

编解码器本身不感知信封格式，只原样读写 `Token.Data`。方案判定、信封封装与跨轮取舍全部集中在 `ir` 与 `convert` 的信封层。

信封采用无填充 `base64url` JSON 载荷格式 `trc1:<scheme>:<payload>`，合法 `<scheme>` 限定为 `anthropic`、`antigravity_claude`、`openai`、`xai`、`gemini`、`plain` 六种：

| 载荷键 | 含义与适用方案 |
| --- | --- |
| `d` | 签发方原始令牌文本（除 `plain` 外的五种方案） |
| `t` | 推理原文；用于签名绑定原文的 `anthropic`、`antigravity_claude` 以及无令牌备份方案 `plain` |
| `r` | 布尔标记，标识该块是否来自 `redacted_thinking` |
| `p` | 可选正整数提供商 ID；在账号绑定方案 `openai` 与 `xai` 中标识签发账号 |

平台方案隔离与复用边界：

- `antigravity_claude` 隔离：Antigravity 的 `claude-*` 模型使用独立方案，与 Anthropic 平台的 `anthropic` 签名互不混用；遇到异源或缺失签名的历史思考块时降级为可见文本，并清空当轮 `thinkingConfig`。
- `gemini` 跨平台复用：Antigravity 的 `gemini-*` 模型与标准 Gemini 平台共用 `gemini` 方案，`trc1:gemini` 信封可在两类上游间跨轮复用。

客户端方向上，`sealCarriers` 按目标客户端协议与令牌种类保存连续性数据：

| 场景 | 客户端方向封装行为 |
| --- | --- |
| Messages 客户端 | 有令牌推理写入 `thinking.signature` 或 `redacted_thinking.data`（普通文本附带签名时追加空 `thinking` 块承载，空文本仅含签名时只输出该空 `thinking` 块），无令牌明文推理封装为 `plain` 信封 |
| Responses 客户端 | 有令牌推理（含普通文本附带签名生成的空 `reasoning` 条目，空文本仅含签名时不产生空 `message` 条目）与无令牌明文推理均封装进 `reasoning.encrypted_content`，支持仅回传密文的续聊轮次恢复文本 |
| Chat 客户端 | 无不透明线字段，丢弃推理与文本签名令牌并记录 `replay_token_dropped`，可见推理照常写入 `reasoning_content` |
| Gemini GenerateContent 客户端 | 有令牌推理与无令牌明文推理写入 `thought` 部件的 `thoughtSignature`，普通文本附带的签名写入该文本部件的 `thoughtSignature` |
| 调用级令牌与上游调用 ID | 四种客户端协议统一经网关注入的 `CallMemory` 按客户端调用 ID 存取 |

上游方向上，`openCarriers` 将未通过信封解析校验的客户端令牌一律标为 `unknown`（不做前缀猜测），`selectReplayTokens` 按下表裁决：

| 令牌方案 | 写出条件 | 写出结果 | 条件不满足时的处理 |
| --- | --- | --- | --- |
| 与 `Dialect.ReplayScheme` 相同 | 非账号绑定方案，或信封 `p` 与 `Dialect.ProviderID` 任一为 `0`，或两者相等 | 还原签发方原文 `d`；`anthropic` 与 `antigravity_claude` 同步还原原文 `t` | 丢弃令牌并记 `replay_token_dropped`，文本按 `ReasoningHistory` 处理 |
| `plain` | `Dialect.ReasoningHistory` 允许回传明文推理 | 写出推理文本 `t`（如 Chat `reasoning_content` 或 `passback` 无签名思考块） | 丢弃文本并记 `reasoning_text_dropped` |
| `unknown` | 同协议路线 | 原样写出原始令牌文本 | 丢弃令牌并记 `replay_token_dropped`，文本按 `ReasoningHistory` 处理 |
| 其他异源方案 | 不写出 | 无 | 同上 |

调用级重放还需区分「从未见过该调用」和「见过该调用且上游没有签名」。后一种状态能让并行调用中已知无签名的后续调用保持原样。命中有效绑定时，调用与对应结果同步恢复上游 ID，避免结果指向错误的调用。

跨协议转标准 Gemini 时，缺少可恢复的上游 ID 就省略客户端调用 ID。Antigravity 的两个模型族在这种情况下保留客户端 ID，以维持调用配对。计数和兼容重试清空 `ReplayScheme` 时忽略调用记忆。

客户端携带跨协议历史在后续轮次落入原生透传路径时，由 `convert.PrepareNativeReplayWithStatus` 在出站前原地处理请求字节：

1. 先用 `bytes.Contains` 短路，再用流式 `jsontext.Decoder` 仅扫描协议推理令牌路径：
   - Messages assistant 思考块，以及 Responses（HTTP 或 WS `response.create`）的 `reasoning.encrypted_content`。
   - Gemini GenerateContent 顶层或嵌套请求体内的 `contents[*].parts[*].thoughtSignature` 与 `thought_signature`。
2. 协议令牌路径上不存在合法 `trc1:` 信封时，直接原样返回输入切片，正文字面量 `"trc1:"` 与 `session.update` 等其他 WS 帧保持逐字节不变。
3. 方案与账号匹配时，原地还原为签发方裸令牌 `d`（`anthropic` 同步写回 `t`），未改动成员与大整数精度原样保留。
4. 方案或账号不匹配时，按目标原生路径与方言执行下表修复：

| 原生目标路径 | 方案或账号不匹配时的原地处理 |
| --- | --- |
| `passback` Messages | 信封携带文本 `t` 时保留 `thinking` 块并清空 `signature`，无文本时删除该块 |
| 常规 Messages | 删除对应思考块；assistant `content` 变空时填入 `(assistant content removed)` 文本块；若启用了 `thinking` 且当前工具循环末条 assistant 失去前导思考块，将剩余 `thinking` 块降级为文本块，并移除顶层 `thinking` 及 `context_management.edits` 中的 `clear_thinking_20251015` |
| Responses HTTP 与 WS | 仍有非空可见 `summary` 或 `content` 且其后存在关联助手消息或工具调用（可跳过相邻 `reasoning`）时，删除 `encrypted_content` 与 `"content": null`（`store: false` 同步移除合成 `id`），否则删除整条 `reasoning` 条目；密文失败重试复用同一剥离规则 |
| Gemini GenerateContent | `antigravity_claude` 方案将含可见文本的异源或 `plain` `thought` 部件降级为普通文本并移除 `generationConfig.thinkingConfig`，其余 Gemini 方言删除异源或 `plain` `thought` 部件（`parts` 变空时补 `(assistant content removed)` 文本部件）；普通文本剥离异源 `thoughtSignature`，失去异源信封或原本无签名的步骤首个 `functionCall` 在非计数请求上补方言占位签名 |

<a id="tool_adaptation"></a>
## 工具身份降级与还原

Responses 客户端支持 `custom` 自由语法工具、`namespace` 作用域工具与 `tool_search`，Messages 客户端支持在 `tool_result.content` 中返回 `tool_reference` 延迟工具引用。目标方言不支持时，`convert` 执行协议无关的双向降级与还原：

| 工具机制 | 请求侧降级（`lowerTools`） | 响应侧还原（`raiseTools`） |
| --- | --- | --- |
| `custom` 工具 | 降为单字符串字段 `{"input": "..."}` JSON Schema 的函数工具，历史调用输入包装为对应 JSON 字符串 | `part_start` 恢复 `ToolCustom` 身份并暂存参数增量，`part_end` 解包出原始 `input` 文本后发出 |
| `tool_search` | 降为固定 Schema 的 `tool_search` 代理函数，并将历史 `tool_search_output` 发现的声明提升入工具列表 | 将 `tool_search` 函数调用还原为 `ToolClientSearch` 调用 |
| `namespace` | 按确定性规则扁平化为单层函数名（默认 `functions` 作用域还原裸名，超长名带哈希后缀截断至上限并做冲突检测） | 按 `ToolMap` 将扁平函数名拆分还原为原命名空间与工具名 |
| Messages `tool_reference` | 同协议 Messages 保留块数组结构；跨协议发往非 Messages 上游时按 `ToolMap` 或目标名称规则同步改写工具名并内联为 `text` 部件（记录 `tool_lowered`），剥离孤立 `defer_loading`，且不将历史已移除工具反向注入当前轮 `tools` 声明 | 超长延迟工具名若发生截断清洗，按 `ToolMap` 将上游返回的函数调用名还原为客户端原始工具名 |

声明、`tool_choice`、历史调用和关联结果使用同一套名称映射。工具名须符合目标字符集和字节上限。同版本内相同声明与历史生成相同名称，已从声明中删除的历史工具也要分配无冲突的重放名。

`ToolMap` 支持序列化并保存降级后的工具声明切片 `LoweredTools`，可通过 `Options.Tools` 跨轮传入，满足 Responses WebSocket 首轮预热后次轮省略 `tools` 字段的续接需求。

同协议 Responses 发往仅支持普通函数的 Responses 上游时，走 `convert` 的轻量工具适配与流还原入口。该路径复用 `lowerTools` 与 `raiseTools`，只改写工具声明与调用输出条目，其余请求字段、缓存断点、`compaction` 条目、裸推理令牌和托管工具中间流事件原样透传：

| 同协议接入点 | 请求侧降级顺序与状态 | 响应侧还原与协同规则 |
| --- | --- | --- |
| OpenAI API Key HTTP 透传 | 在兼容归一化之后、`PrepareNativeReplayWithStatus` 解封之前按映射后模型方言降级工具并保存请求级 `ToolMap` | 流式与缓冲响应按 `ToolMap` 还原工具种类和命名空间，随后衔接 Codex 工具名逆映射 |
| 兼容 Responses API Key 转发（如 DeepSeek） | 按映射后模型方言降级客户端工具并保存 `ToolMap`，随后剥离非 OpenAI 平台的顶层 `prompt_cache_options` | 按当次 `ToolMap` 还原后，依次衔接原生命名空间还原与 Codex 工具名逆映射 |
| Grok Responses 转发 | 先提升 `additional_tools` 条目再执行工具降级，保留 Grok 模型映射、不支持字段剥离与 `Compact` 摘要回合构造 | 流式包装工具还原流，缓冲与流事件兜底回调共用幂等还原 |
| Responses WebSocket HTTP 桥 | 每轮（含本地直接返回的 `generate: false` 预热轮）在预热完成或真实输出提交后将含 `LoweredTools` 的 `ToolMap` 存入连接状态（未输出前切号保留上轮状态）；续聊省略 `tools` 或 `model` 时自动继承，显式 `tools: []` 时清空 | 按当轮快照 `ToolMap` 包装上游 SSE 流并过滤非错误心跳帧，还原后再写入重放采集器与下游 WS 帧 |

四个接入点遇到客户端工具名称冲突或非法声明时直接返回本地 HTTP 400（WebSocket 关闭码 `1008`），并标记模型能力类本地拒绝以跳过外层切号与提供商健康扣分。

<a id="google_search_adaptation"></a>
### 搜索工具转换

Responses、Messages 和 Chat 转 GenerateContent 时，在 `lowerTools` 展平命名空间、提升发现的声明和降级客户端工具后，按[提供商能力](../interfaces/gemini_upstream.md#gemini_mixed_tools)与最终函数集合选择至多一个托管搜索声明。客户端 `tool_search` 和同名普通函数仍按函数处理。

- Responses 和 Chat 保留托管工具原文，同时将 `external_web_access` 解码为可选布尔值。显式 `false` 限制为缓存搜索，不得提升为实时 Google Search。`tool_choice: none`、指定函数或允许列表排除搜索时也不发送托管搜索。
- 独占模式下遇到函数时移除可选搜索，按原始工具坐标记录 `hosted_tool_dropped`。搜索未发出时不派生混用标记。无函数时省略函数调用配置。
- [Gemini 混合工具](https://aistudio.google.com/docs/tool-combination?generate-content=true)设置 `includeServerSideToolInvocations: true`。显式自动选择使用 `VALIDATED`，未指定时使用上游默认值。Antigravity 和 OpenCode 保留原有自动模式。纯函数保留原模式，限制函数名时使用支持名单的 `VALIDATED` 或 `ANY`。
- 允许列表只写入仍可调用的函数名。移除选项或省略选择器时记录 `tool_choice_approximated`。限定列表中的函数全部失效时禁止调用函数，不能放宽到全部函数。
- Google Search 不能通过 `allowedFunctionNames` 强制调用。指定托管搜索或要求调用且没有可选函数时返回本地 400，不发往上游。协议转换不为工具互斥增加重试。

<a id="gateway_integration"></a>
## 网关接线形态

[持续推理与音视频输入](../interfaces/openai_upstream.md#responses_native_features)在选号与固定连接复核时约束上游协议与映射后模型，禁止丢失控制字段或视频引用的降级。

Chat 嵌套音频可转为 Responses 内联 data URL（保留同源 PCM 格式与缓存断点），原生重放的时钟和视频条目不套用函数调用 ID 前缀修复。

网关按上游协议族合并转换入口与响应读取，每个上游协议族只保留原生路径和一条与客户端协议解耦的转换路径：

| 上游协议族 | 入口覆盖与方言/缓存约束 | 请求后处理与响应读取行为 |
| --- | --- | --- |
| Responses（OpenAI 兼容平台） | 承接跨协议请求及 `/v1/chat/completions` 上带顶层 `input` 的 Cursor 请求；每轮编码完整对话历史并复用摘要链 `prompt_cache_key` | 执行 Todo 守卫与模型参数修正，经 Responses 合并流式/缓冲读取器输出 |
| Chat（OpenAI 兼容平台） | 直接从 `trc1:plain` 信封恢复推理文本 | 按目标模型属性修正采样与参数，经 Raw Chat 合并流式/缓冲读取器输出 |
| Messages（Anthropic、Vertex、Bedrock 与兼容端点） | 保持「客户端身份拟态 -> 缓存断点上限裁剪 -> 强制 1h TTL 注入」顺序 | 接入 Bedrock 区域路由、SigV4/API Key 签名与二进制 EventStream 转 SSE 桥，官方与兼容端点共用一次 IR 编码、签名恢复和关闭流程。由 `upstream/anthropic` 处理 SSE 或缓冲结果，保留原生用量分桶 |
| Grok 跨协议转 Responses | Chat、Gemini 与 Messages 客户端统一设 `Dialect.OmitStoreAndInclude = true` | 按 OAuth 与 API Key 区分免费档伴生工具注入与缓存路由，复用 Responses 合并读取器 |
| GenerateContent（Gemini 与 OpenCode Gemini） | 含带 `input` 的 Cursor Chat 单跳，按 `(APIKeyID, ProviderID, mappedModel)` 注入 `CallMemory`；`/v1/messages/count_tokens` 清空 `ReplayScheme` 与 `PlaceholderToken` 后包装为 `countTokens` 请求体 | 保留 AI Studio 归一化、Code Assist 包装及 Vertex/OpenCode 头适配，经 Gemini 合并读取器输出 |
| Antigravity（`v1internal` GenerateContent） | 含带 `input` 的 Cursor Chat 单跳，按模型族推导 `SchemaAntigravity` 方言与 `(APIKeyID, ProviderID, mappedModel)` 作用域 `CallMemory` | 编码后依次执行身份补丁、请求体清洗与 `v1internal` 封装，经 Antigravity 合并读取器输出 |
| Qoder（COSY 网关） | 含带 `input` 的 Cursor Chat 请求与旧式 Responses `messages` 入口归一化 | 衔接 `cch=<cch>;` 指纹归一化、会话规划与工具能力门禁；响应先还原上游工具别名再交 `raiseTools`，无令牌明文推理封为 `trc1:plain` |

原生 Chat 在解析完整 SSE 帧后才交付，累计用量按有效快照更新，失败帧仍可携带用量。开始交付后的错误或断连触发有限的尾帧收集，最多再从上游读取 1 MiB 或等待 2 秒。Responses 直通与常规流共用错误事件判定，先处理配对和恢复，再选择客户端输出。

网关流控与原生重放遵循七条跨模块约束：

1. 合并流式读取器在观测到首个 `Semantic == true` 输出帧或不可重试终态之前将非语义前导帧暂存于本地缓冲，使上游在首帧后紧跟可重试错误、空完成或静默拒答时仍可触发外层切号。
2. 流式读取延迟至首个实际输出帧写出时提交响应头；若保活心跳已提前提交 `200 text/event-stream`（`CommittedSSE` 为真），后续超时、上游失败或流解码冲突统一改发无计时的客户端协议终态 SSE 错误帧（缓冲读取遇解码冲突显式返回 `502`），禁止静默跳过坏帧。
3. Gemini 与 Antigravity 流在观测到 `finishReason` 后立即停止下游保活心跳，继续等待最多 5 秒收集稀疏 `usageMetadata` 尾帧，待上游读取结束后再调用 `Stream.Close(nil)` 发出最终 `usage` 与 `response_end`。
4. 跨 Claude 模型切号遭遇 HTTP 400 签名拒绝，或 Grok 同号遭遇失效 `xai` 密文 400 时，分别按字节流无损剥离历史推理签名或密文并在同提供商上重试一次。
5. Gemini 上游返回签名相关 HTTP 400 时，重建清空 `ReplayScheme`、不传 `Calls` 且保留 `StripEffort` 与 `PlaceholderToken` 的兼容请求同号重试一次，原 `Exchange` 继续用于封装新响应令牌与 `CallMemory`。
6. Antigravity 可恢复失败按模型族重试：`claude-*` 依次剥离思考、降级工具文本或修正非 `adaptive` 预算后重编，`gemini-*` 替换占位签名或切往 404 备用模型的 `Exchange`。
7. Messages（含 Vertex、Bedrock 与兼容端点）、Responses（含三类 WS）和 Gemini GenerateContent 的原生生成与 token 计数入口，出站前统一调用 `PrepareNativeReplayWithStatus` 解封同方案信封或清理异源信封。

后台提供商连通性探针、跨协议计数预检、本地 token 估算与旧式 Responses 入口归一化同样直接复用上述编解码与转换管线。

<a id="adding_a_protocol"></a>
## 新增协议步骤

接入新协议（或仅实现上游侧的专用协议）按以下步骤完成：

1. 在 `backend/internal/protocol/codec/<name>/` 创建纯包（去掉重复包名前缀），在 `wire.go` 定义不导出的私有线结构体并挂载 `json:",embed"` 未知成员映射，不复用外部共享报文结构体。
2. 实现请求、非流式响应、流式编解码文件（仅作上游的协议只实现 `upstreamCodec` 所需方法），流解码器须通过 `ir.ValidateStream` 七条不变量，用量经 `wirejson` 校验后合并为不相交 `ir.Usage`。
3. 在 `protocol/convert/registry.go` 的 `clientCodecs` 或 `upstreamCodecs` 显式表登记适配器，并在 `dialect.go` 补充默认方言能力。
4. 在 `tools/architecture/catalog.go` 的 `leafDependencies` 登记新包依赖（`Production` 含自身包路径），同步允许 `protocol/convert` 导入新编解码器。保持编解码器之间互不导入，并更新[后端模块地图](backend_modules.md#package_map)。
5. 在 `protocol/testkit` 补充不依赖该编解码器的独立严格请求校验器、流语法校验器和客户端模拟器，在 `testdata/wire/<protocol>/` 补齐规范场景夹具。
6. 按[协议转换测试与缺陷回归](../operations/development_workflow.md#protocol_conversion_testing)跑通 T2 定律、解码器 10 分钟 fuzz，以及 `convert` 跨协议定律、普查快照与基准测试。
