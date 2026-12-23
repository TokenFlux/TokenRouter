# 全协议网关的执行边界

**已采纳，2026-12-18。** 业务操作决定如何管理资源、恢复和结算。目标协议决定如何编码请求与读取响应。平台适配器负责凭据、方言及传输差异。客户端协议决定准入和最终交付格式。

## 问题和取舍

OpenAI、DeepSeek、Kimi 等平台可共用部分执行能力。一个兼容平台可能同时提供 Chat 和 Messages。反过来，同一个 Responses 端点可以承接普通对话、图片工具、搜索或 WebSocket 的 HTTP 桥接。仅凭平台或上游路径都推不出一次请求的完成条件。

| 方案 | 评估 |
| --- | --- |
| 以平台为单位复制整条执行流程 | 便于放置认证特例，多个平台共用的 Messages 恢复与计量规则容易分叉 |
| 仅按上游协议分派 | 便于复用读写器，难以表达同一端点的对话与生图重试差异 |
| 所有操作共用一个执行接口和一份 IR | 会把文件、任务、会话和查询的可选状态带进普通请求，削弱生命周期约束 |
| **业务流程与协议适配分离** | 保留少量专用执行契约，路由、平台和完成器之间传递明确的操作及观测，代价是需要校验跨层计划一致性 |

<a id="attempt_contract"></a>
## 单次尝试的契约

1. 入口读取客户端协议、原始请求和业务约束。路由在候选快照上结合模型映射与能力规则，产生带 `ExecutionPlan` 的 `CandidatePlan`。公开能力配置仍只有[协议目录](../interfaces/protocol_capabilities.md#protocol_catalog)。
2. 文本入口在完整提供商记录上复核计划。查价、参数策略和派发共享该尝试的私有目标。修复凭据或签名时重建请求，不再选择提供商。换号和下一轮重新复核。
3. 兼容入口在选定端点前完成来源相关的校验。Cursor 形态的 Chat 直达 Messages 时保留原始 `input`，由目标编解码器做一次转换。原生端点、协议转换和工具适配遵守[单一 IR 决策](protocol_conversion_ir_refactor.md)。
4. 每次交换保留请求、计费、上游及上游响应模型。原生用量和兼容视图分别保存。完成阶段按快照中的输入口径处理缓存，按业务实际收据选择计量单位。HTTP 输出与资金提交分别拥有独立的错误边界。

同一条路径中，HTTP 提交、重试窗口关闭、首个业务输出、上游已产生成本、可结算用量、客户端断开分别观察。保活可能先于业务输出。成功成图后即使下载失败也不能再次生成。详细规则见[转发与流式输出](../architecture/gateway_request_lifecycle.md#protocol_conversion_boundary)。

## 生命周期和执行所有权

| 生命周期 | 典型入口 | 资源与完成边界 |
| --- | --- | --- |
| 请求 | 对话、图片、语音、向量、OCR、搜索、决策、压缩 | 尝试持有上游资源。重试沿用调用方请求身份，结果和错误可同时返回 |
| 任务 | 视频生成、编辑、扩展，创作台 | 视频提交保留归属与计费快照，查询或下载可认领一次结算。创作台使用独立队列和资金事务 |
| 会话 | Responses WS、Realtime | WS 按轮次准入和计费。实时语音按会话持槽 |
| 资源 | 视频状态与内容、声音子资源 | 依据原任务、资源或会话鉴权。视频绑定创建提供商。模型列表和用量查询仍由本地接口负责 |

计数复用原协议准入和适用的原生计数或本地估算，独立于生成完成。创作台、分组探针、手动与定时测试按需要复用路线、采样约束、请求与交换能力，同时保留各自的[任务状态机](../domains/creative_studio.md#creative_task_lifecycle)和[探针参数及系统成本](../operations/provider_maintenance.md#provider_probe_parameters)。

### 业务与 HTTP 的分界

`app` 组装路由方法和具体能力。业务的 `httpapi` 子包处理本业务的输入与交付，核心决定换号、资源持有期限和完成资格。共享 HTTP 交换由 `httpapi/exchange` 承接，调用者显式传入已选目标。原生或转换的响应都从同一处交还观察结果。通用路由和协议读取器均不负责重新选择提供商。

向量和独立 Alpha 搜索共用 `inference` 的释放、反馈与完成顺序，分组策略和重选预算归各自适配器。SystemOne 同号等待保留槽位，且每次派发重新核资。声音资源写入受未知结果保护，实时语音持有会话租约。这三类操作各自保留执行流程。WebSocket 按连接管理租约，按逻辑轮次冻结凭据复核、审核和计量证据。

## 模块迁移对照

下表的相对路径以 `backend/internal/gateway/` 为起点。跨到外部模块时显式标注 `internal/`。

| 原职责 | 当前归属 |
| --- | --- |
| `text` | `conversation` 管理对话，`counting` 管理计数，`failover` 共享选择与失败证据 |
| `forward` | `execution` 持有原生结果与类型化观测，`conversation` 编排转换，`failover` 负责错误与恢复，`requeststate` 采集响应模型 |
| `provider/openaiforward` | `provider/compat` 负责兼容入口，`provider/responses`、`provider/chat`、`provider/messages` 分别执行目标协议。Messages 请求构造和响应读取移入 `internal/upstream/anthropic` |
| `provider/messageforward` | `provider/messages` 负责官方和兼容端点适配，原生与转换按目标共用 Messages 编码和签名恢复 |
| `provider/googleforward` | `provider/generatecontent` 保留 Gemini 和 Antigravity 方言，采样许可由 `internal/provider/modelrules` 与探针共享 |
| `provider/grokforward` | `provider/responses` 内的 Grok 组合请求和图片描述，Grok 媒体仍有独立执行入口 |
| `provider/imageforward` | `image` 还原创作台 IR，`provider/images` 负责能力适配和执行，`generation` 负责生成尝试 |
| `media` | `generation`、`image`、`video`、`audio`、`realtime`、`inference`、`searchtools`，模型提取归 `requeststate` |
| HTTP 中的工具重试与视频完成 | `failover`、`video`。HTTP 层继续管理输出头、上传读取与边界、同步写出和终态呈现 |
| 提供商认证和观测 | `provider/credentials`、`provider/health` 与已有 `provider/transport`，凭据存储仍归 `internal/provider` |
| 其余独立生命周期 | `ws`、`compact`、`systemone`、`session`、`completion` 保留专用规则并使用共享执行证据 |

<a id="decision_log"></a>
## 行为差异裁决

**001，转换到 Messages 的签名恢复。** 同一 HTTP 400 错误在完整 JSON 后返回 `unexpected EOF`，旧官方路径发送一次，兼容路径发送两次。用户选定 A，见提交 `14925b60f`。两条路径均在完整合法对象匹配签名错误且能剥离历史签名时同号重试一次。截断、重复键、尾随文档和其他错误不触发该恢复。

以下四项在重构前的基线中也能复现。经用户确认，按下表切换行为，保留已有数据库和 Redis 格式。

| 裁决 | 原有风险 | 采用的规则 |
| --- | --- | --- |
| 002 视频归属 | 普通调度会在核对提供商前改写同名的粘性键 | 创建时保存归属，状态与下载只读绑定，原目标不可用时拒绝本次读取 |
| 003 视频完成 | 下载断流丢失已确认的完成证据 | 完成判据以状态和视频地址为准，下载前捕获收据，交付错误单独处理 |
| 004 完成提交 | 队列拒绝已认领的结算任务，后续轮询受原认领阻挡 | 视频认领使用强制提交，执行失败后在独立超时内释放认领 |
| 005 签名恢复 | 同号普通重试会重新获得一次签名修复额度 | 同请求同提供商只修复一次，普通重试重放已确认的处理，其他提供商从原请求构造 |

视频规则见[媒体访问与结算](../interfaces/grok_upstream.md)，签名处理见[Anthropic 上游](../interfaces/anthropic_upstream.md)。发布后不会自动修复在旧版本中已被错误改写的历史绑定，也不追溯补扣。

智谱自适应 Messages 的默认端点曾在迁移中误选 Chat。原回归测试确定应保留 Messages 优先，修复已纳入提交 `657a8e1a4`。此处没有修改行为基线。

本次切换不引入双发或长期兼容开关。路线统计和基准见[验收记录](gateway_execution_validation.md)。发布前按[网关验证流程](../operations/development_workflow.md#protocol_conversion_testing)检查实现与场景归属，再按[版本切换说明](../operations/upgrade_notes.md#gateway_execution_cutover)排空和核验。
