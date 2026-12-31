# 版本升级说明

本文记录跨版本升级的停机窗口、配置迁移、验证项与回退限制。迁移执行与兼容规则见[部署与数据库迁移](deployment_and_migrations.md)；现行缓存命名空间以[提供商调度与缓存一致性](../architecture/provider_scheduling_and_cache.md)为准（历史条目中的版本号仅指当时迁移值）。

## 章节导航

- [通用升级与回退规则](#通用升级与回退规则)：所有跨版本升级的共同步骤与停机边界。
- [未发布与近期升级](#未发布与近期升级)：当前待发布变更及迁移 292 到 365 的详细步骤。
- [关键破坏性历史升级](#关键破坏性历史升级)：迁移 282 到 291 中涉及停机或结构大改的专题。
- [更早历史迁移速查表](#更早历史迁移速查表)：迁移 234 到 281 的快速索引与已取代状态。

## 通用升级与回退规则

1. 单实例前后端始终作为同一版本整体切换；升级前停止接收新流量，按关闭流程停止旧后端，确认在途请求与后台任务结束。
2. 停机迁移前必须备份并验证 PostgreSQL（涉及缓存或文件结构变更时一并备份 Redis、配置和 `pages/`、`plugins.dir`）。
3. 由目标版本后端执行前向迁移并完成抽样验证后，再恢复外部流量。
4. 需要撤销数据库变更的回退必须停止新版本并恢复升级前备份（含对应的 Redis、配置与前端资源）；仅回退二进制或删除迁移记录不会撤销表结构变更。

## 未发布与近期升级

<a id="api_endpoints"></a>
### 365 统一站点 API 端点

1. 停机前备份并核对 `settings` 中的 `api_base_url` 和 `custom_endpoints`。同步更新前后端与外部脚本，只使用 [`api_endpoints`](../interfaces/configuration.md#site_link_addresses)。旧字段退出响应，提交旧字段返回 400。
2. 事务迁移保留命名条目、顺序、稳定 ID 和译文。仅当旧独立地址未出现在列表中时才补为可编辑条目。无效地址逐项跳过，旧列表无法解析时跳过整份列表，仍单独处理旧独立地址。迁移完成后删除两个旧键，找回原值或回退旧版本需要升级前备份。
3. 核对系统日志的 `migration.api_endpoints` 警告及最终条目数。若全部跳过，导出使用当前站点。检查反向代理是否能转发带部署路径的余额查询，例如 `/proxy/v1/usage`。
4. [MCP](../interfaces/mcp_management.md#client_setup) 不再自动信任旧 API 域名。仅凭该域名通过来源检查的浏览器请求会返回 403。升级前检查客户端来源与代理配置，避免为恢复单个应用而放宽全局 CORS。

### 统一模型 ID 映射规则（无数据库迁移）

- [七处映射](../domains/routing_and_billing.md#model_id_patterns)统一忽略来源大小写。已保存的单个星号立即按通配符生效，直接定价和属性覆盖也按具体程度选择。原先依赖大小写、字面星号或属性顺序的请求可能改变路由、能力和价格。
- 升级前在仓库根目录使用只读数据库连接运行 `psql -X -v ON_ERROR_STOP=1 -f tools/check_model_mappings.sql`。输出配置类别、记录 ID、来源和风险类型。它是人工核对清单，不能预知全部客户端输入。另需抽查 Key 和提供商中大小写不同的请求。
- 合并重复来源，核对非末尾星号及多星号，移除自引用或链式引用，核对重叠属性的生效顺序。冲突不阻止启动。只读检查不会改写数据，修正后用实际别名核对模型列表、转发和报价。
- 前后端同版本升级。回退前恢复兼容配置，旧版仅将末尾星号当作通配符，分组和价卡可能拒绝重叠规则。

### 364 统一全站角色

- 先备份 PostgreSQL 并确认至少一位可登录的超级管理员，停机同步升级前后端。迁移为未删除账号绑定普通用户角色，为原管理员追加超级管理员角色，保留自定义角色、成员和授权版本。此前升为管理员时已经清除的岗位无法自动找回。
- 迁移会删除 `users.role`。升级后核对角色筛选、管理员登录、岗位权限、MCP 撤权及网关认证。旧备份恢复后须重新执行迁移。旧二进制不兼容新结构，回退须恢复对应备份并核对备份后的授权和撤销记录。

### 363 全站后台权限

- 新增角色定义、权限、用户关联、授权版本和 MCP 撤权保护。现有管理员保留全权，普通账号默认无岗位，团队计费关系不变。升级前确认至少有一名可登录管理员。
- 前后端停机同步升级。验证新旧账号登录、角色分配、撤销后的后台与 MCP 操作、旧导出下载和敏感信息隐藏。回退前停止写入并保存当前权限与撤销状态；旧版本不识别岗位，不能用旧备份恢复已撤销的授权。

### v0.10.0 和 v0.10.1 在线更新

这两个版本的更新器会拒绝 GitHub 跳转到 `release-assets.githubusercontent.com` 的下载，官方发布镜像还缺少在程序目录创建临时文件和替换程序的权限。两者都可能导致 `internal error`，即使版本查询成功。

请按[部署指南](../guides/deployment/index.md#升级)手动升级一次。容器需使用含修复的新镜像重建一次，保留原配置、密钥和卷；只换二进制不能修复镜像目录权限。跨越迁移 354–358 时仍须先排空任务并验证备份。之后可继续使用后台在线更新和回退。

### 站点图标与 robots.txt

1. 旧站可在综合设置的站点 Logo 旁点「生成站点图标」后保存，或在下次保存综合设置时自动补齐。使用原 Logo 即可。生成失败时检查图片能否在浏览器加载和导出，必要时重传本地图片。
2. 独立静态托管须在初始 HTML 中声明[图标地址](../interfaces/http_api.md#site_favicon)，将该地址和 `/favicon.ico` 转发到后端，并部署新的 `robots.txt`。内嵌部署若已有 `data/public/robots.txt`，升级后该文件会覆盖默认规则。
3. 清除 CDN 中 `/favicon.ico`、`/robots.txt` 的旧 HTML。验证首页图标可匿名获取、换图后缓存会重新验证，确认抓取规则放行首页和图标。可通过 Search Console 请求重新抓取首页，搜索结果更新需要时间。

### 迁移 362 与插件存储配额

- 升级时按通用规则排空旧宿主，备份数据库。迁移在事务内锁定 `plugin_kv` 的写入，按插件一次性统计已有记录（含已过期未清理行），并安装增量计数触发器。数据量大的站点应预留回填时间。核对「存储」页显示的用量和上限，见[存储规则](../architecture/plugin_system.md#kv_storage)。
- 旧宿主仍会执行原有的 5 万键、64 MiB 采样检查，且不能管理新配额。若回退，先核对实际用量和两套限制，避免新键写入失败。不要单独恢复计数表或移除触发器。

### 迁移 361 与插件自定义入口

- `plugin_installations.page_locations` 保存每个页面的管理员覆盖与保留的旧地址。升级前备份数据库和插件目录，先更新宿主，再安装使用 `mount`、`document`、`public` 页面或 `payment.self` 的新插件。旧清单沿用默认地址。
- 内嵌部署验证旧签到菜单、自定义路径、访客访问及登录回跳，确认主站入口未被覆盖。回退旧宿主前须停用使用新字段的插件，旧版清单解析器不识别这些字段。按[通用升级与回退规则](#通用升级与回退规则)恢复。

### 迁移 360 与全站用量预聚合

1. 按通用规则停旧后端并验证含 `usage_records` 的可恢复备份。按相同截止时刻对比新旧全站汇总，旧日按部署时区、新日按 UTC，分别用小时与明细补齐边界。检查新表首日和回填进度。外部报表如直读旧表需提前切换。
2. 迁移删除 `usage_dashboard_hourly`、`usage_dashboard_daily`、对应两张 `_users` 表及 `usage_dashboard_aggregation_watermark`。已有多维聚合、游标和明细保留。仅剩旧全站汇总的历史无法还原用户、Key 与模型维度，升级后累计请求、Token 和费用可能下降。余额、订阅与结算账本不变。
3. 核对[全站统计](pre_aggregation.md#dashboard_totals)、首页、趋势、聚合进度和后台回填。排查超过预期的差额，勿重置覆盖或用残缺明细全量重刷。恢复旧备份后需重新启动新版执行迁移。旧程序依赖已删除表，回退需恢复匹配的升级前备份。

### 迁移 359 与公开用量查询页下线

升级时自动移除首页底栏中指向旧查询页的站内相对链接及因此变空的分组。若仅译文指向旧页面，移除该译文并回退到源语言。自定义绝对地址需自行核对。网关 `GET /v1/usage` 继续可用。回退应用不会恢复已移除的底栏配置。

### 迁移 357 至 358 与网关失败尝试

按通用规则排空并备份后整体切换。357 增加可空的上游事件码、失败尝试表和查询视图，358 并发创建终态事件索引。历史数据不回填。备份恢复应同时选择或排除两张 Ops 表。升级后检查索引有效性、失败尝试检索、时间范围清理和请求级统计。

核对 HTTP 200 内的 413 与管理员改写后的状态。换号成功时上游列表仍显示未豁免失败，终态列表不新增失败。普通探针收到部分内容后缺少必要结束证据会失败，停止自动恢复。旧版本仍能使用原有列，但缺少新字段的展示和新表清理能力，撤销结构须按通用回退规则恢复。

<a id="migration_354_355_funding"></a>
### 迁移 354 至 356 与 API 请求费用保护、创作台结算

1. 暂停新任务和外部请求，保持旧 worker、完成队列和恢复程序运行。核对 `queued`、`running`、`provider_succeeded`、`settlement_pending`、`release_pending`，以及已取消但上游成功且 `actual_cost` 仍为空的任务。确认用量、扣款与退回均已完成，再停机备份。没有启动拦截，也没有旧任务结算分支。
2. 核对新旧键并存时的取值、单次费用上限与倍率。迁移 354 按下表迁移原值与时间戳，保留已有新值，未配置项沿用默认。管理接口只接受新键，旧字段或混传返回 400 和 `REMOVED_SETTING_FIELD`，校验原因改为 `INVALID_API_COST_GUARD_*`。同步更新脚本和 MCP 调用方并刷新设置页。

| 原配置键 | 新配置键 |
| --- | --- |
| `chat_cost_guard_enabled` | `api_cost_guard_enabled` |
| `chat_cost_guard_max_request_cost` | `api_cost_guard_max_request_cost` |
| `chat_cost_guard_overdraft_tolerance` | `api_cost_guard_overdraft_tolerance` |
| `chat_cost_guard_estimate_multiplier` | `api_cost_guard_estimate_multiplier` |

3. 迁移 355 增加任务整单基础预估、高峰因子、执行标记、资金状态、实扣凭证与恢复索引，移除 `plan_group_rate_multiplier_enabled`。历史任务与账单保留原金额，不回填分摊。检查已关闭的开关仍关闭，已开启的站点须验证 Images、Gemini 和 Responses 生图的单次上限和并发预占。
4. 迁移 356 增加安全重排与付款人预占索引，以及只读查询视图 `billing_reserved_subscription_holds`。无需回填或重算历史金额。API Key 认证快照增加冻结余额，旧缓存自动回源。
5. 抽查历史账单、跨入口争用、订阅优先实扣与失败释放。关注续期故障、冻结残留、负余额、指纹冲突、待办年龄和 `creative.provider_outcome_unknown`。发现重复扣费或金额不守恒时暂停新任务，保存凭证。排查时避免记录原图、提示词和密钥。
6. 回退前再次排空。旧版依赖已删除列与旧配置键，按通用回退流程恢复兼容备份，核对备份后的新账单及配置。若保留迁移记录并单独恢复结构，必须一次性按表反向迁移设置，重新升级时再将回退期间的实际值转回新键。缺省项保持缺省。无法完整保留新账单或排空时优先前向修复。

<a id="migration_350_remove_openai_live"></a>
### 迁移 350：OpenAI Live 协议与子系统下线

1. 按通用流程排空流量、停机并备份 PostgreSQL、Redis 与配置文件。OpenAI Live 网关入口移除并返回 404，分组 `allow_live` 返回 400，`GET /api/v1/admin/groups/live-capability` 移除后落入 `/groups/:id` 返回非法 ID 的 400（Grok 实时语音 `GET /v1/realtime` 保留）。
2. `350_remove_openai_live_support.sql` 从 `groups` 与 `providers` 剥离 `openai_live` 并写入调度 outbox，清理 MCP 令牌和授权中的 `groups.live_capability.list`，最后删除 `groups.allow_live` 列。历史用量和错误日志的 `request_type=5` 保留为只读展示值。
3. 配置版本维持 4：v1 升级丢弃 `gateway.live`，v2/v3 升至 v4 丢弃 `gateway.openai.live`，v4 保留 `gateway.openai.live` 时启动阶段在内存忽略并告警（不改写磁盘）；`GATEWAY_LIVE_MAX_SESSION_DURATION_SECONDS` 按已退役变量告警。
4. 认证快照版本升至 `57`，旧 `live:call:*` 与 `concurrency:live:*` Redis 键自然过期。`tokenrouter-data` v2 导入会自动忽略 OpenAI OAuth 中的旧 `openai_live`。回退须同时恢复升级前数据库与配置备份。

<a id="gateway_execution_cutover"></a>
### 全协议网关执行层

- 本次重构没有新增 SQL、配置迁移或 Redis 键格式。按通用流程排空旧实例的请求、轮次和完成队列，整体切换。存量视频任务在新进程按原用户、Key、分组和提供商绑定查询。进程内 WS、Live 连接需由客户端重连。
- 恢复流量前核对协议目录、模型映射、首个业务输出、错误率与换号次数。检查旧任务查询与下载、结算去重、未释放并发和长连接数。异常时保留请求 ID 和诊断快照，暂停新流量并排空。
- 仅回退该重构时可整体恢复原版本，保留数据库和 Redis 中的既有归属及幂等键。若同一次升级还包含其他迁移，应同时执行相应回退规则。架构取舍和签名恢复差异见[执行边界](../decisions/gateway_execution.md#decision_log)。

<a id="config_version_4"></a>
### 配置 v4 与分组回退退役（349）

1. 停机并验证 PostgreSQL 与配置备份。迁移 349 删除分组的 `fallback_group_id_on_invalid_request`、对应外键及索引。管理接口和表单同时取消该字段。原先依赖 Antigravity Messages 提示词过长回退的调用方将直接收到请求错误。
2. [配置升级](../interfaces/configuration.md#config_versioning)自动删除 `gateway.failover.max_provider_switches_gemini`、`gateway.openai.live`、`scheduling.session_affinity.read_legacy_hash` 与 `scheduling.session_affinity.dual_write_legacy_hash`。只读挂载须先离线迁移。
3. 旧粘性键自然过期，不清空 Redis。Gemini 移除历史摘要匹配，未提供稳定会话身份的多轮请求可能重新选号。认证快照版本升级至 56。
4. 核对客户端限制和分组不可用回退、换号次数、限流、首输出时间、签名连续性、会话命中率、槽位与结算次数。旧程序仍访问已删除列，回退必须同时恢复数据库和配置备份。

### 分组推理强度

已有的[推理档位映射、上限及超限控制](../domains/routing_and_billing.md#group_reasoning_effort)会覆盖组内所有提供商。升级前检查混合分组的全局规则和模型匹配范围，尤其是设置为拒绝的分组。按分组映射后的模型名核对组合映射、实际用量及费用。Persistent 仍仅适用于 OpenAI 平台，无需数据库迁移。

### Codex 自动发现

- 新旧分组均默认开启[原生模型清单](../interfaces/model_catalog_and_marketplace.md#codex_model_catalog)，无需迁移。支持 HTTPS 自动发现的 Codex 刷新后可能用网关目录替代内置型号，部分型号专属功能可能变化。
- 升级后抽查普通与复合 Key 的模型选择器、默认推理档位和工具。可在分组「模型」页逐组关闭；手动设置过 `model_catalog_url` 的客户端须删除该行。清单存在客户端缓存，实际权限始终由网关核验。

<a id="config_version_3"></a>
### 配置文件版本 3 与大图交付

1. 升级前检查[图片容量配置](../interfaces/configuration.md#image_response_limits)和实例内存。原有 `gateway.upstream_response_max_bytes` 不再约束 Images；要保持较小图片预算，需在 v3 配置中显式设置两个图片上限。已有并发策略不变。
2. 可写 v2 文件自动备份为 `config.yaml.v2.bak` 后升至 v3，v1 文件按原版本备份并连续迁移。只读挂载使用[离线迁移](../interfaces/configuration.md#config_versioning)。无需修改数据库结构，原有输出键仍可下载。
3. 用测试上游核对图片大小、实际 HTTP 状态和逻辑错误码。回退前排空生图及交付任务，停机，恢复匹配旧版本的配置备份、部署环境和前端资源。

### 迁移 348 图片计费档位

1. 按通用流程排空流量、停机并验证备份。`348_image_billing_tier_1_5k.sql` 将 `1.5K` 加入用量表的合法档位，保留视频例外，不扫描或重写历史数据。
2. 升级后核对 [图片档位和实际金额](../domains/routing_and_billing.md#image_billing_dimensions)。历史漏记和缺价未自动修复。按请求 ID、Key 和资金去重记录对账，已扣费的请求不可重复结算。仅回退程序不能撤销约束变更。

### 迁移 347 下线 Admin Key

1. 升级前停止依赖 Admin Key 的外部支付调用及自动化脚本，核对待充值订单并安排人工处理。管理 REST 只接受管理员 JWT，没有替代服务凭据。按通用流程停机、备份并同步升级前后端。
2. `347_remove_admin_api_key.sql` 删除 `settings` 中的 `admin_api_key`，从 MCP 令牌和 OAuth 授权中移除查询、重置和删除密钥的权限。受影响的待确认请求需重新发起，空权限不会扩权。历史审计保留。
3. 核验仅凭旧密钥访问现有管理接口返回 401，`GET`、`DELETE /api/v1/admin/settings/admin-api-key` 和 `POST /api/v1/admin/settings/admin-api-key/regenerate` 返回 404。检查管理员登录、普通网关 Key 和其他 MCP 权限。
4. 仅回退程序无法恢复已删除的密钥与权限。完整回退需恢复升级前数据库备份及匹配版本，旧密钥届时可能重新生效。

### 迁移 346：管理员使用记录性能趋势

1. 按通用流程停机并备份。`346_usage_performance_trend.sql` 为多维小时表增加首包／首字与 TPS 的和及样本数，并为聚合状态新增独立覆盖起点。迁移保留已有用量、费用和总耗时，启动时无需同步扫描历史明细。
2. 启用用量聚合后按[回填规则](pre_aggregation.md#usage_state_ownership)逐小时补算。核对 `performance_coverage_start`、后台告警及近期样本。已清理的明细不能恢复缺失的计时。旧程序不维护新增字段，回退按通用规则恢复对应版本备份。

### 迁移 344–345 分组图片模型与媒体报价

1. 升级前排空在途任务并备份数据库和 Redis。留空分组继承 `gpt-image-2.6-sunburst`；需要固定型号时在「协议与访问」填写。升级后验证普通和复合 Key 认证快照重建、图片工具及 GIF 选路。
2. Grok 目录价按输出质量与分辨率区分并计入源图，核对自定义按张价及报价。新用量及创作任务保存计价证据，历史账单不重算。回退前排空新任务并恢复匹配的程序、数据库与缓存备份。

### 迁移 343 移除隐式模型选择

1. 停机前备份数据库与 Redis，检查仍依赖全局换模型的 Antigravity 分组，按需显式配置映射。升级后全局开关和四个回退型号设置会被删除。普通提供商中的 Spark 请求按通用能力、额度与冷却处理。
2. 升级后检查已暂停的空型号定时计划，补选模型后重新启用。历史结果保留，纯独立工具计划维持原状。调用管理测试接口的脚本须传入 `model_id`。
3. 回退要恢复升级前备份和对应版本，避免重新启用错误的模型选择策略。

### 迁移 342 移除 Spark 影子提供商

1. 停机前核对仅绑定影子的分组，按需补充普通提供商。母提供商不会自动加入影子分组或继承其调度配置。按通用流程排空流量并备份 PostgreSQL 和 Redis。
2. 迁移软删除影子，解除分组绑定，清理影子定时测试计划和结果，删除提供商表的 `parent_provider_id` 和 `quota_dimension`。历史用量和扣款保持原提供商 ID。管理 HTTP 和 MCP 创建入口一并下线。
3. 启动后核对[调度快照](../architecture/provider_scheduling_and_cache.md#scheduler_snapshot_consistency)重建、分组候选和普通 OpenAI 提供商的 Spark 请求。回退须停机恢复升级前数据库、Redis 及匹配的应用版本。

### 迁移 341 OpenAI 持续推理权限

1. `341_group_openai_persistent.sql` 为存量和新建分组默认允许持续推理。限制高成本请求的分组应在恢复流量前复核独立开关，固定推理上限不限制此模式。
2. 核对[认证缓存](../architecture/provider_scheduling_and_cache.md#scheduler_snapshot_consistency)、目录与[原生 Responses](../interfaces/openai_upstream.md#responses_native_features)；音视频文件 ID 或后台任务改用支持输入。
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

- 分组与协议剥离：`338_remove_batch_image_support.sql` 从分组协议与回退剥离 `image_batches`、重算 `allow_image_generation` 并写 `group_changed` outbox。
- 提供商与表列删除：剥离提供商 `gemini_batch_generate_content`、`vertex_batch_prediction`（写 `provider_changed` outbox），删除 `batch_image_{events,items,jobs}` 表及分组/价卡三列；`usage_logs` 不变。
- 路由与管理面：`/v1/images/batches`（含无 `/v1` 别名）返回 `404`，协议目录缩至 27 项（26 客户端 + `qoder_chat`），管理 API/MCP/计费面板移除对应项。
- 导入与缓存：`tokenrouter-data` v2 导入剥离旧批处理协议，认证缓存升版重建（见[认证快照](../architecture/provider_scheduling_and_cache.md#认证快照)）。
- 配置兼容：v1 升级丢弃 `batch_image.*`；v2 残留顶层 `batch_image` 段在内存裁剪并告警（不改磁盘）；`BATCH_IMAGE_*` 按退役变量告警（见[已退役和改名的键](../interfaces/configuration.md#retired_and_renamed_keys)）。
- 升级与回退：停机前排空在途批量图片作业并备份 PG；外部 GCS 桶、Redis `batch_image:queue:*` 与配置 `batch_image:` 块可按需清理。回退旧版本须停新进程并恢复升级前数据库备份。

### 迁移 333：分组级 Anthropic 提示词缓存策略并移除全局与提供商 TTL 覆写

- 分组断点策略：`333_group_anthropic_cache_policy.sql` 为 `groups` 新增 `anthropic_cache_breakpoint_policy`（默认 `'passthrough'`，含 `converted_only`/`inject_if_missing`/`rewrite`）与 `anthropic_cache_breakpoint_mode`（`'explicit'`/`'top_level'`）。
- TTL 列与旧项清理：新增 `groups.anthropic_cache_ttl_policy`（默认 `'follow_request'`，含 `'5m'`/`'1h'`），删除系统设置 `enable_anthropic_cache_ttl_1h_injection`、`rewrite_message_cache_control` 及 `providers.extra.cache_ttl_override_{enabled,target}`。
- 结算与缓存：移除 5m/1h 计费覆写改按上游实返桶结算（`usage_logs.cache_ttl_overridden` 保留历史只读，新请求为 `false`）；认证缓存升至 `51`。
- 升级与回退：旧全局/提供商覆写不自动迁移，升级后按需配置分组策略（如 OpenAI 转 Claude 设 `converted_only`；强制 1h 按 5m 计费需显式设 `cache_write_1h_price`）。撤销表结构或恢复旧键须恢复升级前数据库备份。

### 迁移 330 与 331：价格配置 Ultrafast 倍率、移除 Flex 档位与分组级 Anthropic 策略

- Ultrafast 替换 Flex：`330_pricing_ultrafast_replace_flex.sql` 删 `flex_multiplier` 并加可空正数 `ultrafast_multiplier`（`pricing_config_model_pricing`）；OpenAI 网关拒 `service_tier: "flex"`（`400`），历史 `flex` 记录仍展示。
- 分组 Anthropic 策略：`331_group_anthropic_policy_remove_global_tier_policies.sql` 为 `groups` 加 `anthropic_fast_policy`（默认 `'filter'`，含 `follow_request`/`force_fast`/`block`）与 `anthropic_context_1m_policy`（默认 `'pass'`，含 `filter`/`block`）。
- 全局项移除与回退：删除 `openai_fast_policy_settings`、`beta_policy_settings` 及 `/api/v1/admin/settings/beta-policy`，认证缓存升至 `50`。旧全局策略不自动迁入分组，升级后按需调整；撤销结构或恢复旧记录须恢复升级前数据库备份。

### 迁移 329：分组 OpenAI 加速档位白名单与禁用动作

- 变更影响：`329_group_openai_fast_tiers.sql` 新增 `groups.openai_fast_allowed_tiers`（默认 `["priority"]`，`force_ultrafast` 分组回填含 `ultrafast`）与 `openai_fast_disallowed_action`（默认 `'downgrade'`），认证缓存升至 `49`。
- 升级与回退：分组默认仅放行 `priority` 并降级 `ultrafast`，需开放 `ultrafast` 时在请求策略手动开启；无需额外停机，撤销表结构须恢复升级前数据库备份。

### 迁移 327：DeepSeek 独立 OCR / TTS / ASR 端点与计费配置

- 价卡新增列：`327_deepseek_ocr_tts_asr_support.sql` 为 `pricing_configs` 新增可空 `deepseek_ocr_price_per_1k_pages`（`$0.225/千页`）、`deepseek_tts_price_per_10k_chars`（`$0.45/万字符`）与 `deepseek_asr_price_per_hour`（`$0.116/小时`）。
- 协议回填：为存量活跃且已含 `deepseek_{search,fetch}` 的 DeepSeek API Key 提供商回填 `deepseek_{ocr,tts,asr}`（纯文本中转保持不变）。
- 升级与回退：`groups.allowed_protocols` 不变，按需放行 `POST /v1/tools/{ocr,tts,asr}` 后模型广场自动展示工具价卡。未写新配置前支持单版本二进制回退；撤销表结构或回填须恢复升级前数据库备份。

### 迁移 325：支付金额列精度收敛至 `DECIMAL(22,4)`

- 变更影响：`325_widen_payment_monetary_precision.sql` 将 `payment_orders`（`amount`、`pay_amount`、`fee_{fixed,rate_amount,amount}`、`refund_amount`）与 `subscription_plans`（`price`、`original_price`）扩至 `DECIMAL(22,4)`（收敛 `v0.8.2` 的 `DECIMAL(20,4)`）。
- 升级与回退：runner 兼容 `323_payment_currency_exchange_rates.sql` 的 `v0.8.2` 与新版双校验和，可直接升级；`DECIMAL(22,4)` 保留原 18 位整数范围并兼容旧二进制读取，回退列类型须恢复数据库备份。

### 迁移 324：DeepSeek 独立 Search/Fetch、Alpha Search 与计费配置

- 价卡新增列：`324_deepseek_search_fetch_support.sql` 为 `pricing_configs` 新增可空 `deepseek_{search,fetch}_price_per_1k`（默认 `$0.75/1K`）与 `deepseek_model_tool_billing_enabled`（默认 `false`）。
- 协议回填：为 `upstream_protocols` 非空的活跃 DeepSeek API Key 提供商回填 `openai_alpha_search`、`deepseek_search` 与 `deepseek_fetch`。
- 升级与回退：`groups.allowed_protocols` 不变，按需放行 `POST /v1/tools/{search,fetch}`、`/v1/alpha/search` 并开启服务端联网工具计费。未写新配置前支持单版本二进制回退；撤销结构或回填须恢复数据库备份。

### 迁移 323：支付计价基准币种与多币种结算汇率

- 列扩宽与基准币种：`323_payment_currency_exchange_rates.sql` 将订单与套餐金额列从 `DECIMAL(20,2)` 扩至 `DECIMAL(22,4)`（适配 `KWD` 等三位小数并保留 18 位整数），幂等设 `PAYMENT_BASE_CURRENCY = 'CNY'`。
- 存量汇率迁移：基准为 `CNY`、配有正数 `SUBSCRIPTION_USD_TO_CNY_RATE` 且无 `PAYMENT_EXCHANGE_RATES` 时，迁入汇率表 `USD` 项并将空币种套餐回填为 `USD`（否则留空继承基准币种）。
- 升级配置：启用异币种收款实例（如 `CNY` 基准配 `USD` Infini/Stripe/Airwallex）须补齐外币汇率，否则结账页置灰拦截下单（见[多币种计价](../domains/payments_and_entitlements.md#multi_currency_pricing)）。
- 兼容与回退：设置、支付 API 与 MCP 写入口自动同步 `SUBSCRIPTION_USD_TO_CNY_RATE`；未写三位小数时支持单版本二进制 `float64` 回退（`v0.8.2` 校验和由 runner 放行并经 `325` 收敛），回退列类型或三位小数数据须恢复数据库备份。

### 迁移 322：使用记录来源归属约束校验

- 变更影响：`322_validate_usage_source_attribution.sql` 以 `SHARE UPDATE EXCLUSIVE` 锁校验 `usage_logs_source_attribution_check`，供峰值查询按 `user_id IS NOT NULL` 走覆盖索引；大表需预留扫描耗时。
- 升级与回退：确认 `pg_constraint.convalidated=true`（兼容旧二进制回退）；若脏数据失败，对照 `304_system_model_usage.sql` 的 `CHECK` 谓词修正归属、系统标记及须为空或零的团队/订阅/扣费列后重跑。

### 迁移 320：价格配置免费 Fast 开关下线

- 变更影响：`320_drop_pricing_config_free_openai_fast.sql` 删 `pricing_configs.free_openai_fast` 并移除管理项；模型广场按候选路由与 `openai_fast_policy` 裁剪档位（见[档位展示](../interfaces/model_catalog_and_marketplace.md#marketplace_service_tiers)）。
- 升级与回退：原开启 `free_openai_fast` 的请求改按生效 Fast 费率结算（需免加价可在价格配置设 `fast_multiplier: 1`）；回退旧二进制前须恢复升级前数据库备份。

### 迁移 318、319：Ops 错误状态码

- 318 保存实际发给客户端的 HTTP 状态，319 区分旧记录的逻辑码回退与新记录中缺失的 HTTP 状态。两步均保留原有数据，升级和回退都可读取旧版本写入的记录。
- 历史流式错误的实际 HTTP 响应无法从逻辑错误码还原。查询和筛选口径见[运维监控与告警](ops_monitoring_and_alerting.md#实时与历史查询)。

<a id="ir_protocol_conversion"></a>
### 未发布：协议转换引擎统一为 IR 管线（无数据库迁移）

- 引擎替换：跨协议转换、Antigravity/Qoder 及同协议 Responses 工具适配（OpenAI API Key、Grok、DeepSeek、WS HTTP 桥）切至 `internal/protocol/{convert,codec/*}`（见[协议转换](../architecture/protocol_conversion.md)）。
- 无运行时回退开关：旧 `internal/protocol/bridge` 与成对串联代码随本版删除，无配置项、环境变量或请求头开关，升级与回退均按前后端整体切换执行。
- 旧会话裸签名边界：旧引擎写入历史的裸签名或密文（无 `trc1:` 前缀）在首轮跨协议请求标为 `unknown` 并本地剥离，请求正常完成但不延续旧推理；同协议透传仍原样转发裸令牌。
- 旧会话推理缓存与直连边界：仅含 `encrypted_content`（`summary` 为空）的旧 Responses 推理转 Chat 时不再读 Redis（新无令牌推理改走 `trc1:plain`）；含 `trc1:` 信封的历史绕过网关直连官方 API 会被拒。
- 首轮提示缓存命中：存量长会话升级后首轮若遇降级工具名、消息块原序或确定性 JSON 序列化差异，可能出现一次缓存未命中；后续相同输入生成逐字节确定请求体并恢复命中。
- 存储与进程内状态：无 PG 迁移，`config.yaml`、`TokenUsage` 与 `usage_logs` 计费口径不变；Redis `reasoning_content:` 旧键随 7 天 TTL 自然过期；进程内 `GeminiToolCalls`（1 小时 TTL）与 WS `ToolMap` 重启后按新请求重建。
- 回退限制：停新进程切回旧版二进制即可（不损 DB/Redis）。旧版不识 `trc1:` 信封，升级期写入 `trc1:` 的跨协议或混合分组会话回退后按未知裸签名触发一次剥离重试或需客户端新开会话。

下表列出客户端与运维可感知的差异。完整编号和验收依据见[协议转换差异裁决](../decisions/protocol_conversion_ir_refactor.md#acceptance_differences)。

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

- 变更影响：`316_cache_write_5m_and_anomaly.sql` 为四张价卡表新增可空 `cache_write_5m_price`、为 `usage_logs` 新增 `cache_write_anomaly` JSONB；存量 `cache_write_price` 保持统一价语义。
- 升级与回退：整体升级后核对价卡 `统一 / 5m & 1h / 30m & 12h` 模式与用量 TTL 标签；回退前将用了 `cache_write_5m_price` 的条目改回统一价或恢复备份（见[缓存写入分档](../domains/routing_and_billing.md#cache_write_pricing)）。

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
  - 删除 `ALIPAY_MOBILE_PRECREATE_DEEP_LINK` 与 `GEMINI_CLI_OAUTH_CLIENT_SECRET`；见[配置样例](../../deploy/config.example.yaml)与[配置版本](../interfaces/configuration.md#config_versioning)。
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
- 验证与回退：抽检分组探针和手动测试的归属与提供商限额累计（确认用户资金不变）；跨过迁移 322 自动校验 `usage_logs_source_attribution_check`（早于 322 可手工校验）。回退需恢复备份或切兼容版本。

### 迁移 303：模型配置引用

- 变更要点：`303_model_price_references.sql` 增加 `reference_model`，属性引用存入 rules JSONB。
- 回退限制：前后端需配套升级；旧编辑器保存可能清除引用，回退前需将引用展开为完整配置或移除并备份。

<a id="batch_image_protocol_admission"></a>
### 批量图片配置统一与用户页面移除（无数据库迁移，已由迁移 338 取代）

- 变更影响：当时移除 `/batch-image` 与 `/docs/batch-image` 页面并保留 `/v1/images/batches`，退役 `batch_image.{enabled,queue_enabled,vertex_enabled}` 及环境变量，改由分组 `image_batches` 与提供商协议准入。
- 后续取代：迁移 `338` 已将 `/v1/images/batches` 全部路由、三项协议、任务表及顶层 `batch_image` 配置整体下线（见[迁移 338](#remove_batch_image_support)）。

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

- 停机迁移：停旧后端备份后升级；将未删的 Antigravity `apikey`/`upstream` 置为 `status=inactive`、`schedulable=false` 并写调度 outbox，保留 ID、凭据和历史用量。
- 替代接入：需继续接中转网关时，改建对应协议的 Anthropic 或 Gemini API Key 提供商（Base URL 填完整前缀如 `https://gateway.example/antigravity`）。

<a id="provider_name_migration"></a>
### 迁移 282：提供商名称统一（Account -> Provider）

- 停机要求：等待在途结束并停旧后端，备份 PostgreSQL、Redis 与配置；回退需同时恢复三者与旧前端。
- SQL 迁移：`282_rename_accounts_to_providers.sql` 原地改名表、列、索引与序列（锁等待 10 秒、语句上限 120 秒，冲突全回滚，不回填 `usage_logs`）。
- 接口与归档：管理端 API 切至 `/api/v1/admin/providers`（无旧路径兼容），启动配置兼容旧键名；`tokenrouter-data` v2 导出集合改为 `providers` 并拒绝旧 `accounts`。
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
