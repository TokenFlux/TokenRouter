# 创作台

TokenRouter 创作台（Creative Studio）提供面向个人用户的图片生成、编辑与局部重绘异步任务。浏览器上传素材并创建任务，服务端只持久保存任务元数据；worker 从 Redis 队列消费任务并调用上游图片模型，结果在 Redis 短暂留存，由前端取回并保存到浏览器本地。

本文覆盖创作台 API、模型与分组策略、生命周期、幂等、隐藏执行 Key、计费、Redis 临时数据、审核无留存、提供商执行、前端本地存储、配置与检查清单；生产价格数值与上游供应商的内容留存政策不在本文范围内。

## 存储与数据留存边界

| 存储位置 | 保存内容 | 留存与恢复语义 |
| --- | --- | --- |
| PostgreSQL | 任务元数据、输出元数据、prompt 与请求指纹的 sha256 | 不存原图、mask、生成图、prompt 明文或 provider 原始响应 |
| Redis 临时键 | 输入载荷（含 prompt 明文）、源图、mask 与输出图片本体 | TTL 默认 30 分钟；ack 或终态清理可提前删除，过期或删除后不可恢复 |
| 浏览器 IndexedDB | 画布快照、图片 Blob、表单草稿及最近 200 次提交的提示词与参数 | 仅留当前浏览器配置文件，无跨设备同步；清理站点数据、换浏览器或设备即丢失 |
| 上游供应商 | 按平台协议提交的 prompt 与源图/mask | 留存策略由上游平台决定，TokenRouter 无法控制 |

客户端未及时取回输出时，任务降级为 `result_lost`（非成功，服务端不可恢复）；上游已成功但结果丢失的任务仍保持计费。任务历史与详情按登录用户和浏览器工作区隔离，不同浏览器互不可见。

## 章节导航

- [API 路由](#api-路由)：路由清单、工作区隔离、白名单、multipart 字段与错误码。
- [模型与分组策略](#creative_model_policy)：模型解析、分组白名单阶段与协议隔离。
- [生命周期](#creative_task_lifecycle)：状态机、worker 准入流程与重试策略。
- [幂等](#幂等)：`Idempotency-Key`、请求指纹与部分唯一索引。
- [隐藏执行 Key](#隐藏执行-key)：托管 Key 供应、隐藏规则与级联删除。
- [计费](#计费)：按张、按次与按 token 计费模式、预占估算、实际用量捕获/释放与边界处理。
- [Redis 临时数据](#redis-临时数据)：临时键、输出交付重试、队列租约与清理任务。
- [审核无留存](#审核无留存)：无媒体留存模式与阻断行为。
- [提供商说明](#提供商说明)：共享网关执行与切号、平台协议、尺寸模式与用户侧错误分类。
- [前端本地存储](#前端本地存储)：路由守卫、画布与 GIF 交互、输出取回及 IndexedDB 结构。
- [配置](#配置)、[运维检查清单](#运维检查清单)与[安全检查清单](#安全检查清单)：运行时配置、热更新与核查项。

## API 路由

创作台路由挂载在用户 JWT 面板前缀下，响应统一 envelope `{code, message, data}`；`POST /creative/runs` 额外受面板 heavy 限流：

| 路由 | 用途 | 工作区头与关键约束 |
| --- | --- | --- |
| `GET /api/v1/creative/models` | 查询当前用户可用分组与图片模型目录 | 免工作区头；功能关闭时返回空数组 |
| `GET /api/v1/creative/capabilities` | 获取上传字节、prompt 长度等运行时上限 | 免工作区头；功能关闭返回 `404 CREATIVE_DISABLED` |
| `POST /api/v1/creative/runs` | 创建异步创作任务（`multipart/form-data`） | 必填工作区头；经面板 heavy 限流；支持 `Idempotency-Key` |
| `GET /api/v1/creative/runs` | 按 `created_at` 倒序查当前工作区历史 | 必填工作区头；支持 `status`、`limit` |
| `GET /api/v1/creative/runs/active` | 不透明 cursor 分页查进行中任务 | 必填工作区头；`limit=100&cursor=<opaque>`，覆盖 `queued`/`running`/`provider_succeeded`/`settlement_pending`/`release_pending`，返回 `{items,next_cursor,has_more}` |
| `GET /api/v1/creative/runs/{id}` | 查询单个任务详情 | 必填工作区头；工作区不匹配返回 `404 CREATIVE_RUN_NOT_FOUND` |
| `GET /api/v1/creative/runs/{id}/outputs/{index}/content` | 下载临时输出图片二进制 | 必填工作区头；`Cache-Control: private, no-store`；仅已结算终态可读 |
| `POST /api/v1/creative/runs/{id}/outputs/{index}/ack` | 确认输出已存本地并触发删除临时键 | 必填工作区头；先标 `acked` 再删 Redis 键，重复 ack 幂等成功 |

### 工作区隔离与功能开关

- 工作区头 `X-Creative-Workspace-ID`：除 `/models` 与 `/capabilities` 外必填，须为非空 UUID（服务端规范化为小写）。缺失返回 `400 CREATIVE_WORKSPACE_REQUIRED`，格式非法返回 `400 CREATIVE_WORKSPACE_INVALID`。
- 隔离语义：工作区 ID 仅作浏览器数据分区，不替代 JWT 鉴权。详情、下载与 ack 校验工作区归属，不匹配统一返回 `404 CREATIVE_RUN_NOT_FOUND` 以防探测存在性。迁移前 `workspace_id` 为空的旧任务对所有工作区不可见，但保留数据库记录供后台 worker 完成、结算与清理。
- 功能关闭：进程配置 `creative.enabled` 或数据库开关 `creative_enabled` 任一关闭时，`GET /creative/models` 返回空数组（前端展示“已停用”空态），其余接口返回 `404 CREATIVE_DISABLED`。

### 模型目录与管理员白名单

`GET /creative/models` 返回当前用户可绑定、启用图片入口且可解析有效计费方案（`token`、`image` 或 `per_request`）的分组与模型组合：

- 能力字段：下发分组、模型、展示名、可用操作、`size_mode`（`resolution_and_aspect` / `pixel_presets` / `custom_dimensions`）及对应尺寸集合/边界、结构化 `pricing`（兼容 `price_512..8k`）、比例/画质/复杂度/风格/保真度/背景/思考档位、按操作区分的输出格式与压缩支持、`max_output_count`（固定 1）及 `max_reference_images`。
- 能力来源与渲染：目录读取 `modelcatalog` 中的 `media` 声明，叠加提供商属性与分组 `model_attribute_configs`（含 `reference_model`）覆盖及协议裁剪；前端直接按服务端下发的 `size_mode` 与参数集合渲染控件。
- 输出格式与互斥：默认 `png`，按 `output_formats_by_operation` 开放 `png`/`jpeg`/`webp`/`gif`（`supports_output_compression=true` 时 `jpeg`/`webp` 接受 `0..100`）；`transparent` 背景禁配 `jpeg`/`gif`，GIF 仅在有 OpenAI GIF 路线时对 `generate` 与静态 `edit` 开放（`inpaint` 禁用）。
- 旧版格式字段兼容：`output_formats` 保留跨操作格式并集，支持 GIF 时附带帧数与帧间隔范围；输出元数据以实际生成结果为准。
- 价格与混合分组：`pricing.pricing_mode` 标识 `token` / `image` / `per_request`（`price_512` 缺省回退价卡默认单价或目录 `1K` 价）；无任何价格的型号过滤出目录且提交拒绝，显式零价按免费生效。混合平台分组在目录取能力并集，执行期筛兼容提供商（`inpaint` 与 `gif` 仅调度 OpenAI 协议，`generate` / `edit` 可跨平台切号）。
- 全局白名单 `creative_model_settings`：`settings` 表的有序 JSON 数组（绑定 `group_id`、`model`、`operations`），新装与升级默认为空（fail-closed），目录按保存顺序输出。
- 白名单生效规则：目录能力取白名单与组内健康路线能力的交集（纯 Gemini/Grok 分组不暴露 `inpaint`，保存时移除单平台非 OpenAI 模型的 `inpaint`）。设置不绑外键，分组或提供商暂时下线仍保留；变更不取消已排队任务，执行时仍复核最新分组策略。

### 创建任务字段、限制与错误码

`POST /creative/runs` 仅接受 `multipart/form-data` 上传文件，拒绝远程 URL：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `group_id` | 文本 | 必填，目标分组 ID |
| `model` | 文本 | 必填，须在该分组可选模型集合内 |
| `operation` | 文本 | 必填，`generate` / `edit` / `inpaint`（小写归一） |
| `prompt` | 文本 | 必填，去空白后非空，不超过 `/creative/capabilities.max_prompt_chars` 个 Unicode 码点 |
| `source_images` | 文件（可多个） | 源图；兼容 `source_images`、`source_images[]`、`source_images[i]` |
| `mask` | 文件（单个） | 局部重绘蒙版，仅 `inpaint` 允许携带 |
| `image_size` | 文本 | 可选；`resolution_and_aspect` 传档位（如 `512`/`1K`/`1.5K`/`2K`/`4K`/`8K`），`pixel_presets` 与 `custom_dimensions` 传 `auto` 或 `WIDTHxHEIGHT` |
| `width` / `height` | 整数 | 可选，成对传入；仅 `custom_dimensions` 允许自定义像素宽高，须满足 `custom_size` 的步进、边长、总像素面积与长宽比边界，规范化为 `WIDTHxHEIGHT` |
| `aspect_ratio` | 文本 | 可选；目录 `aspect_ratios` 非空时校验（缺省优先 `auto`，否则取首项），为空时省略 |
| `quality` | 文本 | 可选；目录 `qualities` 非空时校验（如 `auto`/`low`/`medium`/`high` 或 `standard`/`hd`） |
| `complexity` | 文本 | 可选；目录 `complexities` 非空时校验（如 `gpt-image-2.6*` 的 `low`/`medium`/`high`，省略时由上游按默认 `high` 执行） |
| `style` | 文本 | 可选；目录 `styles` 非空时校验（如 `dall-e-3` 的 `vivid`/`natural`） |
| `input_fidelity` | 文本 | 可选；仅 `edit`/`inpaint` 且目录 `input_fidelities` 非空时校验（`low`/`high`），`generate` 传入直接拒绝 |
| `background` | 文本 | 可选；目录 `background_options` 非空时校验（`auto`/`opaque`/`transparent`），透明背景禁止配 `jpeg` 与 `gif` |
| `output_format` | 文本 | 可选，默认 `png`；须属于当前 `operation` 的可用输出格式（`png`/`jpeg`/`webp`/`gif`） |
| `output_compression` | 整数 | 可选，`0` 至 `100`；仅 `supports_output_compression=true` 且 `output_format` 为 `jpeg` 或 `webp` 时生效 |
| `frame_count` | 整数 | 仅 GIF，2 至 16，默认 9 |
| `frame_duration_ms` | 整数 | 仅 GIF，20 至 2000 毫秒，默认 200，按 10 毫秒舍入 |
| `thinking_level` | 文本 | 可选；目录 `thinking_levels` 非空时校验，缺省取 `default_thinking_level`（无目录默认值时回退 `minimal`） |

上传限制与响应结构：

- 体积上限：单张源图不超过 `max_asset_bytes`（默认 32 MiB），mask 不超过 4 MiB，总输入（全部源图 + mask）不超过 `max_total_input_bytes`（默认 64 MiB）。服务端按上限多读 1 字节判断是否超限。
- MIME 与参考图数量：仅接受 `image/png`、`image/jpeg`、`image/webp`，缺失或非法时按字节魔数嗅探。`edit` 至少 1 张源图，数量上限由目录 `max_reference_images` 决定（Grok 3、Gemini 3.1 14、OpenAI GPT Image 16）。
- 蒙版校验：`inpaint` 仅 OpenAI 协议支持，须带源图与 PNG mask 且 mask 尺寸须与首张源图一致；非 `inpaint` 携带 mask 直接拒绝。
- 任务响应字段：任务 ID 为 `crun_` + 16 字节随机 hex，返回状态、模型与分组、归一化输出参数、计费模式、预估/预占/实扣金额、6 桶多模态 `usage` 与可选 `usage_source`、脱敏错误码/消息及 `outputs` 元数据（含 `transient_expires_at`、`acked_at`；幂等重放带 `idempotent_replay=true`）。

主要业务错误码：

| HTTP 状态 | 错误码 | 触发场景 |
| --- | --- | --- |
| 400 | `CREATIVE_WORKSPACE_REQUIRED` / `CREATIVE_WORKSPACE_INVALID` | 缺失或非法的 `X-Creative-Workspace-ID` |
| 400 | `CREATIVE_INVALID_PARAMS` / `CREATIVE_INVALID_MODEL` / `CREATIVE_MASK_REQUIRED` / `CREATIVE_MASK_SIZE_MISMATCH` | 参数缺失非法、模型含通配符或不可用、mask 缺失或尺寸不符 |
| 400 | `CREATIVE_TOKEN_PRICING_UNSUPPORTED` | Grok Imagine 配置了无法估算的 token 价卡 |
| 402 | `CREATIVE_INSUFFICIENT_BALANCE` | 余额不足以完成预占 |
| 403 | `CREATIVE_GROUP_FORBIDDEN` / `CREATIVE_CONTENT_BLOCKED` / 分组不可用 | Claude Code 专用分组、内容审核命中、用户无权访问分组 |
| 404 | `CREATIVE_DISABLED` / `CREATIVE_RUN_NOT_FOUND` | 功能已关闭，或任务不存在/工作区不匹配 |
| 409 | `CREATIVE_IDEMPOTENCY_CONFLICT` | 同用户同工作区复用 `Idempotency-Key` 但请求指纹不同 |
| 410 | `CREATIVE_OUTPUT_EXPIRED` / `CREATIVE_RESULT_LOST` | 输出已 ack、已过期或临时键丢失（同时把 `succeeded` 降级为 `result_lost`） |
| 413 | `CREATIVE_ASSET_TOO_LARGE` / `CREATIVE_INPUT_TOO_LARGE` | 单文件或总输入超过字节上限 |

<a id="creative_model_policy"></a>
## 模型与分组策略

目录查询、任务提交与后台执行共用同一套网关提供商与分组策略规则（无共享价格配置时规则仍生效），完整分组策略见[分组独立策略](gateway_policy_controls.md#group_routing_policy)：

1. 候选生成与目录校验：从提供商白名单、映射（源与目标）、平台执行规则、分组策略及已保存创作台配置汇总有限候选，通配符在这些有限候选中匹配。请求型号依次经分组映射、提供商映射与平台规范化，最终型号必须明确声明 image 输出（未知模态不按名称猜测，未知尺寸不生成档位）并通过协议与白名单检查。
2. 提交校验与白名单保存：提交时直接验证用户选中的具体型号。含 `*` 或 `?` 的设置项视为无法解析，目录自动过滤、提交返回 `CREATIVE_INVALID_MODEL`。保存多项设置时同分组共用一次分组与提供商读取，综合设置更新保护覆盖此校验，无法解析的历史设置按原样保留。
3. 执行前复核与模型固定：预选仅保留提供商与并发槽。执行前深拷贝最新分组策略，读取失败停止执行。首选账号与换号均从原请求模型解析分组和提供商映射，按本次实际型号复核白名单、协议及操作能力，通过后固定执行模型。

协议路由、分组隔离与快照规则：

- 首次选号与失败切号按平台使用相同调度器，依据载荷中的实际源图数量和动画要求筛选。分组规则只允许的单步转换仍可参与。创作台保留单图、蒙版和明确指定的输出参数限制。只有交付任务时从 IR 中取出已验证文件，供临时存储及资金恢复使用。
- 协议映射：目录、提交、首选与切号共用[生图路线](../interfaces/protocol_capabilities.md#group_protocol_routes)。分组只需开放能到达该上游的入口，并允许对应的一步转换。按每条候选的客户端与上游协议解析模型属性，入口可达但操作不兼容时继续尝试其他已授权入口。蒙版重绘仍要求 Images 编辑。内置 OAuth 图片工具独立于客户端 Responses 图片策略。
- 分组隔离：Claude Code 专用分组不进目录，提交在创建托管 Key 与预占前返回 `CREATIVE_GROUP_FORBIDDEN`。创作台不走客户端限制回退；worker 只用任务持久化的分组与 `provider`，原组受限时停止执行。已创建任务的读取、下载与清理继续按原资源权限放行。
- 供应商选择与混合分组：单平台路线创建时即记录 `provider`；多平台混合分组创建时留空，执行期按 `operation`、`output_format` 与尺寸筛选兼容候选（结合 `reference_model` 与原厂归属优先调度原生协议以保留 Gemini `512` 档位与思考参数，耗尽再跨协议切号），选定后持久化 `provider_id` 与 `provider`。
- 价格与策略快照：策略与价格分别读取，已提交任务保留创建时的价格与资金快照，不因执行前策略复核重算历史金额。
- 分组白名单阶段：按 `requested`、`group_mapped` 或 `upstream` 阶段检查；开启限制且名单为空时拒绝全部型号；关闭分组策略后，草稿在重新启用前保持停用。

<a id="creative_task_lifecycle"></a>
## 生命周期

任务状态机（`creative_run_outbox` 持久化 provisioning、settle、release 动作）：

```text
queued -> running -> provider_succeeded -> settlement_pending -> succeeded
queued -> running -> failed/release_pending -> failed
queued -> running -> cancelled/release_pending -> cancelled
queued -> running -> result_lost/release_pending -> result_lost
succeeded -> result_lost
```

终态与降级语义：

| 状态 | 性质 | 计费与恢复语义 |
| --- | --- | --- |
| `succeeded` | 终态 | 结果已存 Redis 且结算完成，可下载与 ack |
| `failed` | 终态 | 不可重试错误或重试耗尽，释放全部预占 |
| `cancelled` | 终态 | 内部取消释放预占；若竞态下 provider 已成功，仍捕获费用并写用量，终态保持 `cancelled` |
| `result_lost` | 终态（非成功） | payload 过期未执行时释放预占；provider 已成功但结果保存/取回丢失（含 410 降级，错误码 `RESULT_EXPIRED`）保持计费，服务端无法恢复图片 |

worker 执行与准入顺序：

1. 预留任务并校验租约，读取用户最新并发配置，通过用户并发槽位做一次非阻塞准入；用户槽位满时保持 `queued`、不计尝试次数并按约 1 秒短延迟重排。
2. 检查任务是否已 `cancelled`，随后委托网关共享生图执行器（`gateway/generation.Run` 与 `gateway/provider/images`）在组内选号、预占提供商并发槽位并执行同轮 `excluded` 切号与号池重试。若组内所有兼容提供商暂时无空闲槽位，任务保持 `queued`、不计尝试次数、不改计费预占并短延迟重排。
3. 选定提供商后幂等推进 `running`，调用上游前回调持久化本次实际 `provider_id` 与 `provider`（凭据按本次提供商实时读取），并发起上游生图请求与健康状态观测。
4. 上游成功后，原子记录成功元数据、输出元数据、结算 token 用量及来源、重算后的 `actual_base_amount_usd` 与 `settle` outbox，再保存 Redis 输出并推进结算。

重试与错误边界：

- 同轮切号与跨轮重排仅适用于能够安全重试的失败，如请求体发出前的连接错误或明确的可重试 HTTP 拒绝。先在同轮内切换合适的提供商。候选耗尽后按 `max_execute_attempts`（默认 3，含首次）递增尝试次数并延迟重排。
- 不可重试错误：客户端参数不合法、内容安全拦截、版权/背诵拦截、参考图不兼容、模型明确拒绝出图、输出图片 URL 下载失败或输出字节校验失败，直接持久化脱敏后的 `error_code` 与 `error_message` 并进入 `release_pending`，不触发同轮切号或跨轮重排。
- 调用前写入 `dispatch_pending`。确认成功时随输出记录清除，不可重试或已耗尽重试次数时随待退款状态和恢复事件一起清除。允许重试时在同一次写入中记录计数、重试时间并清除标记。明确未发出的并发等待不计次数。
- 发送请求体后遇到传输超时、连接中断等故障，若无可靠完成凭证，记录 `provider_outcome_unknown`，保留预占和调用标记，停止自动重发和扣退，管理员须按任务及提供商记录核对。若待退款事务回滚，仍保留调用标记，防止重复生图。
- 生图流中断时保留完整事件和用量。流式与 JSON 成图 URL 共用下载和文件验证，只有 URL 或图片计数不足以确认成功。下载、文件校验或超限失败按下方错误分类释放预占。已验证的文件继续交付，确认成功后在交付阶段丢失的输出记录 `DELIVERY_LOST` 并结算一次。预览帧和单独的 token 计数不证明已成图。

## 幂等

- 请求幂等：`POST /creative/runs` 可选携带 `Idempotency-Key`（最长 255 字符），作用域为当前用户 + 当前工作区。同键且请求指纹一致时直接返回原任务（`idempotent_replay=true`），不重复建单和计费；指纹不一致返回 `409 CREATIVE_IDEMPOTENCY_CONFLICT`。不同工作区使用同键互不干扰。
- 请求指纹构成：对规范化 JSON（分组、模型、操作、prompt/源图/mask 的 sha256、归一化 `image_size`、比例、质量、背景、思考强度与单张输出）做 sha256；仅显式携带 `complexity`、`style`、`input_fidelity`、`output_compression` 或非 PNG 格式时才附加对应项以保持历史默认指纹兼容（`request_fingerprint` 无全局唯一约束）。
- GIF 指纹兼容：GIF 请求额外包含规范化后的输出格式、帧数和帧间隔；默认或显式 PNG 省略这三个字段以兼容历史静态任务。实际返回的 MIME、像素宽高和帧数写入输出元数据，不改写请求指纹。
- 索引与计费去重：部分唯一索引 `(user_id, workspace_id, idempotency_key)` 仅约束带工作区的非空键，迁移前 `workspace_id IS NULL` 的旧任务不参与新幂等查询。全部资金与结算请求经 `usage_billing_dedup` 去重。

## 隐藏执行 Key

创作台需要 API Key 作为计费与用量归属主体，但对用户完全不可见：

- 托管供应：`api_keys.managed_by` 的 CHECK 约束仅允许 `'creative_studio'` 或 `NULL`。创建任务时按用户 + 分组幂等供应隐藏 Key（名称 `creative-studio:{group_id}`，`billing_mode` 固定 `auto`，停用分组回退关闭）。
- 可见性隔离：普通 Key 列表过滤 `managed_by IS NULL`；按 ID 的 get/update/delete 命中托管 Key 时按不存在返回 404，不泄露存在性。
- 用量与级联：写 `usage_logs` 时使用隐藏 Key ID 满足 `usage_logs.api_key_id` 非空约束，对外用量接口自动脱敏托管 Key 秘钥并在前端密钥列显示本地化“创作台”名称；删除用户关联时任务元数据随 `user_id` 级联删除。

<a id="creative_billing"></a>
## 计费

创作台与 API 网关共用生图预估规则和资金分配。页面预览不占额，任务提交时由服务端独立报价。任务分别保存基础单价、整单预计基础费用、默认倍率与高峰因子。每份订阅独立选套餐倍率，按 token 计费时只乘一次高峰因子。提供商成本单独记录。

### 计费模式与预占/结算规则

价格解析顺序固定为：分组关联共享价格配置的 `token` 价卡 -> `image` 价卡 -> 无上下文区间依赖的 `per_request` 价卡 -> 统一目录按张默认价 -> 统一目录 token 默认价。全部未命中时视为未定价，手动填写的零价按免费生效：

| 计费模式 | 预占基础费用（`Reserve`） | 实际结算基础费用（`Capture`） | 高峰倍率与 GIF 口径 |
| --- | --- | --- | --- |
| `image` | 按尺寸档位（`512`/`1K`/`1.5K`/`2K`/`4K`/`8K`，`WxH` 像素尺寸在 `1K`..`4K` 按最长边 `max(width, height)` 折算，最长边超过 4096 且像素面积超过 4K 上限时归入 `8K`；`auto` 按 `2K` 预占）查单张价；GIF 乘请求帧数 | 按成功输出数计算；`auto` 按实测生成图像素宽高重算档位多退少补，GIF 按实际验证帧数重算 | 高峰因子固定 `1`；`image_count=1`，`image_frame_count` 记动画帧数 |
| `per_request` | 按显式默认单次价计 1 次 | 成功输出计 1 次单次价 | 高峰因子固定 `1`；静态图与 GIF 均按单次请求计费 |
| `token` | 按下方模型规则估算，页面与预占使用相同参数 | 上游用量优先，全零时估算 | 预占与结算均叠加分组高峰因子，GIF 按请求帧数近似估算图片输出 |

[固定分辨率计费](routing_and_billing.md#image_billing_dimensions)的组合图片单价在提交时冻结选定分辨率的质量报价及源图单价。完成时依据上游质量回执或提交时的推定质量重算成功输出费，加一次源图费后落库，恢复结算复用已记录金额。无组合报价的历史任务沿用原资金快照。

### 生图 Token 预估与用量来源

| 模型 | 图片输出预估 | 输入与附加项 |
| --- | --- | --- |
| GPT Image 2、2.5、2.6 | 按[官方计算器](https://developers.openai.com/api/docs/guides/image-generation#calculating-costs)的版本和画质选网格，短边按宽高比取最近整数，正中间取偶数。网格面积乘像素修正系数后向上取整，2.6 再乘画质系数并向上取整 | 参考图与蒙版单独计入图片输入。`complexity` 不加价，GIF 只重复单帧图片输出 |
| GPT Image 1 系列 | 按方形或矩形及画质选预设 | 文本与参考图按请求计一次 |
| Gemini 与 Nano Banana | 按[官方模型分辨率表](https://ai.google.dev/gemini-api/docs/pricing)查图片输出。漏报用量时以像素面积估计实际档位，避免把 2048×512 等宽图误判为 2K。超出型号支持档位时沿用请求档位 | Pro 每张参考图按 560 token 预估，思考用量按档位另计 |
| Grok Imagine | 创作台仅接受按张或按次价卡 | token 价卡不进用户目录，直接提交在创建任务和冻结前拒绝。普通网关不受影响 |

1. **展示与预占。** 服务端按「已解析的 `reference_model`（或规范原厂身份） -> 实际发送上游型号 -> 请求公开型号」顺序选择首个已登记生图家族规则，未命中已知家族的自定义型号才回退通用画质预设。浏览器使用 `pricing.token_estimation` 和生效单价就地计算，规则缺失或版本不支持时提示刷新。GPT 的自动画质和自动尺寸分别按 `medium` 和 `1024x1024` 估算，发给提供商时保留 `auto`。自动选择可能产生补扣。
2. **用量归集。** token 任务的六个用量桶中任一个为正即保留整份上游报告，标记 `usage_source=upstream`。不对缺少的单个桶补估。成功出图且全部为零时，使用同一次成功尝试的型号和参考模型，优先按实际输出尺寸估算，尺寸不可读时使用请求参数，标记 `estimated` 并记录 `creative.token_usage_missing_fallback_applied`。历史未知来源和非 token 任务不返回来源标识。
3. **结果恢复。** 来源、计数和实际基础金额随上游成功事实一起提交。恢复结算直接读取持久化结果。缺少有效估算规则时记录 `creative.token_estimation_unavailable`，不伪造 token 计数。

### 资金动作与边界处理

| 请求 ID 前缀 | 触发时机 | 行为与边界处理 |
| --- | --- | --- |
| `creative_hold:{run_id}` | 创建任务时 | `auto` 模式先预留订阅额度、仅冻结未覆盖的钱包余额；免费分组（估价 0）跳过 |
| `creative_capture:{run_id}` | 上游成功结算时 | 按已保存的实际基础费用结算，退回多余占额，剩余费用继续优先使用适用订阅 |
| `creative_release:{run_id}` | 失败、内部取消或未执行丢失时 | 只有确认未扣款的预占才能释放，指纹冲突或缺少应有凭证时保留待办并核对 |
| `creative_settle:{run_id}` | 写入 `usage_logs` 时 | `BillingMode` 取任务持久化的 `image`/`per_request`/`token`，同步写入标准化计费档位 `image_size`（`512`/`1K`/`1.5K`/`2K`/`4K`/`8K`）、输入输出尺寸与来源明细（`image_input_size`/`image_output_size`/`image_size_source`/`image_size_breakdown`）、结算 token 6 桶、`ImageCount`、`ProviderStatsCost` 与提供商本地消费限额累计 |

关键计费边界：

- 即使实测费用高于预估、原预占为零，或其他任务刚退回订阅额度，也按[统一规则](routing_and_billing.md#usage_settlement)处理整个未覆盖部分。接口展示的冻结额只含钱包尚未释放的总额。API 软预占和订阅占额不显示在钱包中。临时争用返回 429，实际余额不足返回 402。
- 任务资金状态与交付状态分开。实扣凭证保存各来源金额、倍率、计价分项和提供商成本。用量补写复用首次实扣。若已释放后才确认上游成功，按没有冻结的实际状态结算一次。已记账后迟到的释放不能再退款。
- 进入待释放和写恢复事件同事务提交。恢复时也检查已取消、上游成功但尚未完成记账的任务。通知完成两分钟后若仍有排队或资金待办，按状态索引限量补发。已进入 `running` 的任务只在没有未确认调用、没有上游成功记录且重试时间已到时恢复执行。恢复前核对就绪、延迟、活跃和任务锁状态。
- 管理员手动重置额度请等占用该订阅的任务结束，避免同一窗口内退额冲减新消费。
- 终态与异常计费：provider 已成功但进入 `result_lost`（已捕获）或竞态 `cancelled` 时，均保持按实际成功输出计费并写用量；payload 过期导致 provider 未执行的 `result_lost` 释放预占。

## Redis 临时数据

输入载荷、源图、mask 与输出图片本体仅存于 Redis 临时键，TTL 为 `creative.transient_ttl_seconds`（默认 1800 秒）。Redis 不可用时创建任务 fail-closed 拒绝：

| 键 | 内容 | 清理方式 |
| --- | --- | --- |
| `creative:payload:{run_id}` | 执行载荷 JSON（含 prompt 明文、模型、操作、计数、指纹；不含图片字节） | TTL 或 `DeleteRunTransient` |
| `creative:input:{run_id}:{idx}` | 单张源图字节 | TTL 或 `DeleteRunTransient` |
| `creative:mask:{run_id}` | mask 字节 | TTL 或 `DeleteRunTransient` |
| `creative:output:{run_id}:{index}` | 单张生成图字节 | TTL、ack 即删或 `DeleteRunTransient` |

### 输出交付、队列协调与后台清理

- 输出写入事务顺序：先在 PostgreSQL 单事务记录供应商成功时间、实际提供商、输出元数据（含 `transient_expires_at` 上限）和 `settle` outbox，再保存 Redis 输出（最多 3 次、间隔 1 秒、不超过 4 MiB 时总预算 5 秒，更大时 60 秒；进程停止或失租立即中止）。
- 大图传输：按 4 MiB 分段定偏移写入独立的带过期时间临时键，核对完整长度后原子发布为原格式 Redis String。重试不延长原有截止时间。结算只核对键长度和已知的 `byte_size`，下载分段取回。
- 输出丢失与恢复：保存重试耗尽或确认丢失时，按成功图片计一次费并转 `result_lost`，不重调模型；Redis 读取故障时任务保持待恢复；仅输出可读且结算完成后才进入 `succeeded`。
- 队列与租约：`creative:queue:*` 含 ready 列表、delayed/active 有序集合、inflight 键（TTL 7 天）和锁键（TTL 300 秒），入队与预留经 Lua 原子执行。每次领取生成 lease token，失租 worker 立即取消执行 context 并停止写任何状态。
- 后台 worker 池：`creative.queue_worker_enabled` 默认开启，启动 `creative_worker_count`（默认 128）个 worker、1 个 delayed mover、1 个 stale active recovery 和 2 个 reconciler（outbox 与 transient）；worker 数量可通过管理端热更新，见[HTTP 接口](../interfaces/http_api.md)。
- 清理任务职责：`creative_run_outbox` reconciler 恢复 provisioning/settle/release；transient reconciler 每 5 分钟扫描终态任务，删除 `completed_at` 距今至少 10 分钟的临时键（即使未 ack 且在 TTL 内），实际删除受轮询、批次上限与失败重试影响。

## 审核无留存

创建任务时，将 prompt、按上传顺序排列的全部源图及末尾的 mask 作为预提取内容送审，保留 Images 审核类别与哈希口径，且强制开启 `ContentModerationCheckInput.NoMediaRetention`：

- 无媒体留存：审核日志仅记输入 hash、类别、分数与决策元数据，不做命中媒体快照，不保存 `input_excerpt` 与正文输入项，避免审核记录和 Ops 日志留存 base64 图片或 prompt 明文。
- 失败与阻断：审核服务自身异常 fail-open（记日志不阻断创作台）；命中拦截策略返回 `403 CREATIVE_CONTENT_BLOCKED`。

通用审核模式与优先级规则见[内容审核与风险处置](content_moderation.md)。

## 提供商说明

创作台根据已验证的参数和临时素材直接构造[生图 IR](../architecture/protocol_conversion.md#image_conversion)，与网关共用生图执行层。

执行超时 `creative.execute_timeout_seconds`（默认 300 秒），遵守[图片响应容量](../interfaces/configuration.md#image_response_limits)并按 sha256 去重；上游响应同步驱动健康冷却/恢复、用户侧错误 EWMA 豁免、错误透传匹配及零正文留存的 Ops 错误入队（`inbound_endpoint="/v1/creative/runs"`）：

| 平台 | 端点与协议 | 尺寸模式与原生参数 | 输出解析与限制 |
| --- | --- | --- | --- |
| `openai` | `generate` 走 `/v1/images/generations`（JSON）；`edit`/`inpaint` 走 `/v1/images/edits`（multipart，多源图 + mask） | `gpt-image-2/2.5/2.6*` 为 `custom_dimensions`（`auto` 或 16px 步进 `WxH`，单边 480 至 3840、总面积 655,360 至 8,294,400 px²、长宽比上限 3:1）；`gpt-image-1*` 与 `dall-e-2/3` 为 `pixel_presets`；支持 `output_format`（`png`/`jpeg`/`webp`/`gif`）、`output_compression`、`background`、`quality`、`gpt-image-2.6*` 的 `complexity`、`dall-e-3` 的 `style` 及非 OAuth `edit`/`inpaint` 的 `input_fidelity`；仅流式端点传 `stream=true` 与 `partial_images=0` | 提取多模态 token `usage`；优先解码 Base64，否则回填下载 URL（失败 `IMAGE_DOWNLOAD_FAILED`；GIF 或图像校验失败 `INVALID_IMAGE_OUTPUT`），下载与凭据隔离见 [OpenAI 上游](../interfaces/openai_upstream.md#images_url_backfill) |
| `grok` | `generate` 走 `/v1/images/generations`；`edit` 走 JSON 格式 `/v1/images/edits` | `resolution_and_aspect`（分辨率档位 + 比例）与 `grok-imagine-image-2.0` 的 `quality`；单源图用 `image`，多源图用 `images` 数组（最多 3 张）；固定 `n=1` 与 `response_format: "b64_json"` | 提取 `usage`（若有）；识别内容安全拒绝并跳过账号健康惩罚；不支持 `inpaint` |
| `gemini` | `generate` 与参考图 `edit` 统一走原生 `generateContent` | `resolution_and_aspect`（含 `512`/`1K`/`2K`/`4K`/`8K` 与扩展长宽比）及支持透明通道模型的 `background`（`TRANSPARENT`/`OPAQUE`）放入 `generationConfig.imageConfig`；支持思考的模型附 `thinkingConfig`（默认取目录 `default_thinking_level`）且 `includeThoughts=false`；API Key 用 `x-goog-api-key`，Vertex/OAuth 用 Bearer token | 提取 `usageMetadata` 多模态明细；取首候选最后一张有效非思考图为最终输出；精确分类 HTTP 200 下 `IMAGE_SAFETY`/`PROHIBITED_CONTENT`/`RECITATION`/`NO_IMAGE` 与纯文本拒答；不支持 `inpaint` |

用户侧失败诊断与零留存脱敏：

| `error_code` | 含义 | 重试与切号行为 |
| --- | --- | --- |
| `CONTENT_POLICY_BLOCKED` | 提示词或参考图触发内容安全策略 | 不切号、不重排，豁免提供商健康扣分 |
| `COPYRIGHT_OR_RECITATION_BLOCKED` | 触发版权、商标或受保护形象限制 | 不切号、不重排，豁免提供商健康扣分 |
| `MODEL_NO_IMAGE_RETURNED` | 模型仅返回文字说明而未生成图片（提示词含糊或编辑指令冲突） | 不切号、不重排，豁免提供商健康扣分 |
| `UNSUPPORTED_IMAGE_INPUT` | 参考图或蒙版尺寸、格式、比例不被目标模型接受 | 不切号、不重排，豁免提供商健康扣分 |
| `INVALID_REQUEST_PARAMS` | 参数组合不被当前模型或上游端点支持 | 不切号、不重排，豁免提供商健康扣分 |
| `RATE_LIMITED` | 同轮所有可用提供商均处于限流或配额耗尽状态 | 同轮先切号，耗尽后按预算延迟重排 |
| `UPSTREAM_UNAVAILABLE` | 上游服务超时、网络中断或 5xx 故障 | 同轮先切号，耗尽后按预算延迟重排 |
| `IMAGE_DOWNLOAD_FAILED` | 上游已生成临时图片 URL 但回填下载失败 | 终止任务并释放预占，不重复调用生图 |
| `IMAGE_RESPONSE_TOO_LARGE` | 上游响应、事件或聚合载荷超限 | 释放预占，不重复调用 |
| `IMAGE_OUTPUT_TOO_LARGE` | 单张图片文件超限 | 释放预占，不重复调用 |
| `INVALID_IMAGE_RESPONSE` | 上游 JSON 语法或图片响应结构无效 | 释放预占，不重复调用 |
| `INVALID_IMAGE_OUTPUT` | 图片或 GIF 字节损坏或无法解码 | 终止任务并释放预占，不重复调用生图 |

写入 `creative_runs.error_message` 的诊断文本依次经错误透传规则匹配、凭据与内部地址脱敏、HTML/JSON/堆栈拦截及用户 `prompt` 片段剥离（截断至 280 Unicode 码点）；携带第三方中转品牌（如 Adobe、Azure）的通用拦截文案收敛为中性说明，前端按 `error_code` 展示本地化排障建议。

能力边界与管理员候选：

- 未开放内部控制项：OpenAI `moderation`/`stream`/`partial_images` 由服务端按站点策略固定；Gemini `includeThoughts`/`temperature`/`topP`/`topK`/`seed`/Search grounding/`candidateCount` 不向创作台开放，不返回中间 thought image。
- 尺寸模式与自定义别名：模型尺寸控件由解析后的 `size_mode`、`image_sizes`、`pixel_sizes` 与 `custom_size` 决定，与是否配置尺寸覆盖价无关。自定义别名按最终上游型号解析目录属性，第三方 OpenAI 兼容中继或跨协议别名也可通过 `model_attribute_configs` 的 `reference_model` 继承原厂模型能力。
- 管理员候选接口：`GET /api/v1/admin/settings/creative-model-candidates` 返回所有 active、启用图片生成且有可调度图片模型的分组与模型，不按管理员个人分组权限过滤（支持配置 exclusive 分组），操作集合汇总组内健康提供商支持能力的并集。

## 前端本地存储

### 路由守卫与画布交互

- 入口与守卫：`/creative` 要求登录并经 `requiresCreative` 守卫（`creative_enabled === false` 时普通用户跳 `/dashboard`、管理员跳 `/admin/settings`）。
- 动态控件与预估：输入区完全按当前模型的 `size_mode` 与能力字段切换控件，`token` 模式实时展示动态预估价（自动参数与 GIF 提示可能存在结算偏差）；仅对当前会话内新产生的失败/过期任务弹出单次诊断横幅，打开页面不回放历史失败。
- 输入与蒙版：系统拖入 PNG/JPEG/WebP 直接存为源素材，历史缩略图复用本地输出素材；局部重绘笔迹绘于独立 mask 画布，提交时导出为与首张源图自然尺寸一致的白底透明 PNG。

### GIF 封面与播放

- 存储与画布表现：原始 GIF 字节存于 IndexedDB，历史列表直接动画播放；画布默认显独立 PNG 封面，选中后居中显播放按钮，点击转圈解码并按实际帧间隔循环播放，缩小后的停止按钮移至左上角（拖动、缩放、旋转与层级保持不变）。
- 释放与限制：停止、取消选中、移除、页面隐藏或离开创作台时恢复封面并释放播放资源。下载保留原始 GIF；GIF 不可作为编辑、裁剪或蒙版重绘输入，防止隐式转静态图。格式、帧数与帧间隔随草稿和历史参数保存。

### 输出取回、余额同步与幂等

- 轮询与取回：每 3 秒经 `GET /creative/runs/active` 游标同步进行中任务，历史页仅拉元数据与批量输出状态，终态从 `pollStates` 清理。`succeeded` 任务拉取未 ack 输出（300 秒超时、网络/5xx 指数退避），验证非空 Blob 和已知的 `byte_size` 后写 IndexedDB，再调 ack 并自动上画布。短读只重试下载。
- 刷新恢复与容错：进入页面或手动刷新对未 ack 的 `succeeded` 输出走同一取回流程（本地已有只重试 ack）。单输出 410/`result_lost` 或本地写入失败仅标该输出缺失；ack 失败保留本地素材待后续重试。
- 余额与幂等重试：任务新增、状态变化或移出活动列表时，串行刷新共享用户资料以更新顶栏余额与冻结额（排序与 ack 变化不触发，与图片下载独立，失败仅记日志）。创建失败重试复用同一 `Idempotency-Key`，成功后重置。

### IndexedDB 结构与数据丢失边界

- 数据库对象仓库：IndexedDB `tokenrouter-creative-studio`（v1）含 `assets`（源图/输出 Blob）、`scenes`（画布 JSON 快照，以 `asset://<key>` 占位，恢复时缺失图跳过并重建 `runId + outputIndex -> 画布对象` 映射）和 `settings`（模型/参数/提示词草稿及 `run:<runId>` 最近 200 条提交快照）。
- 快照刷盘与安全边界：画布恢复完成前不执行外部上板或覆写快照，变更防抖约 1 秒并在页面隐藏/卸载时刷盘；图片绝不以 base64 进入 localStorage。
- 工作区与清空：`localStorage` 的 `creative:workspaceId` 存高熵 UUID 供同源标签共享；清空本机数据会删除 IndexedDB 并旋转工作区 ID，旧历史立即隐藏，新任务进入新工作区。
- 历史参数来源：操作、尺寸、比例、输出格式、GIF 帧数与帧间隔、输出实际宽高、计费模式、结算费用、token 用量与估算来源标识、错误诊断码取服务端字段（旧记录缺省字段回退本机快照）；提示词、分组名、参考图张数及扩展提交项（画质、复杂度、风格、参考图保真度、背景、压缩率、思考强度）取本机 IndexedDB `run:<runId>`（发请求前采样、创建成功后写入，读写失败仅记日志；缺失记录显示“本机没有这次任务的提示词记录”）。
- 丢失条件：自动恢复仅适用于服务端 `succeeded`、未 ack 且 transient 未过期的输出；已 ack、已过期或本地写入失败且无 Blob 的输出显示“素材缺失”。本地配额不足提示下载备份；清理站点数据将清空全部素材并新建工作区，无跨设备同步。

## 配置

进程配置定义在 `backend/internal/config/runtime_domains.go`（默认值见 `backend/internal/config/defaults.go` 与 `deploy/config.example.yaml`）：

```yaml
creative:
  enabled: true                       # 创作台 HTTP API 开关
  queue_worker_enabled: true          # 创作台队列 worker 开关
  transient_ttl_seconds: 1800         # 输入载荷与临时输出保留时间（秒）
  max_asset_bytes: 33554432           # 源图单文件上传上限（32 MiB）
  max_total_input_bytes: 67108864     # 单次任务输入总量上限（64 MiB）
  max_prompt_chars: 8000              # prompt 最大 Unicode code point 数
  default_image_size: "1K"
  execute_timeout_seconds: 300        # 单次上游执行调用超时
  max_execute_attempts: 3             # provider 瞬时错误最大执行次数（含首次）
  queue:
    ready_key: "creative:queue:ready"
    delayed_key: "creative:queue:delayed"
    active_key: "creative:queue:active"
    inflight_key_prefix: "creative:queue:inflight:"
    lock_key_prefix: "creative:queue:lock:"
    inflight_ttl_seconds: 604800
    job_lock_ttl_seconds: 300
    default_requeue_delay_seconds: 30
    error_retry_delay_seconds: 60
    lock_conflict_delay_seconds: 5
    stale_active_after_seconds: 600
    delayed_mover_interval_seconds: 5
    recovery_interval_seconds: 300
    delayed_move_limit: 100
    recover_limit: 100
```

配置与并发约束：

- 校验规则：`max_total_input_bytes` 不得小于 `max_asset_bytes`；启用队列时 `creative.queue` 下全部键非空。`enabled` 与 `queue_worker_enabled` 默认开启，但缺少 Redis 时任务创建失败。
- 运行时开关：数据库 `creative_enabled`（默认 `true`，管理端“功能特性”页切换，经公开设置下发）须与 `creative.enabled` 同时开启才可用，请求期读取判定；`creative_worker_count`（默认 128，正整数）保存后热更新 worker 池。
- 并发控制：创作台不使用 HTTP 网关的进程级图片 limiter，并发由 worker 池、用户 Redis 并发槽位与提供商调度槽位共同约束。

## 运维检查清单

- 确认 Redis 可用（临时存储与队列均依赖 Redis）。
- 确认 `creative.enabled`、数据库开关 `creative_enabled` 与 `creative.queue_worker_enabled` 已启用。
- 确认目标分组已启用图片生成；未配尺寸价时按完整型号查目录价，提供商模型映射按已保存配置执行，GPT Image 2 无 4K 覆盖价时仍以默认价开放 4K。
- 确认上游凭据有效（Gemini API Key / Vertex / OAuth、OpenAI、xAI）。
- 确认价格配置价卡与分组有效倍率，验证 hold / capture / release 行为。
- 临时输出默认 TTL 30 分钟，终态清理最早在完成 10 分钟后提前删除；调大 `transient_ttl_seconds` 仅延长 Redis 过期上限，客户端应及时取回。
- 排查 `result_lost` 时先核对取回与 ack 时机、Redis TTL 与终态清理，再查 worker 日志。

## 安全检查清单

- PostgreSQL 不存图片字节、mask、prompt 明文或 provider 原始响应；prompt 与幂等指纹仅存不可逆 sha256。
- 日志与审核记录不含 base64 图片或 prompt 明文（审核强制开启无媒体留存）。
- 数据库备份不含创作台素材本体；恢复数据库不会恢复 Redis 临时输出。
- 全部用户任务路由按用户 + 浏览器工作区隔离归属；隐藏执行 Key 返回 404 掩盖存在性。
- 内部取消与失败路径释放预占并清理临时键；ack 即删临时输出。
- 返回客户端并落库的 `error_message` 先经错误透传规则、`logredact` 凭据/地址脱敏、HTML/JSON/堆栈拦截以及用户 `prompt` 原文与片段剥离（截断至 280 Unicode 码点），再经 `SanitizeCreativeMessage` 清理控制字符与无效 UTF-8；Ops 错误日志同样强制清空请求体与提示词摘要。

相关文档：[内容审核与风险处置](content_moderation.md)、[路由与结算](routing_and_billing.md)、[HTTP 接口](../interfaces/http_api.md)、[配置](../interfaces/configuration.md)。
