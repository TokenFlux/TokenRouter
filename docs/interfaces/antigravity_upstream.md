# Antigravity 上游

本文记录 Antigravity 平台的 OAuth 接入、Claude 与 Gemini 专用端点、协议转换、跨平台分组选号、模型额度与失败恢复规则。终端用户使用教程与未经验证的上游能力不在本文范围内；完整分类见[上游提供商能力矩阵](upstream_provider_matrix.md)。

## 章节导航

- [提供商与凭据](#antigravity_account_contract)：OAuth 接入、已移除的静态接入、project 校验与隐私脱敏。
- [专用端点与协议适配](#专用端点与协议适配)：`/antigravity/*` 强制平台路由、协议转换链路、输出上限与 thinking 控制。
- [跨平台分组选号与模型额度](#跨平台分组选号与模型额度)：多平台同组、模型映射与白名单顺序、配额与计费归属。
- [失败与恢复](#失败与恢复)：RetryInfo、容量冷却、粘性绑定清理与回归测试范围。
- [平台执行与提供商职责](#antigravity_native_execution)：流生命周期复用、令牌刷新预算、探测与错误观测顺序。

<a id="antigravity_account_contract"></a>
## 提供商与凭据

Antigravity 平台标识为 `antigravity`，仅支持 `oauth` 提供商：

- 授权流程：管理端通过 `/api/v1/admin/antigravity/oauth/*` 生成授权 URL（含 `aicode` 等客户端权限范围）、交换 code 或校验/刷新 refresh token，再由通用提供商接口持久化；access token 在使用前自动刷新。
- 运行时元数据：project ID、订阅与 tier、privacy mode、额度及上游 User-Agent（默认 Hub `2.33.0` 格式，低于 `2.23.0` 的已存版本自动抬升至 `2.33.0`）存为提供商与运行时元数据。
- 原生协议与外壳：目录声明平台适配版 GenerateContent，Messages、Responses 与 Chat 经分组转换开放（见[统一协议能力](protocol_capabilities.md)）；出站发往 `v1internal` 并封装 `project`、`model`、`request` 外壳。
- 多端点优先级与回退：自动模式下付费账号（Pro / Ultra）在转发与配额查询中优先使用 `[daily-cloudcode-pa, cloudcode-pa]`，遇 `404`、URL 级 `429` 或连接错误回退至 `prod`（配额查询遇 `401` 或 `5xx` 同样回退）；免费账号固定走 `prod`。
- 已移除静态接入：API Key 与历史 `upstream` 接入已移除，迁移 `286` 停用存量静态提供商并保留记录 ID、凭据、分组关联与历史用量引用。接入中转网关时应按对应协议创建 Anthropic 或 Gemini API Key 提供商（填完整网关前缀）；Google 官方 Gemini Key 使用 Gemini 提供商。
- 项目发现与建号校验：交互式换码与 refresh token 校验依次尝试 `loadCodeAssist`、`onboardUser`（含 `GET /v1internal/{name}` 轮询）与 Cloud Resource Manager 回退；仍缺少有效 GCP project ID 或填入纯数字 Project Number 时拒绝建号。
- 免重登补填与非破坏性刷新：换码遇到缺项目、`SERVICE_DISABLED` 或 `VALIDATION_REQUIRED` 时在原会话 TTL 内保留已换取令牌，支持管理员补填 `project_id` 或完成验证后直接重试换码；凭据刷新保留已有 `project_id`。
- 隐私与脱敏：导入、凭据刷新与批量导入后检查并设置适用隐私状态；凭据、refresh token、project ID 与上游内部标识永不暴露在客户端错误或模型列表中。

## 专用端点与协议适配

### 专用端点

专用路由在 API Key 鉴权前写入 `ForcePlatform=antigravity`，仅选择 Antigravity 提供商，同时完整执行请求体限制、client request ID、Ops 错误日志、endpoint 归一化、分组/团队/模型/协议权限及订阅与余额准入：

| 入口 | 客户端协议 | 说明 |
| --- | --- | --- |
| `GET /antigravity/models` | Claude 模型列表 | 返回当前 Key 与分组可请求的 Antigravity 模型 |
| `POST /antigravity/v1/messages` | Anthropic Messages | 转换并转发 Claude 请求 |
| `POST /antigravity/v1/messages/count_tokens` | Anthropic token count | 路由保留，当前返回 `404`，客户端改用本地估算 |
| `GET /antigravity/v1/models`、`/usage` | Claude 自省接口 | 模型列表与 Key 用量 |
| `/antigravity/v1beta/models/*` | Gemini v1beta | list、get、generate、stream、countTokens 等接口 |

Claude Code 将 base URL 设为部署地址的 `/antigravity` 并填写 TokenRouter Key；Gemini 入口的 `x-goog-api-key` 同样填写 TokenRouter Key。

通用入口与 `/antigravity/*` 均按最终分组执行协议门禁，Gemini GET 模型列表不受生成协议开关影响（见[统一协议能力](protocol_capabilities.md#group_protocol_routes)）。

### 协议转换与控制参数

- 统一单跳转换：Messages、Responses 与 Chat（含带顶层 `input` 的 Cursor 请求）选中 Antigravity OAuth 时，经 `protocol/convert`（Antigravity schema 方言与调用关联记忆）单跳编码为 `v1internal` 请求并由合并读取器转回原协议。
- 工具与搜索映射：按客户端显式 `tool_choice` 与 `stop_sequences` 映射，OpenAI 兼容入口保持原工具名直发，`web_search` 提升为标准 `googleSearch` 且保持已选模型；每次 failover 重建交换状态，真实语义输出提交后停止换号。
- Gemini 原生链路：`/antigravity/v1beta/*` 保持 Google 错误与流格式，不经过 OpenAI envelope。
- 输出上限：省略上限时不注入默认 `maxOutputTokens`；显式上限不高于正数思考预算时先抬升至 `thinkingBudget + 1000`，再与目录值及路线封顶取较小值（覆盖规则见[统一解析器](model_catalog_and_marketplace.md#model_attributes)）。
- 路线封顶值：`claude-*` 模型或 Chat 转换路线受 `64000` 封顶；非 `claude-*` 的 Messages 与 Responses 路线受 `65000` 封顶。
- Claude 模型族思考连续性：Opus 4.6/4.7/4.8 adaptive 用 `24576` 预算；`claude-*` 使用独立 `trc1:antigravity_claude` 信封（无令牌思考降级为文本并清空当轮 `thinkingConfig`，可恢复失败依次剥离思考、降级工具文本或修正预算）。
- Gemini 模型族思考连续性：`gemini-*` 与标准 Gemini 共用 `trc1:gemini` 信封，可恢复失败执行占位签名替换或 `404` 备用模型切换。
- 模块归属：通用报文、中间表示、七键 schema 白名单清理与流状态归 `protocol/{gemini,google,ir,codec,convert}`；`v1internal` 外壳、幂等身份补丁、模型回退与恢复策略归 `upstream/antigravity`；授权、项目发现与健康归 `provider`。

## 跨平台分组选号与模型额度

- 跨平台同组：Antigravity 可与其他平台加入同一分组，无需混合调度开关；选择器依次校验成员、模型范围、协议路线、状态、额度与并发，`/antigravity/*` 强制 Antigravity 平台。
- 归属与失效：客户端协议决定响应格式，分组决定权限/倍率/策略，选中提供商决定上游认证与传输。提供商移出分组或资格变更后刷新共享快照与平台桶；既有会话仍受签名、会话隔离与粘性调度规则约束。
- 模型与身份补丁：候选来自[统一模型目录](model_catalog_and_marketplace.md#model_catalog_resolution)，空白名单允许任意型号；`claude-*` 与 `gemini-*` 每请求读取 `identity_patch_prompt`（空值回退默认提示词）并幂等前置。
- 模型解析顺序（最终模型不进行二次提供商映射）：

1. 执行一次管理员配置的提供商模型映射（未命中沿用请求模型名）。
2. 附加本次请求的 thinking 后缀（若有）。
3. 校验最终模型白名单（仅允许 thinking 变体时基础名加 thinking 通过；仅允许基础名时 thinking 请求被拒）。

- 额度汇总查询：结合 `retrieveUserQuotaSummary`（按 `Gemini` 与 `Claude & GPT` 两组汇总 7d/5h 窗口及本地请求、Token、成本与扣费统计，缺省回退 `fetchAvailableModels` 单模型 5h 配额）与可选 AI Credits。
- 主动刷新与档位回填：主动查询支持 `force=true` 绕过缓存，并在观测到有效订阅档位时回填 `credentials.plan_type`。
- 限流分类与计费隔离：`429`/`503` 区分模型限流、credits 用尽与共享容量不足。上游提供商额度独立于用户余额、订阅和 Key 限额；使用记录 `platform` 记实际执行提供商，提供商成本与用户售价分别解析，选中 Antigravity 不改变用户价格。

## 失败与恢复

- 原生和转换入口保留触发换号的真实状态码、响应头及错误正文。结构化 `429` 仍按 `429` 应用监控和管理员规则。只有预检命中本地冷却且缺少上游响应时，才用禁止重开的 `503` 表达不可用。
- 可确认请求尚未发出的建连失败交给外层决定换号。请求可能已发送时停止普通重放。签名或思考预算修复后再次失败，按最新的交换结果处理。
- 短时 `RetryInfo` 与共享容量信号进入统一同号重试预算。长时模型限流写入模型或提供商窗口并请求换号，只有一个提供商时也须遵守冷却。
- 模型不存在时保留原始模型失败，换号和签名修复沿用同一模型。兼容五小时摘要选择利用率最高的五小时窗口，同率取最早有效重置时间。结构化窗口均缺失时使用模型分组摘要，周额度不补作五小时额度。
- 模型限流需要换号时，先尝试记录限流窗口，再清理可用的粘性绑定。命中已有本地限流窗口时，可在发出上游请求前直接换号。用量归属见[客户端用量与缓存](protocol_capabilities.md#client_usage_cache)。
- 凭据与脱敏：OAuth 刷新后仍被拒时，返回脱敏提示要求重新授权并核查 project ID，同时将提供商标为可恢复错误。仅白名单安全上游提示可透传；响应体日志受开关、字节上限与脱敏约束。
- 修改回归清单：调整适配器时须覆盖非流式/流式、Claude/Gemini/OpenAI 三种客户端格式、工具与 thinking、单/多提供商限流、移出分组后快照失效及用量归属。

<a id="antigravity_native_execution"></a>
## 平台执行与提供商职责

- `upstream/antigravity` 处理单次交换、受限的备用地址与 credits 修复、错误证据提取及响应体关闭。网关负责普通重试、换号、付款主体与资金完成。
- 指定提供商探测：探针复用平台交换且不占用户/提供商并发槽，探针 UA 通过显式请求字段传递（不走 Context 键），不记 Ops 错误也不改动粘性会话，与转发共用关停屏障。
- 共享流生命周期：Gemini、Messages、Chat、Responses 输出及非流式 SSE 汇总共用[Gemini 流生命周期](gemini_upstream.md#gemini_stream_lifecycle)（帧规范化、多候选终态、空事件保活、空闲截止与 5 秒用量尾帧上限）。
- 终态与尾帧收集：原生与合并转换读取器收到 `finishReason` 后立即停发下游保活，在最多 5 秒窗口内收集稀疏 `usageMetadata` 尾帧，流结束后再发最终 usage 与终态（尾部上游错误不生成成功终态，保留已观测用量）。
- 保活与提交边界：保活机制见[SSE 保活](../architecture/gateway_request_lifecycle.md#sse_keepalive)，HTTP 提交、重试窗口关闭与语义输出分开判定。
- 授权与刷新预算：OAuth 会话、可恢复错误同会话令牌缓存与成功/不可恢复销毁、项目/套餐发现、隐私设置与校验归 `provider`（报文变体归 `protocol/google`）。token provider 保持 project 回填冷却、缓存键、8 秒请求刷新预算、15 分钟后台刷新资格与 CAS 兼容。
- 健康与关停：额度展示、credits/模型窗口与 `INTERNAL 500` 惩罚归提供商健康层；停止时取消在途操作并等待有限重试收尾，预算用尽报告未完成、不算排空成功。
- 错误观测优先级：模型窗口先于一般错误处理；`503` 共享容量不足不升级为提供商冷却；缺少模型信息的 `429` 回退使用最终模型并按提供商级默认规则处理。

相关文档：

- [上游提供商能力矩阵](upstream_provider_matrix.md)、[网关请求生命周期](../architecture/gateway_request_lifecycle.md)、[路由与结算](../domains/routing_and_billing.md)
- [HTTP 接口](http_api.md)、[接口目录](index.md)
