# 版本升级说明

本文记录跨版本升级中需要特别注意的停机窗口、配置迁移、验证项与回退限制。迁移执行机制和通用兼容规则见[部署与数据库迁移](deployment_and_migrations.md)；当前生效的认证缓存版本与调度缓存命名空间以[提供商调度与缓存一致性](../architecture/provider_scheduling_and_cache.md)为准，本文历史条目中提到的缓存版本仅代表当时迁移的值。

## 章节导航

- [通用升级与回退规则](#通用升级与回退规则)：所有跨版本升级的共同步骤与停机边界。
- [未发布与近期升级](#未发布与近期升级)：当前待发布变更及迁移 292 到 341 的详细步骤。
- [关键破坏性历史升级](#关键破坏性历史升级)：迁移 282 到 291 中涉及停机或结构大改的专题。
- [更早历史迁移速查表](#更早历史迁移速查表)：迁移 234 到 281 的快速索引与已取代状态。

## 通用升级与回退规则

1. 单实例前后端始终作为同一版本整体切换；升级前停止接收新流量，按关闭流程停止旧后端，确认在途请求与后台任务结束。
2. 停机迁移前必须备份并验证 PostgreSQL（涉及缓存或文件结构变更时一并备份 Redis、配置和 `pages/`、`plugins.dir`）。
3. 由目标版本后端执行前向迁移并完成抽样验证后，再恢复外部流量。
4. 需要撤销数据库变更的回退必须停止新版本并恢复升级前备份（含对应的 Redis、配置与前端资源）；仅回退二进制或删除迁移记录不会撤销表结构变更。

## 未发布与近期升级

### 迁移 341 OpenAI 持续推理权限

1. `341_group_openai_persistent.sql` 为存量和新建分组默认允许持续推理。限制高成本请求的分组应在恢复流量前复核独立开关，固定推理上限不限制此模式。
2. 升级后核对[认证缓存重建](../architecture/provider_scheduling_and_cache.md#scheduler_snapshot_consistency)、模型目录及[原生 Responses 路线](../interfaces/openai_upstream.md#responses_native_features)。使用外部音视频文件 ID 或后台任务的客户端需改用支持的输入方式。
3. 回退旧程序无需删除新增列。旧程序无法执行持续推理禁用策略，应先限制受影响的流量。

### 迁移 340 创作台生图预估与用量来源

1. 升级前检查 Grok Imagine 的创作台价卡。需要继续开放的型号应使用按张或按次定价，迁移不修改管理员售价。
2. `340_creative_run_usage_source.sql` 添加可空列 `creative_runs.usage_source`，保留历史空值。按通用流程整体升级前后端，旧页面刷新后使用同版估算参数。
3. 已冻结任务不重新预占。尚无上游结果且缺少用量的任务按[当前规则](../domains/creative_studio.md#生图-token-预估与用量来源)结算，已有结果与历史账单不重算。核对固定参数与自动参数各自的冻结和实扣差额、余额不足拒绝、补扣与估算结算比例。
4. 旧版本不识别来源列，回退前确认没有新版本在途任务。撤销数据库结构按通用规则恢复备份。

### 迁移 339：图片输入单价

1. 升级前检查共享价卡中 `image_input_price = 0` 的条目。升级后这些条目的图片输入免费。若要继续沿用文本输入价，请清空该字段。
2. `339_provider_stats_image_input_price.sql` 为提供商成本价卡添加可空的 `image_input_price` 列。已有成本规则保留 `NULL`，历史使用记录和扣款不变。
3. 升级后抽查含图片输入的请求，核对[图片输入单价](../interfaces/model_catalog_and_marketplace.md#媒体单价与特例规则)和缓存读取明细。回退到旧版后，旧版会忽略新增列，重新保存提供商成本规则会丢失该列的值。

<a id="remove_batch_image_support"></a>
### 迁移 338：批量图片协议与子系统下线

- 变更要点：
  - `338_remove_batch_image_support.sql` 从 `groups.allowed_protocols` 与 `groups.protocol_fallbacks` 剥离 `image_batches`、按剩余图片协议重算 `groups.allow_image_generation` 并写入 `scheduler_outbox` 的 `group_changed` 事件，从 `providers.credentials->'upstream_protocols'` 剥离 `gemini_batch_generate_content` 与 `vertex_batch_prediction` 并写入 `scheduler_outbox` 的 `provider_changed` 事件，删除 `batch_image_events`、`batch_image_items`、`batch_image_jobs` 三张表，以及 `groups.allow_batch_image_generation`、`pricing_configs.batch_image_discount_multiplier`、`pricing_configs.batch_image_hold_multiplier` 三列。历史 `usage_logs` 记录保持原样。
  - `/v1/images/batches` 及其全部子路径（含无 `/v1` 前缀别名）返回 `404`；统一协议目录缩减至 27 项（26 个客户端入口与 1 个上游专用项 `qoder_chat`）。分组与价格配置管理接口、MCP 操作及计费设置面板同步移除批量图片相关字段，提供商 `tokenrouter-data` v2 归档导入自动剥离升级前导出的 Gemini/Vertex 批处理协议项，API Key 认证缓存快照版本同步递增以触发自动回源重建（当前版本以[提供商调度与缓存一致性](../architecture/provider_scheduling_and_cache.md#认证快照)为准）。
  - 启动配置兼容：v1 配置升级时丢弃 `batch_image.*` 旧键；v2 配置文件若仍保留顶层 `batch_image` 段，进程加载时在内存裁剪并输出启动告警，不修改磁盘文件；`BATCH_IMAGE_*` 环境变量按已退役变量告警（见[已退役和改名的键](../interfaces/configuration.md#retired_and_renamed_keys)）。
- 升级与回退：停机迁移前确认旧实例无在途批量图片作业并备份 PostgreSQL；迁移不触碰外部 GCS 存储桶与 Redis `batch_image:queue:*` 旧键，存量 GCS 作业对象与配置中的 `batch_image:` 块可在升级后按需清理。由于任务表与列已删除，回退旧版本须按通用规则停止新进程并恢复升级前数据库备份。

### 迁移 333：分组级 Anthropic 提示词缓存策略并移除全局与提供商 TTL 覆写

- 变更要点：
  - `333_group_anthropic_cache_policy.sql` 为 `groups` 新增 `anthropic_cache_breakpoint_policy`（`VARCHAR(24) NOT NULL DEFAULT 'passthrough'`，允许 `passthrough` / `converted_only` / `inject_if_missing` / `rewrite`）、`anthropic_cache_breakpoint_mode`（`VARCHAR(16) NOT NULL DEFAULT 'explicit'`，允许 `explicit` / `top_level`）与 `anthropic_cache_ttl_policy`（`VARCHAR(20) NOT NULL DEFAULT 'follow_request'`，允许 `follow_request` / `5m` / `1h`），并删除系统设置表中的 `enable_anthropic_cache_ttl_1h_injection`、`rewrite_message_cache_control`，同时清理 `providers.extra` 中的 `cache_ttl_override_enabled` 与 `cache_ttl_override_target`。
  - 网关移除响应侧与完成器侧的 5m/1h 计费分档覆写，新请求按上游实际返回的 5m/1h 缓存写入桶结算。`usage_logs.cache_ttl_overridden` 列保留用于只读展示历史记录，新请求固定为 `false`。
  - API Key 认证缓存快照版本提升至 `51`，升级后旧快照自动回源重建。
- 升级与回退：原有全局 `enable_anthropic_cache_ttl_1h_injection`、`rewrite_message_cache_control` 与提供商 `cache_ttl_override_*` 不会自动折算为分组策略。升级后所有分组默认 `passthrough` / `explicit` / `follow_request`，需按需在「分组编辑 -> 请求策略 -> Anthropic 特性策略」中配置（例如为 OpenAI Responses/Chat 转 Claude 启用 `converted_only`）。如需对强制 1h 写入按 5m 费率计费，请为对应分组关联的共享价格配置显式设置 `cache_write_1h_price`。若需撤销表结构或恢复已清理的旧配置键，按通用规则停止新版本并恢复升级前数据库备份。

### 迁移 330 与 331：价格配置 Ultrafast 倍率、移除 Flex 档位与分组级 Anthropic 策略

- 变更要点：
  - `330_pricing_ultrafast_replace_flex.sql` 移除 `pricing_config_model_pricing.flex_multiplier`（含历史检查约束）并新增正数可空列 `ultrafast_multiplier`。价格配置编辑页、默认价格查询与模型广场同步将 Flex 替换为 Ultrafast；OpenAI 网关拒绝客户端提交 `service_tier: "flex"`（返回 400），历史 `usage_logs` 中已记录的 `flex` 字符串仍可安全展示。
  - `331_group_anthropic_policy_remove_global_tier_policies.sql` 为 `groups` 新增 `anthropic_fast_policy`（`VARCHAR(20) NOT NULL DEFAULT 'filter'`，允许 `follow_request` / `force_fast` / `filter` / `block`）与 `anthropic_context_1m_policy`（`VARCHAR(20) NOT NULL DEFAULT 'pass'`，允许 `pass` / `filter` / `block`），并删除系统设置表中的全局 `openai_fast_policy_settings` 与 `beta_policy_settings` 记录。管理端移除全局 `/api/v1/admin/settings/beta-policy` 接口与设置页对应卡片，OpenAI 与 Anthropic 的加速/Beta 策略统一在「分组编辑 -> 请求策略」配置。
  - API Key 认证缓存快照版本提升至 `50`，升级后旧快照自动回源重建。
- 升级与回退：原有全局 `openai_fast_policy_settings` 与 `beta_policy_settings` 不会自动转换到各分组；升级后所有分组默认对 Anthropic Fast Mode 执行 `filter`、对 1M 上下文执行 `pass`，需按需在分组「请求策略」中调整。若需撤销表结构或恢复已删除的全局策略记录，按通用规则停止新版本并恢复升级前数据库备份。

### 迁移 329：分组 OpenAI 加速档位白名单与禁用动作

- 变更要点：`329_group_openai_fast_tiers.sql` 为 `groups` 新增 `openai_fast_allowed_tiers`（`JSONB NOT NULL DEFAULT '["priority"]'`，仅在首次创建列时为既有 `openai_fast_policy = 'force_ultrafast'` 的分组回填 `["priority","ultrafast"]`）与 `openai_fast_disallowed_action`（`VARCHAR(20) NOT NULL DEFAULT 'downgrade'`，含枚举检查约束）。新老分组默认仅开放 `priority`（Fast）并在命中 `ultrafast` 时自动降级为 `priority`，需要开放 `ultrafast` 的分组可在「请求策略 -> OpenAI Fast」中手动开启；API Key 认证缓存快照版本随本次结构扩展提升至 `49`，升级后旧快照自动回源重建。
- 升级与回退：新增列带默认值且为 `force_ultrafast` 分组自动补齐允许集合，升级无需额外停机操作；若需撤销表结构变更，按通用规则恢复升级前数据库备份。

### 迁移 327：DeepSeek 独立 OCR / TTS / ASR 端点与计费配置

- 变更要点：`327_deepseek_ocr_tts_asr_support.sql` 为 `pricing_configs` 新增 `deepseek_ocr_price_per_1k_pages`（默认继承目录 `$0.225/千页`）、`deepseek_tts_price_per_10k_chars`（默认继承目录 `$0.45/万字符`）与 `deepseek_asr_price_per_hour`（默认继承目录 `$0.116/小时`）三项可空单价列，并为存量活跃且 `upstream_protocols` 已包含 `deepseek_search` 或 `deepseek_fetch` 的 DeepSeek API Key 提供商回填 `deepseek_ocr`、`deepseek_tts` 与 `deepseek_asr`（仅开启文本协议的第三方兼容中转保持原状）。迁移不修改已有分组的 `allowed_protocols`，管理员可按需在分组协议控制中放行 `POST /v1/tools/ocr`、`POST /v1/tools/tts` 或 `POST /v1/tools/asr`，放行且组内存在对应可调度提供商时模型广场自动展示对应工具计费卡片。
- 升级与回退：新增列均可空且保持向后兼容，未写入新配置前支持单版本二进制回退；若需撤销表结构或提供商协议回填，按通用规则恢复升级前数据库备份。

### 迁移 325：支付金额列精度收敛至 `DECIMAL(22,4)`

- 变更要点：`325_widen_payment_monetary_precision.sql` 将 `payment_orders`（`amount`、`pay_amount`、`fee_fixed`、`fee_rate_amount`、`fee_amount`、`refund_amount`）和 `subscription_plans`（`price`、`original_price`）中精度低于 `22` 或小数位低于 `4` 的列扩宽至 `DECIMAL(22,4)`。该迁移让已执行过 `v0.8.2` 版 `DECIMAL(20,4)` 迁移 `323` 的实例收敛到统一列类型，对已由新版 `323` 或手工调整为 `DECIMAL(22,4)` 的实例为空操作。
- 升级与回退：迁移 runner 已为 `323_payment_currency_exchange_rates.sql` 登记 `v0.8.2` 与新版双校验和兼容，已升级至 `v0.8.2` 的实例可直接前向升级，无需修改 `schema_migrations`。`DECIMAL(22,4)` 保留原 `DECIMAL(20,2)` 的全部 18 位整数范围并兼容旧二进制读取；若需回退列类型，按通用规则恢复升级前数据库备份。

### 迁移 324：DeepSeek 独立 Search/Fetch、Alpha Search 与计费配置

- 变更要点：`324_deepseek_search_fetch_support.sql` 为 `pricing_configs` 新增 `deepseek_search_price_per_1k`、`deepseek_fetch_price_per_1k`（可空，默认继承目录 `$0.75/1K`）与 `deepseek_model_tool_billing_enabled`（默认 `false`），并为存量活跃且原 `upstream_protocols` 非空的 DeepSeek API Key 提供商回填 `openai_alpha_search`、`deepseek_search` 与 `deepseek_fetch`。迁移不修改已有分组的 `allowed_protocols`，管理员可按需在分组协议控制中放行 `POST /v1/tools/search`、`POST /v1/tools/fetch` 或 `POST /v1/alpha/search`。
- 升级与回退：升级后若需要对 DeepSeek 模型 API 内的服务端联网工具叠加按次费用，可在管理后台「价格管理 -> 计费设置 -> DeepSeek」中开启开关并调整单价。新增列具备默认值且保持向后兼容，未写入新配置前支持单版本二进制回退；若需撤销表结构或提供商协议回填，按通用规则恢复升级前数据库备份。

### 迁移 323：支付计价基准币种与多币种结算汇率

- 变更要点：`323_payment_currency_exchange_rates.sql` 将 `payment_orders` 与 `subscription_plans` 的金额和费用列从 `DECIMAL(20,2)` 扩展至 `DECIMAL(22,4)`（适配 `KWD` 等三位小数 ISO 币种并保留原有 18 位整数范围），并向 `settings` 幂等写入默认 `PAYMENT_BASE_CURRENCY = 'CNY'`。当基准币种为 `CNY`、存量库配有正数 `SUBSCRIPTION_USD_TO_CNY_RATE` 且尚无 `PAYMENT_EXCHANGE_RATES` 时，自动将该汇率迁入 `PAYMENT_EXCHANGE_RATES` 的 `USD` 项，并将 `subscription_plans` 中未填写 `currency` 的历史套餐回填为 `USD`。未启用旧汇率项的站点保持原套餐币种留空（继承 `PAYMENT_BASE_CURRENCY`）。
- 升级与回退：升级后若站点同时启用异币种收款实例（如 `CNY` 基准站接入 `USD` 结算的 Infini、Stripe 或 Airwallex），需在管理后台「系统设置 -> 支付设置 -> 多币种结算汇率」补充对应外币汇率，否则异币种支付方式会在结账页置灰并拦截下单（见[多币种计价与渠道结算](../domains/payments_and_entitlements.md#multi_currency_pricing)）。迁移保留原 `SUBSCRIPTION_USD_TO_CNY_RATE` 键值，且后端所有配置写入口（综合设置、支付配置 API 与 MCP）在更新基准币种或汇率表时自动同步或清空该键，扩展后的 `DECIMAL(22,4)` 列兼容旧二进制 `float64` 读取，未写入三位小数金额时支持单版本二进制回退；已跑过 `v0.8.2` 版 `DECIMAL(20,4)` 迁移的站点由 runner 校验和兼容放行并由迁移 `325` 收敛至 `DECIMAL(22,4)`。若需回退列类型或已写入三位小数数据，按通用规则恢复升级前数据库备份。

### 迁移 322：使用记录来源归属约束校验

- 变更要点：`322_validate_usage_source_attribution.sql` 执行 `ALTER TABLE usage_logs VALIDATE CONSTRAINT usage_logs_source_attribution_check`，以 `SHARE UPDATE EXCLUSIVE` 锁校验迁移 304 新增的来源归属约束，供全局峰值查询仅按 `user_id IS NOT NULL` 走覆盖索引扫描。存量大表升级时需预留全表扫描耗时。
- 验证与回退：升级完成后确认 `pg_constraint.convalidated=true`；若存量库存在历史脏数据导致校验失败，对照 `backend/migrations/304_system_model_usage.sql` 中 `usage_logs_source_attribution_check` 的完整 `CHECK` 谓词排查并修正异常行（包含 `request_source`、`user_id`、`billing_user_id`、`api_key_id`、`system_usage`，以及系统记录要求为空或为零的 `team_id`、`subscription_id` 和用户扣费字段）后重新启动迁移即可，已通过校验的表结构兼容旧二进制回退。

### 迁移 320：价格配置免费 Fast 开关下线

- 变更要点：`320_drop_pricing_config_free_openai_fast.sql` 删除 `pricing_configs.free_openai_fast` 列，管理端价格配置 API、MCP 操作与计费设置面板移除该字段；模型广场同步改为按分组内候选路由能力与 `openai_fast_policy` 裁剪 `Fast`、`Flex`、`Ultrafast` 展示档位（见[服务档位展示](../interfaces/model_catalog_and_marketplace.md#marketplace_service_tiers)）。
- 升级与回退：升级前若开启过 `free_openai_fast`，升级后 OpenAI `priority` / `fast` 请求按价卡或目录的生效 Fast 费率结算；如需为特定分组免除 Fast 加价，可在关联的价格配置中为对应型号显式设置 `fast_multiplier: 1`。回退旧二进制前须恢复升级前数据库备份。

### 迁移 318、319：Ops 错误状态码

- 318 保存实际发给客户端的 HTTP 状态，319 区分旧记录的逻辑码回退与新记录中缺失的 HTTP 状态。两步均保留原有数据，升级和回退都可读取旧版本写入的记录。
- 历史流式错误的实际 HTTP 响应无法从逻辑错误码还原。查询和筛选口径见[运维监控与告警](ops_monitoring_and_alerting.md#实时与历史查询)。

<a id="ir_protocol_conversion"></a>
### 未发布：协议转换引擎统一为 IR 管线（无数据库迁移）

- 转换引擎替换：四个文本协议跨协议转换、Antigravity 与 Qoder 转换，以及同协议 Responses 客户端工具轻量适配（OpenAI API Key、Grok、DeepSeek 与 WS HTTP 桥）统一切换至 `internal/protocol/convert` 与 `internal/protocol/codec/*`（见[协议转换与中间表示](../architecture/protocol_conversion.md)）。
- 无运行时回退开关：旧 `internal/protocol/bridge` 与成对串联转换代码随同一版本删除；不设运行时配置项、环境变量或请求头引擎开关，升级与回退均按单实例前后端同版本整体切换执行。
- 旧会话裸签名边界：升级前旧引擎写入客户端历史的裸签名或密文（如曾写入 Messages `thinking.signature` 的 Grok 或 OpenAI `encrypted_content`）不含 `trc1:` 前缀，升级后首轮跨协议请求将其标为 `unknown` 并在本地丢弃、补齐合法消息结构，请求正常完成但不延续该段历史推理（同协议透传路径继续原样转发裸令牌）。
- 旧会话推理缓存与直连边界：升级前生成且仅含 `encrypted_content`（`summary` 为空）的历史 Responses 推理条目，升级后转往 Chat 上游时不再从 Redis 取回旧明文推理，表现等同于此前缓存未命中（新无令牌推理改由 `trc1:plain` 信封携带）。包含 `trc1:` 信封的会话历史若绕过网关直连官方 API 会被拒绝校验，与此前含异源裸令牌时的边界一致。
- 首轮提示缓存命中：存量长会话在升级后的首轮请求中，若遇到降级工具名变化、消息块原序保留或确定性 JSON 成员序列化差异，上游前缀可能出现一次提示缓存未命中；后续轮次对相同输入生成逐字节确定的请求体，恢复稳定命中。
- 数据库、Redis 与进程内状态：无 PostgreSQL schema 迁移，`config.yaml` 版本和字段以及 `TokenUsage`、`usage_logs` 各缓存分档计费口径不变；Redis 存量 `reasoning_content:` 前缀旧键停止读写并随原有 7 天 TTL 自然过期，无需手工清理；进程内 `GeminiToolCalls`（1 小时 TTL）与 WS 连接内 `ToolMap` 重启后清空并随新请求自动建立。
- 回退限制：停止新进程并切回上一版前后端二进制即可回退。旧版二进制不识别 `trc1:` 信封；升级期间已写入 `trc1:` 信封的活跃跨协议或混合分组会话在回退后会被当作无法校验的裸签名或密文处理，按各上游既有容错触发一次签名剥离重试或需由客户端新开会话，不会损坏数据库或 Redis 数据。

客户端与运维可感知的行为差异摘要如下：

| 类别 | 行为变化 | 客户端与运维影响 |
| --- | --- | --- |
| `D6` | 跨协议转换统一在客户端不透明令牌字段（Messages 的 `thinking.signature` 与 `redacted_thinking.data`、Responses 的 `reasoning.encrypted_content`）写入无填充 `base64url` 编码的 `trc1:<scheme>:<payload>` 信封（方案为 `anthropic`、`antigravity_claude`、`openai`、`xai`、`gemini`、`plain`）；Gemini 推理签名与无令牌明文推理同样封装写出 | 客户端可见正文、工具调用与计费用量不变；Claude Code、Codex 与 `pi` 原样保存并在下一轮带回信封，Messages 客户端不再收到空串 `signature` |
| `D7` | 出站令牌不按 `gAAAA` 前缀猜测归属，也不把 Messages 历史裸签名写进 Responses `encrypted_content`；`openai` 与 `xai` 信封携带签发提供商 ID `p`，同分组切到其他账号时在网关本地剥离；`passback` Messages 上游在工具轮回传无签名明文 `thinking` 块 | 消除跨账号切换时必败的上游 `400 invalid_encrypted_content` 往返，同方案同账号续聊完整保留上游推理状态 |
| `D8` | `custom`、`namespace`、`tool_search` 降级函数名及非法起始字符、超长工具名的清洗结果在跨版本升级时可能变化一次 | 同版本内相同工具声明与历史生成的名字确定稳定，响应侧始终按 `ToolMap` 向客户端还原原始工具名与工具类型 |
| `D9` | Responses 客户端转 Chat 上游时直接从 `reasoning.encrypted_content` 中的 `trc1:plain` 信封恢复历史 `reasoning_content` | 取消服务端 Redis 推理文本存取依赖，直接满足强制工具轮携带 `reasoning_content` 的 Chat 上游 |
| `D10` | 原生 Messages 路径（含各认证类型、Bedrock、Vertex、兼容端点与 `/v1/messages/count_tokens`）和原生 Responses 路径（HTTP、`/v1/responses/input_tokens` 与三类 WS 链路）在协议令牌路径含 `trc1:` 信封时执行 `PrepareNativeReplay` | 混合分组在转换路径与原生路径之间切号时无需客户端干预即可续聊；协议令牌路径不含 `trc1:` 的原生请求（含正文字面量 `"trc1:"`）保持逐字节不变 |
| `D11` | Messages 显式关闭思考转往 Responses 或 Chat 时按目标模型推理能力裁决（支持 `"none"` 发 `effort="none"` 且省略 `summary`，支持 `"minimal"` 回退 `"minimal"`，纯推理模型取最低档位，仅开关、非推理或未知目录模型直接省略努力度）；Chat 转往 `HistoryNone` 上游时丢弃无令牌历史 `reasoning_content` | 避免向不支持禁用思考或努力度参数的上游误发 `effort` 引发 400 或意外开启思考，也不向历史助手正文拼接 `<thinking>` 标签 |
| `D13` | 跨协议发往不接受客户端计费头的上游（Gemini、Antigravity、OpenAI 兼容平台；Qoder 保留并归一化 `cch=<cch>;`）时统一剥离 `x-anthropic-billing-header:` 系统提示块 | 避免 Claude Code 内部计费遥测头泄漏进非 Anthropic 上游的 `systemInstruction` 或 `developer` 指令 |
| `D14` | Antigravity 将 Messages、Responses、Chat 合并为单跳 `v1internal` 管线：两模型族统一生效自定义 `identity_patch_prompt` 与 `CleanAntigravitySchema`，按显式 `tool_choice` 与 `stop_sequences` 映射，省略未传 `maxOutputTokens` 与 `request.sessionId` 并固定 `requestType: "agent"`，OpenAI 兼容入口保持原工具名直发，拆分 `trc1:antigravity_claude` 与 `trc1:gemini` 方案 | 消除双管线参数膨胀、强制 `VALIDATED` 工具模式与停止词覆盖差异；同分组下 Antigravity `gemini-*` 与标准 Gemini 可安全互通重放签名，并与 `claude-*` 隔离 |

<a id="qoder_account_catalog"></a>
### 未发布：Qoder 桌面账号目录

- 变更要点：Qoder 模型改为按账号手动同步；首次成功查询用量后保存带账号身份的额度快照，后续查询失败时可查看上次成功额度。Responses 调用方需关闭响应存储并提交完整历史，工具结果须携带原函数调用。未传推理参数时改用模型默认推理设置，可能影响 Credits 消耗。
- 升级动作：升级后如无身份匹配快照或切换账号，在提供商「模型」页点击「同步上游支持的模型」建立目录（如需空白名单可取消保存白名单草稿，模型属性仍保留），并检查映射是否指向已退役型号。
- 回退限制：旧 COSY/PAT 刷新保留，新桌面授权使用 `device_token`；回退旧版需重新配置旧凭据，切勿直接修改 `refresh_mode`。

### 迁移 316：5m 缓存写入独立字段与畸形用量诊断

- 变更要点：`316_cache_write_5m_and_anomaly.sql` 为四张价格配置表新增可空 `cache_write_5m_price`，并为 `usage_logs` 新增可空 `cache_write_anomaly` JSONB 列。存量 `cache_write_price` 保持统一写入价语义（同时填了 `cache_write_price` 与 `cache_write_1h_price` 的旧价卡行为不变）。
- 验证与回退：前后端整体升级后，核对价卡编辑器的 `统一 / 5m & 1h / 30m & 12h` 模式与使用记录 TTL 标签展示。回退旧版前先将使用了 `cache_write_5m_price` 的条目改回统一价或恢复升级前数据库备份，规则见[缓存写入分档](../domains/routing_and_billing.md#cache_write_pricing)。

### 迁移 315：API Key 强制开启 Ultrafast

- 变更要点：`315_api_key_force_ultrafast.sql` 扩展 Key Fast 策略约束，存量记录保持原值。
- 验证与回退：前后端整体升级后，用声明了 Ultrafast 定价的 OpenAI 模型核对出站档位。旧后端会把 `force_ultrafast` 当作跟随请求，回退前先在管理端改回旧策略。

<a id="config_version_2"></a>
### 迁移 314 与配置文件版本 2、models.dev v2

- models.dev v2 与 GPT 缓存分档：目录在线源、磁盘缓存（`models_dev_catalog_v2.json`，旧缓存保留供回退）与离线快照统一升至 v2，旧官方地址自动映射，自定义镜像需先同步 v2 结构。`314_gpt_cache_write_lifetimes.sql` 添加可空分档字段，历史金额保留，旧后端可继续读写原有列。
- 配置文件自动升 v2：缺少 `config_version` 的旧文件视为 v1，首次启动按旧优先级导入当时环境变量，将敏感值和 `DATABASE_HOST`/`REDIS_HOST` 写为 `${VAR}` 引用，保留注释和原顺序，原文件以 `0600` 权限备份为 `config.yaml.v1.bak`（冲突时加 UTC 时间戳）。
- 只读挂载离线迁移：配置目录只读时启动失败，使用原部署环境变量执行：

```bash
./tokenrouter -migrate-config -config /path/config.yaml -out /writable/config.v2.yaml
```

- 升级核对要点：
  - 保留配置中所有 `${VAR}` 所需的容器变量；未被文件引用的旧应用变量不再覆盖配置，启动时告警；v2 中的未知/旧键会直接阻断启动。
  - 新安装改用代码连接池默认值（DB 最大连接 256/最大空闲 128、Redis 最小空闲 128、compact-model 覆盖为空）；存量升级首次导入当时值。
  - 已生成 v2 的 Apple Container 部署如 `database.host`/`redis.host` 仍为旧 IP，需备份后改为 `${DATABASE_HOST}`/`${REDIS_HOST}` 再重启；若此前升级误将留空 `server.mode` 写成 `debug` 或改变了微信登录模式，对照 v1 备份修正。
  - `ALIPAY_MOBILE_PRECREATE_DEEP_LINK` 与 `GEMINI_CLI_OAUTH_CLIENT_SECRET` 已删除；完整键名见 [config.example.yaml](../../deploy/config.example.yaml)，升级与引用规则见[配置版本](../interfaces/configuration.md#config_versioning)。
- 回退限制：停止新进程，用 `config.yaml.v1.bak` 恢复旧配置并保留旧环境变量后再启动旧二进制（旧版不认识 v2 键和 `${VAR}`）。

### 迁移 311：订阅退款暂停

- 变更要点：`user_subscriptions` 新增可空 `refund_hold_operation_id`，旧订阅为 NULL。
- 验证与回退：整体升级后在测试环境验证退款待确认暂停、成功撤销、失败恢复及排队续订时间；回退前须先处理完仍带暂停标记的退款，保留新增列与退款审计。详见[支付与权益](../domains/payments_and_entitlements.md#退款)。

### 迁移 310：MCP 工具结果脱敏

- 变更要点：手工令牌与 OAuth 应用授权新增 `redact_tool_results`（存量默认关闭）。
- 验证与回退：升级后可按凭据开启并复用连接核对结果；回退支持 MCP 的旧版可保留新增列（工具结果恢复额外脱敏）。详见 [MCP 管理接口](../interfaces/mcp_management.md#tool_execution)。

<a id="gif_frame_billing"></a>
### 迁移 309：GIF 参数与帧计费

- 变更要点：`309_image_gif_frames.sql` 新增创作任务帧数/间隔、输出实际帧数及使用记录动画帧数和图片缓存 token 细分列（默认零值，不回填历史记录）。
- 验证与回退：不支持动画的上游应在提供商设置关闭 GIF 开关（仅流式 API Key 端点自动排除）；回退旧二进制前须排空未完成的 GIF 任务，避免旧 worker 按静态图片结算。

### 迁移 308：用户专属余额充值倍率

- 变更要点：`users` 新增可空 `balance_recharge_multiplier`（约束为有限正数，存量 NULL 沿用全局倍率）。
- 验证与回退：前后端整体更新后再配置专属倍率；旧二进制会忽略专属覆盖并回退全局倍率，回退前需先停止充值入口并核对展示条款。

### 迁移 305 到 307：插件系统、兑换固定天数与归档目录

- 迁移 305 创建 `plugin_indexes`、`plugin_installations`、`plugin_kv`、`plugin_ledger`；部署需保持单后端实例、持久化 `plugins.dir` 并配置固定加密密钥，详见[插件运维](plugin_operations.md)。
- 迁移 306 为 `redeem_codes` 增加可空 `validity_days`（NULL 沿用兑换时套餐时长，插件签发固定天数码不受后续套餐改长影响）；签发固定天数码后切勿用旧二进制处理兑换。
- 迁移 307 为当前/上一包增加 `ignore_host_version`，新包改用归档摘要目录（旧版本目录继续可读，备份保留整个 `plugins.dir/installed`）；回退旧宿主前保留数据库与目录备份，业务 KV 与台账不会因回退删除。

### 迁移 304：系统模型使用记录

- 停机要求：必须先停旧后端再迁移。迁移允许 `usage_logs` 的用户/Key 列为空（旧扫描器无法读取系统记录），新增 `NOT VALID` 归属 CHECK 与系统记录部分索引，并重建小时/日聚合主键（需预留停机窗口）。
- 验证与回退：上线抽检分组探针和手动测试的归属与提供商限额累计（确认用户资金不变）；升级跨过迁移 322 时会自动执行 `ALTER TABLE usage_logs VALIDATE CONSTRAINT usage_logs_source_attribution_check`，停留在早于 322 的版本可按需手工执行。回退需恢复升级前备份或先切兼容版本。

### 迁移 303：模型配置引用

- 变更要点：`303_model_price_references.sql` 增加 `reference_model`，属性引用存入 rules JSONB。
- 回退限制：前后端需配套升级；旧编辑器保存可能清除引用，回退前需将引用展开为完整配置或移除并备份。

<a id="batch_image_protocol_admission"></a>
### 批量图片配置统一与用户页面移除（无数据库迁移，已由迁移 338 取代）

- 变更要点：当时移除 `/batch-image` 与 `/docs/batch-image` 用户页并保留 `/v1/images/batches` API，`batch_image.enabled`、`queue_enabled`、`vertex_enabled` 及对应环境变量退役，改由分组 `allowed_protocols` 的 `image_batches` 与提供商原生协议控制准入。后续迁移 `338` 已将 `/v1/images/batches` 全部路由、三项协议、任务表及顶层 `batch_image` 配置整体下线（见[迁移 338](#remove_batch_image_support)）。

<a id="custom_video_pricing"></a>
### 迁移 299：自定义视频分辨率与长视频计费

- 变更要点：`usage_logs.video_resolution` 扩至 50 字符（DDL 锁等待 3 秒，冲突回滚重试），按完成响应的实际正数秒数结算，不再把未知分辨率回退为 480p 或截断超过 15 秒时长。
- 升级与回退：升级前暂停新视频任务并结算旧任务，为自定义分辨率配置单价或显式默认价；回退旧二进制前先停止自定义分辨率和长视频创建与结算。

<a id="usage_performance"></a>
### 迁移 298：性能指标集中到使用记录

- 停机要求：停旧后端与后台写入后再迁移，不能直接回退旧二进制（已删旧首 token 列与 Ops 错误表副本）。
- 变更要点：`usage_logs` 新增 `timings JSONB`（锁等待 2 秒、语句上限 30 秒，不回填历史），旧 `openai_ttft_mode` 的 `visible`/`semantic` 分别迁至全局 `first_output`/`first_event` 后删除旧键。

### 图片能力显式声明、模型属性运行时与目录候选收窄（无数据库迁移）

<a id="unified_model_attributes"></a>
<a id="finite_model_catalogue"></a>
- 图片能力：不再凭模型名含 `image` 推断资格，私有型号或别名需在属性档案显式声明 `output_modalities` 含 `image`。
- 运行时属性：模型属性档案开始影响采样、推理和媒体参数（缺失字段继续继承目录与平台值）；回退前请先导出配置，防止旧界面保存丢失新增字段。
- 目录候选收窄：对外模型列表仅由已保存白名单、映射、自定义列表及平台可枚举型号生成；仅配空白名单或通配规则的提供商可能返回空目录并在模型广场隐藏，需手动填写具体型号或同步上游。`gateway.models_list_cache_ttl_seconds` 仅保留配置解析兼容。

<a id="request_lookup_performance"></a>
### 迁移 295 到 296：请求查询分阶段与审计索引

- 迁移 295 更新 `request_lookup_ids` 分阶段查本地 ID 与外部别名；迁移 296 并发创建审计表 `(request_id, created_at DESC)` 索引（中断留下的无效索引在下次启动自动清理重建）。
- 如需缩短停机等待，可在旧实例运行期间提前执行 `296_audit_request_id_index_notx.sql` 并确认 `pg_index.indisvalid=true` 后再升级。

<a id="request_id_unification"></a>
### 迁移 293 到 294：请求 ID 与使用记录去重

- 迁移 293 新增请求摘要表、`usage_logs.billing_key` 及去重唯一索引；迁移 294 更新查询函数使父请求可关联升级前子记录费用。
- 升级后确认 `idx_usage_logs_billing_key_api_key` 有效、响应头 ID 与用量 ID 一致且任务重放不重复计费，完整规则见[请求 ID 与请求查询](request_lookup.md)。

### 迁移 292：Responses WS 设置与在线调参

- 停机要求：前后端一起升级，停旧实例后迁移；回退须恢复数据库备份。
- 变更要点：连接模式统一为 `responses_ws_connection_mode`（透传转 `per_session`，其余转 `pooled`）；旧 WS 关闭字段退出运行时，需禁用客户端 WS 的分组应在升级前取消协议许可；旧 HTTP 桥接/强制 HTTP 移除上游 WS 能力，改按 HTTP 能力与分组转换路由。
- 升级前排查旧 HTTP 桥接分组（缺少 `openai_responses` 或 `protocol_fallbacks.openai_responses_websocket` 为 `[]` 时需手工调整）：

```sql
SELECT p.id AS provider_id, g.id AS group_id, g.name AS group_name,
       p.credentials->'upstream_protocols' AS upstream_protocols,
       g.allowed_protocols, g.protocol_fallbacks
FROM providers p
JOIN provider_groups pg ON pg.provider_id = p.id
JOIN groups g ON g.id = pg.group_id
WHERE p.platform = 'openai'
  AND (p.extra->>'openai_oauth_responses_websockets_v2_mode' = 'http_bridge'
    OR p.extra->>'openai_apikey_responses_websockets_v2_mode' = 'http_bridge'
    OR p.extra->'openai_ws_force_http' = 'true'::jsonb);
```

## 关键破坏性历史升级

<a id="openai_oauth_import_defaults_removal"></a>
### 迁移 291：OpenAI OAuth 导入模板下线

`291_remove_openai_oauth_import_defaults.sql` 删除 `openai_oauth_import_defaults` 设置及编辑接口，存量提供商保持现状。前后端同升；回退依赖升级前备份。

<a id="user_localization_migration"></a>
### 迁移 290：用户可见内容多语言

- 停机要求：停全服务并备份数据库、settings 与 `pages/` 文件；前后端同升，旧 `_zh`/`_en` 字段写入会被拒绝；回退须恢复数据库备份。
- 变更要点：新增账户语言偏好与公告/套餐/分组多语言 JSONB，`zh` 转为 `zh-Hans`，无法判断的历史内容置 `source_locale=null`；网关错误保持英文单文本。完整规则见[用户侧国际化](../interfaces/user_localization.md)。

<a id="user_activity_migration"></a>
### 迁移 289：用户活动汇总

- 停机要求：创建 `usage_user_activity`、安装触发器并回填最近使用时间（持用量表写锁，发布前建议在备份库实测耗时）。
- 恢复与回退：当前备份包含该表；恢复早于 289 的备份后重启由迁移重建。回退应用可保留表结构，再次升级前或在回退期间删分区后须在维护事务内执行 `SELECT usage_rebuild_user_activity()`；分区清理使用 `usage_drop_partition_with_activity`。

<a id="antigravity_static_retirement"></a>
### 迁移 286：Antigravity 静态提供商停用

停旧后端备份后升级。迁移将未删除的 Antigravity `apikey`/`upstream` 设为 `status=inactive`、`schedulable=false` 并写调度 outbox，保留 ID、凭据和历史用量。需继续接中转网关时，改建对应协议的 Anthropic 或 Gemini API Key 提供商（Base URL 填完整前缀如 `https://gateway.example/antigravity`）。

<a id="provider_name_migration"></a>
### 迁移 282：提供商名称统一（Account -> Provider）

- 停机要求：等待在途结束并停旧后端，备份 PostgreSQL、Redis 与配置；回退需同时恢复三者与旧前端。
- SQL 迁移：`282_rename_accounts_to_providers.sql` 原地改名表、列、索引与序列（锁等待 10 秒、语句上限 120 秒，冲突全回滚；不回填 `usage_logs` 或重建索引）。管理端 API 切至 `/api/v1/admin/providers`（无旧接口兼容），启动配置自动兼容旧键名。JSON 导出标识仍为 `tokenrouter-data` v2，集合名改为 `providers`（拒绝旧 `accounts` 集合）。
- Redis 键迁移：新实例开放流量前分批迁移并发、会话、限流、停调与窗口键（保留类型与剩余 TTL），中断后按 `migration:provider-names:v1` 续跑；目标键冲突会停止启动并保留双方数据。

## 更早历史迁移速查表

从早于迁移 282 的旧版本跨多代升级时，均须停机、完整备份 PostgreSQL/Redis/配置并前后端整体切换；下表记录 234 到 284 期间的重要迁移与当前有效状态。

<a id="api_key_billing_cache_invalidation"></a>

| 迁移 | 专题 | 停机与关键操作 | 当前状态 |
| --- | --- | --- | --- |
| 284 | 模型属性档案与统一目录 | 整体升级；目录切至 models.dev（后在 v2 再升级），旧缓存独立保留 | 有效 |
| 无 | 文件价格覆盖退役 | `pricing.override_file` 退出构建；升级前需手工把售价迁入价格配置，提供商成本另配成本规则 | 有效 |
| 283 | 产品名称兼容 | 整体升级；详见[产品名称兼容](deployment_and_migrations.md#product_name_compatibility) | 有效 |
| 281 | 分组价格设置归入价格配置 | 停机；删除分组价格列与覆盖价，需在价格配置重新设置（不可直接回退旧二进制） | 有效 |
| 280 | Messages 专用模型覆盖下线 | 前后端同升；删除旧列，规则不自动复制，旧字段请求返回 400 | 有效 |
| 279 | Messages 系列默认映射下线 | 前后端同升；删除 Opus/Sonnet/Haiku 系列目标字段 | 被 280 取代 |
| 276–278 | 分组跨平台与统一价格配置 | 停机；删除分组/价格平台与默认分组，冲突价卡会阻断迁移，无分组 Key 需手工选组；旧策略归档至 `platform_independent_*_archive`；278 为创作台补 `provider` 快照 | 有效 |
| 275 | 移除重复价格和图片设置 | 停机；删除 `apply_pricing_to_provider_stats` 和旧图片桥接开关 | 有效 |
| 274 | 价格配置与分组策略拆分 | 停机；`channels` 改名 `pricing_configs`，非价格策略迁至 `groups.routing_policy`，旧渠道 API 下线 | 有效 |
| 273 | 统一协议能力 | 停机；旧文本路由/工作负载迁至 `credentials.upstream_protocols` 与 `allowed_protocols` | 有效 |
| 272 | 独立媒体定价下线 | 停机；删除分组 11 个独立媒体价格/倍率列，统一改用价格配置价卡或目录默认价 | 有效 |
| 270–271 | OpenAI 能力探测下线 | 整体升级；压缩与协议探测固定为显式开关，清理历史探测字段 | 有效 |
| 269 | 分组 Fast 与 Ultra Fast 策略 | 整体升级；新增四值 `openai_fast_policy`，旧布尔列保留兼容镜像 | 有效 |
| 265 | 数据共享功能下线 | 停机；删除共享表、列、索引与 9 项设置，`/api/v1/data-sharing/*` 返回 404；旧对象存储文件与配置需人工清理 | 有效 |
| 264 | 分组 OpenAI Fast 按 Standard 计费 | 整体升级；新增 `free_openai_fast` | 经 281 迁入价格配置后由 320 删除 |
| 263 | 分组推理强度超限动作 | 整体升级；新增 `max_reasoning_effort_over_limit`（默认 `downgrade`） | 平台限制已由 277 取消 |
| 262 | 分组 OpenAI Fast 强制策略 | 整体升级；新增 `force_openai_fast` | 被 269 取代 |
| 261 | 缓存写入 1 小时分档 | 整体升级；价卡与区间新增可空 `cache_write_1h_price`（NULL 沿用旧价、0 免费） | 有效（表已由 274 改名） |
| 258 | API Key 结算字段缓存失效 | 整体升级；扩展 auth cache outbox 触发器纳入 `billing_mode` 与 `preferred_subscription_id`（仅存哈希） | 有效 |
| 257 | 创作台持久状态与 outbox | 整体升级；新增 `creative_run_outbox` 与结算恢复字段，托管 Key 建部分唯一索引 | 有效 |
| 248 | 国产供应商用户平台额度 | 整体升级；扩展平台 CHECK 约束 | 被 277 删除 |
| 246 | 分组逐模型定价 | 整体升级；分组新增 `model_pricing` 与长上下文开关 | 被 281 删除 |
| 242–245 | Grok 媒体/搜索/Voice 定价 | 整体升级；245 备份并清理非 Grok 视频配置至 `groups_video_price_backup_245` | 分组媒体价被 272/281 删除 |
| 241 | OpenAI 提供商级长上下文开关下线 | 停机；删除触发器、函数与 `extra.openai_long_context_billing_enabled` | 有效 |
| 238–240 | 通用高级调度器与优先级统一 | 停机；`scheduler_type` + `advanced_scheduler_overrides` 取代旧实验开关；240 删除 `provider_groups.priority`，统一用 `providers.priority` | 有效 |
| 237 | API Key 结算模式与批量图片快照 | 整体升级；新增 `billing_mode`（默认 `auto`）与 `preferred_subscription_id` | `billing_mode` 有效；批量图片已由 338 下线 |
| 236 | 上游声明倍率探测下线 | 停机；删除探测字段与设置，`/v1/sub2api/billing` 等路由返回 404 | 有效 |
| 235 | 分组客户端协议 | 一次性切换；新增 `allowed_client_protocols`（库默认空数组 fail-closed） | 字段已由 273 改名 |
| 234 | 自研异步图片任务下线 | 停机；删除自研异步图片路由与 `image_storage_config`，历史 S3/R2 对象需人工盘点清理 | 有效 |

相关文档：[部署与数据库迁移](deployment_and_migrations.md)、[开发、验证与上游同步](development_workflow.md)、[运维目录](index.md)。
