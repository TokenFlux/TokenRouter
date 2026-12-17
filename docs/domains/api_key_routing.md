# API Key 复合选组与模型重定向

本文定义单个 API Key 层面的两段前置路由机制：复合 Key 通过 `前缀/模型` 选择目标分组，以及 Key 级 `model_mapping` 对去前缀后的模型执行单跳别名重定向。选组与重定向之后的分组映射、白名单和提供商调度见[路由与结算](routing_and_billing.md)与[网关策略控制](gateway_policy_controls.md)。

## 章节导航

- [处理顺序与模型链](#处理顺序与模型链)：复合选组、Key 级重定向与日志/响应恢复的先后关系。
- [复合 Key 配置与选组](#group_selection)：多分组前缀绑定、支持入口、订阅交集与错误码。
- [Key 级模型重定向](#redirect_order)：规则上限、精确/通配单跳匹配顺序与接口语义。
- [模型列表投影](#model_list_projection)：`/v1/models` 与 `/v1beta/models` 对前缀和精确别名的展示规则。

## 处理顺序与模型链

请求在完成 API Key 鉴权后按固定两步解析 Key 层模型身份，随后才进入分组与提供商策略：

1. **复合选组**：复合 Key 按首个 `/` 拆分 `前缀/模型`（前缀不区分大小写，如 `GPT/vendor/model` 拆出前缀 `GPT` 与实际模型 `vendor/model`），确定本次请求的目标分组并剥离前缀。
2. **单跳重定向**：对剥离前缀后的模型名执行一次 Key 级 `model_mapping` 匹配；分组权限、白名单、提供商资格与计费统一从重定向后的目标模型起算。
3. **响应恢复与日志**：响应协议元数据恢复为客户端提交的原始名称（复合 Key 含前缀，正文同名文本不替换）；使用记录中 `requested_model` 保留客户端原始值，`upstream_model` 记实际上游模型，`model_mapping_chain` 记去重变换链，模型分布统计按去前缀内部请求模型聚合。

<a id="group_selection"></a>
## 复合 Key 配置与选组

### 配置与约束

| 字段 / 约束 | 规则 |
| --- | --- |
| 创建与切换 | 提交 `is_composite: true` 与完整 `composite_groups`（`1..20` 项 `{group_id, prefix}`，更新为整表替换，禁止同时传 `group_id`）；切回普通 Key 须传 `is_composite: false` 与目标 `group_id` |
| 唯一性与字符集 | 同一 Key 内 `group_id` 不可重复，`prefix` 去首尾空白后长 `1..32`（仅限字母、数字、`_`、`-`），按小写判重 |
| 指定订阅约束 | `billing_mode=subscription` 时，所有映射分组均须位于指定订阅套餐的分组范围内；请求在前缀选组及任何分组回退后均重验该交集，额度不足时禁止回退钱包余额 |

### 入口支持与拒绝边界

| 入口类别 | 行为与模型提取位置 |
| --- | --- |
| OpenAI / Anthropic / 图片 JSON 或 multipart | 读取请求 `model` 字段并剥离前缀 |
| SystemOne `/v1/systemone` | JSON 读顶层 `model`，multipart 读首个 `request` 分段 JSON 的 `model`（见 [Jev 与 SystemOne](../interfaces/jev_upstream.md#systemone_execution)） |
| Gemini 原生 `/v1beta` | 从路径 `/v1beta/models/<前缀>/<模型>:<动作>` 提取并剥离前缀 |
| 无模型查询（`/v1/usage`、已有视频任务） | 校验 Key、用户/团队、IP 与资源归属，不重新选组扣费 |
| 长连接与无模型工具（不支持） | `/v1/live`、Codex Realtime、Responses WS、sideband 及 `/v1/tools/*`（含裸 `/tools/*`）在选组前直接拒绝，返回 `400 COMPOSITE_KEY_ENDPOINT_UNSUPPORTED` |

- 请求侧前缀错误：缺失、未知或非法前缀按入口协议格式返回 `400`（`COMPOSITE_KEY_MODEL_PREFIX_REQUIRED`、`COMPOSITE_KEY_PREFIX_NOT_FOUND`、`COMPOSITE_KEY_PREFIX_INVALID`、`COMPOSITE_KEY_ENDPOINT_UNSUPPORTED`）。
- 配置侧映射错误：非法映射列表返回 `400`（`COMPOSITE_KEY_GROUPS_REQUIRED`、`COMPOSITE_KEY_TOO_MANY_GROUPS`、`COMPOSITE_KEY_GROUP_DUPLICATE`、`COMPOSITE_KEY_PREFIX_DUPLICATE`）。

<a id="redirect_order"></a>
## Key 级模型重定向

- **接口更新语义**：创建或更新 Key 可传 `model_mapping` 对象；更新省略该字段保留原规则，传 `{}` 清空，传非空对象整表替换；查询与列表完整回显该对象。
- **格式校验**：最多 100 条规则；来源与目标去首尾空白后长 `1..100`、区分大小写、来源不可重复且不可与目标相同；来源支持精确名或单个末尾 `*`，目标必须为不含通配符的具体型号。非法规则返回 `400 INVALID_API_KEY_MODEL_MAPPING`（保存时仅验格式，不要求目标当下已有可调度提供商）。
- **单跳匹配优先级**：每次请求仅匹配一次，输出不再递归匹配后续规则：
  1. 精确规则优先；
  2. 多个末尾 `*` 同时命中时，字面前缀更长的规则优先；
  3. 未命中时保持原模型名（覆盖 JSON、multipart、Gemini URL、Responses 工具模型、异步媒体、WS 每轮模型及 Live `session.model`）。

<a id="model_list_projection"></a>
## 模型列表投影

`/v1/models`、裸 `/models`、Gemini `/v1beta/models` 与 Antigravity 模型列表在当前可请求模型集合之上投影 Key 层规则：

- **精确别名追加**：若 `alias -> target` 的 `target` 当前可请求，列表同时保留 `target` 并追加 `alias`（`target` 不可请求时隐藏 `alias`；末尾 `*` 通配来源不展开枚举）。
- **复合前缀聚合**：复合 Key 按 `composite_groups` 顺序聚合各绑定分组的可请求模型及有效精确别名，并统一加上对应 `<prefix>/`。
- **单跳元数据继承**：标准、Codex 与 Gemini 列表都从当前组筛选后的原始目标索引读取能力。具体名称也要执行精确或最长通配匹配。配置 `a → b`、`b → c` 时，a 继承 b 的原始属性，b 继承 c 的原始属性，与遍历顺序无关。重定向目标不可见时隐藏来源。
- **Gemini 资源**：列表和单查都仅展示可用作 URL 路径段的公开名称。单查沿用鉴权选定的分组和一跳目标，以原始名称校验可见性并返回资源，通配规则不生成目录中不存在的来源。JSON 模型名中的 `?` 是普通字符。

相关文档：[路由与结算](routing_and_billing.md)、[网关策略控制](gateway_policy_controls.md)、[网关请求生命周期](../architecture/gateway_request_lifecycle.md)。
