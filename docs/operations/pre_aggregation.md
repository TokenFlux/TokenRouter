# 使用记录与运维预聚合

本文记录 Usage 与 Ops 预聚合数据的生成、组合查询路由、透明降级、历史回填及清理规则。预聚合属于可重建查询数据，不参与余额、订阅、额度或账单结算；计费事实始终以结算事务和账本表为准。

## 章节导航

- [控制面与管理接口](#preaggregation_control)：部署硬开关、运行时设置与回填 API。
- [使用记录聚合](#使用记录聚合)：Usage 小时/日表维度、实时推进与历史回填。
- [运维聚合](#运维聚合)：Ops 小时/日桶调度、零值桶与 heartbeat。
- [查询路由与透明降级](#query_routing_and_fallback)：组合数据源拆分规则与强制 raw 场景。
- [一致性、清理与备份](#一致性清理与备份)：删除重算、retention 清理与恢复边界。
- [故障定位](#故障定位)：页面为空或变慢时的排查顺序。

<a id="preaggregation_control"></a>
## 控制面与管理接口

数据库运行时配置保存在单键 `pre_aggregation_settings` 中（缓存 15 秒，更新后立即通知后台任务；读取失败时热路径沿用缓存，否则用部署默认值）：

```json
{
  "usage": { "enabled": true, "interval_seconds": 60 },
  "ops": { "enabled": true }
}
```

- `usage.interval_seconds` 范围 30 到 3600 秒。
- 部署硬上限（需重启）：`usage.aggregation`（`enabled`、`{interval,lookback}_seconds`、`backfill_{enabled,max_days}`、`{hourly,daily}_retention_days`）、`usage.retention`与 `ops.{enabled,aggregation.enabled}`；`ops_monitoring_enabled` 关亦停 Ops 聚合。
- 管理接口位于 `/api/v1/admin/settings`：
  - `GET /pre-aggregation`：返回规范化设置、部署能力及 `usage_status`、`ops_status`。
  - `PUT /pre-aggregation`：完整替换 Usage 与 Ops 运行时设置（不局部合并）。
  - `POST /pre-aggregation/backfill`：提交 `{"days": N}` 异步回填最近 N 天 Usage，返回 `202 Accepted`（需部署开启回填、Usage 启用且不超最大天数）；Ops 暂无手工回填接口。

## 使用记录聚合

核心表结构：

| 表名 | 职责 |
| --- | --- |
| `usage_analytics_hourly` | UTC 小时粒度的多维汇总明细 |
| `usage_analytics_daily` | 从小时表滚动重建的 UTC 日桶 |
| `usage_group_model_metrics_hourly` | 按 `(bucket_start, group_id, model)` 汇总的模型广场运行指标小时表（仅统计已完成用户请求的 Token、TTFT、TPS 与总耗时加权中间量） |
| `usage_analytics_aggregation_state` | 单行状态：实时水位、连续覆盖起点、原始数据起点、性能趋势覆盖起点、模型运行指标覆盖与回填游标、自动/手工回填游标及最近结果 |

实时任务、回填、删除重算与清理共用同一分布式单例锁。调度、设置页和仪表盘共用 `usage_analytics_aggregation_state`。先完成小时聚合和受影响的已闭合 UTC 日重建，再提交实时水位。状态读取或提交失败时停止本轮聚合和回填，下轮从持久化水位重试，保留期维护独立执行。

维度与口径约定：

- 聚合维度包含用户、计费用户、团队、API Key、分组、内部请求模型（已去复合前缀并经 Key 重定向，列名沿用 `requested_model`）、请求类型、流式标记、计费类型、计费模式、平台快照、入站端点与请求来源（用户/系统）。系统归属在多维桶用零标记；原始客户端模型、上游提供商、request ID、上游模型等未入表维度须走原始表。
- 平台归属读取写入时的 `usage_logs.platform` 快照（未选定提供商为 `unknown`），后续提供商或分组调整不改历史归属。管理员仪表盘业务请求数、Token 和时延仅统计用户请求，提供商成本包含系统开销。
- 实时推进与加锁：实时任务按周期运行并用 `lookback_seconds` 重算水位附近小时以吸收迟到记录；触及已闭合 UTC 日时同步重建日表。并发控制优先用 Redis 任务锁，不可用时回退 PostgreSQL advisory lock，叠加进程内原子标记防重入；删除重算同样持有该锁。

<a id="usage_state_ownership"></a>
### 历史回填与状态所有权

自动回填从新到旧按 UTC 小时推进，约束如下：

- 最多每分钟启动一轮，每轮上限 24 小时块、数据库预算 10 秒。
- 完成至少 1 小时后预算耗尽会保存游标并保持 `backfill`（不报错误）；首小时耗尽仍未完成才进入 `error`。
- 跨过完整 UTC 日前须先成功重建对应日表；重启后从持久游标续跑，UPSERT 幂等。

普通历史与独立指标回填完成后，空闲轮次从旧到新检查一个处于小时和日保留期内的 UTC 日。对有明细且缺失的小时补算。进程重启可重复检查，不重置普通回填游标。

延长保留期无法恢复已清理的数据。自动修复在补小时之前，按完整维度和全部计数、费用、耗时核对原日汇总。只有日表缺失或原日表每一行都能由现存小时准确重现时才重建该日。否则仅修补小时，保留原日表。主动删除用量后的重算仍按删除结果更新。

手工回填使用独立目标与游标，共用同一任务锁与预算。状态行按字段所有权隔离：手工请求只改目标与游标，实时任务只改水位与结果，后台推进/清除手工游标时做 CAS 校验，避免覆盖新提交的手工请求（聚合 SQL 执行期间不持行锁）。

状态字段：`phase`（`disabled`/`idle`/`live`/`backfill`/`error`/`unavailable`）、`live_watermark`、`lag_seconds`、`coverage_start`、`source_oldest_at` 与 `last_*`；`phase=idle` 不代表目标范围已覆盖。

管理员性能趋势的 `performance_coverage_start` 既是连续覆盖起点，也是下一个待补算小时的排他终点。首次实时聚合成功时从本次扫描起点所在 UTC 小时初始化，连续新建的历史小时可同步扩展覆盖。补算已存在的小时只更新首包／首字和 TPS 的和及样本数，提交后才推进独立进度。清理重算和实时聚合在同一事务内重建这些字段。

## 运维聚合

- 表与粒度：`ops_metrics_hourly` 按全局、平台、平台+分组保存成功数、错误分类、Token、耗时和首 Token 延迟，无流量小时写入全局零值桶以区分「无流量」和「未聚合」；`ops_metrics_daily` 已停止写入（无业务读取，暂保留物理表供清理与兼容）。
- 调度节奏：小时任务每 10 分钟重算减去 5 分钟安全延迟后的最近稳定 UTC 小时，不自动大范围回填更早历史。任务锁同样优先 Redis、回退 PG advisory lock，结果写入 `ops_job_heartbeats`。
- 状态 phase 为 `disabled`/`pending`/`idle`/`error`/`unavailable`；查询能否走聚合按目标小时逐桶检查覆盖。

<a id="query_routing_and_fallback"></a>
## 查询路由与透明降级

所有查询区间采用半开区间 `[start, end)`，确保日表、小时表与原始表边界不重叠。

### Usage 组合查询

支持的查询将 `[start, end)` 拆分为四段合并：

1. `coverage_start` 之前的头部：读 `usage_logs`。
2. 连续覆盖内的完整 UTC 日：读 `usage_analytics_daily`。
3. 聚合区间两端不足一整天的部分：读 `usage_analytics_hourly`。
4. `min(end, live_watermark)` 向下取整至 UTC 整点到 `end` 的尾部：读 `usage_logs`（`end` 晚于水位时覆盖当前活跃或未聚合窗口，不晚于水位时补齐末尾不足 1 小时片段）。

具体场景与边界：

- 时区与趋势重分桶：普通 Usage 趋势（总览、Top API Key、Top 用户）合并小时表与原始首尾后按 `occurred_at` 转目标时区分组。团队总览与成员按日序列遇到半小时或 45 分钟等非整点 UTC 偏移时，因本地午夜切开 UTC 小时桶，直接读 `usage_logs`。
- 当日首桶与实时指标：当日首桶未闭合但 `live_watermark` 已入今日且落后 `end` 不超 15 分钟时，仪表盘、批量 Key/用户与分组今日费用按 `[todayStart, end)` 读 `usage_logs`，累计、昨日与 30 天总额仍走聚合表。
- 水位落后回退与近实时窗口：`live_watermark` 尚未进入今日或落后超过 15 分钟时，上述今日费用入口整单回退原始表；最近 5 分钟 RPM/TPM 始终读 `usage_logs`。
- 复用入口：团队总览/成员趋势、公开 `/usage` 累计与今日摘要、管理端分组费用汇总、管理员用户消费排行与 Top 趋势均复用组合源。用户排行按 `billing_user_id` 汇总（团队 Key 归付款主体 Team Owner，缺失回退 `user_id`）再关联 `users` 取最新用户名/邮箱，不把身份字段固化进聚合表。
- [管理员性能趋势](../interfaces/http_api.md#usage_export_tasks_api)按查询时区合并 UTC 小时与原始首尾。按实际保留的小时范围修正覆盖起点。总耗时使用普通覆盖，首包／首字和 TPS 仅使用同时满足普通与性能覆盖的完整小时。性能尚未覆盖的旧小时从明细补算这两项，避免重复累计总耗时。先累加各自的和与样本数，再求均值。非整点时区直接读取明细。
- 模型广场运行指标：按 `model_metrics_coverage_start` 与 `live_watermark` 读 `usage_group_model_metrics_hourly`，并以独立 2 秒预算补查未覆盖首尾原始表（首段缺口超 24 小时跳过扫描待后台回填；本地 2 秒超时且调用方未取消时记录限频告警并降级返回已加载聚合结果）。
- 直接走 raw（非故障）：聚合关闭、覆盖不足 1 完整小时、按提供商/request ID/非请求模型筛选、目标统计无聚合实现。聚合 SQL 报错时透明重试完整 raw 查询（同操作告警限每分钟 1 次），不混加部分聚合与 raw 结果。

<a id="dashboard_totals"></a>
### 全站仪表盘与首页累计

管理端统计、快照和公开首页共用全站用量窗口。累计值包含仍保留的有效日汇总，明细保留期只约束明细回源。已补到最早来源小时且已闭合的首个 UTC 日直接使用当天的汇总，即使首日从日中开始且小时数据已过期。回填尚在首日中途时按未覆盖明细和已覆盖小时拆分，避免重计。

- 累计按 UTC 闭合日读日汇总，本地午夜不截短累计窗口。闭合日与本地今日交叠时，另按小时读取交叠的今日部分，只计入今日。其余已覆盖小时和水位之后的明细可供两种统计共用，水位所在小时读明细。
- 非整点时区或夏令时造成今日已过 24 小时时，今日用明细分段，仍只累计一次。今日和本小时分别按用户 ID 去重，排除系统占位 ID。
- 请求、四类 Token 和总耗时只统计用户请求。管理员平均响应时间以全部用户请求为分母，缺失耗时计零。费用保留各来源实际记录的标准费用、实扣和提供商成本。最近五分钟 RPM、TPM 与注册用户总数独立查询。
- 关闭聚合、覆盖不足或聚合查询失败时，后台与首页均从查询时刻往前 `usage.retention.logs_days` 天所在的 UTC 零点开始读取明细，截止时刻不计入。分区中超期但未清理的记录不计入降级累计。
- 管理端只接受新版 Redis 快照，公开统计仅缓存公开字段，按本地日期、明细窗口与开关合并并发读取。缓存时间不超过配置的新鲜期和 15 秒。聚合完成、删除重算或设置变更后失效。

### Ops 查询路由

外部接口不接受数据源参数，后端统一解析为 `auto` 或 `raw`：

- `auto` 对稳定完整小时读 `ops_metrics_hourly`，两端不完整片段读原始表；任一小时缺覆盖、数据异常或 SQL 报错时自动重跑完整 raw 查询。
- 强制 raw 场景：聚合关闭、配置了自定义忽略状态码（未入聚合维度）、实时流量与告警计算等严格即时查询。
- 概览和合并快照查询原始数据时，延迟统计有独立的 2 秒预算。预算耗尽后，只要请求仍有效且其余查询成功，接口就返回 200。超时片段保留请求数、Token 数和错误统计，请求耗时与首 Token 延迟只汇总可用的样本。

## 一致性、清理与备份

- 管理员清理触发重算：Usage 清理任务一旦删过原始记录，无论成功、取消或后续失败，收尾均在聚合器独立 context 中登记异步重算（不受 `backfill_enabled` 或运行时开关限制，不推进正常水位）。
- 周期清理：Usage 定时任务每 6 小时按 retention 清理小时/日聚合与 `usage_logs`，并归档删除 `usage_billing_dedup`（关闭部署层 Usage 聚合会连带停止周期清理）。Ops cleanup 按自身配置清理 Ops 聚合表。
- 备份与停机：聚合表属于备份可选数据组，恢复备份后需重新核对水位、覆盖桶与 heartbeat。排除用量数据导致状态行缺失时，首次进度写入在事务内补建初始行；查询故障不得视为缺行；原始 retention 越过缺口后无法回填重建。切勿手工篡改 watermark/coverage/heartbeat 掩盖故障。停止服务时取消在途聚合 SQL 并等待完成（受应用关闭预算约束）。

## 故障定位

页面为空或变慢时按序排查：

1. 检查部署硬开关、`pre_aggregation_settings` 与 `ops_monitoring_enabled`。
2. Usage 核对 `live_watermark`、`coverage_start` 与 `source_oldest_at`；Ops 核对小时 heartbeat 与零值桶连续性。
3. 检查 `last_error`、耗时、leader lock 与数据库 statement timeout。
4. 用同一半开区间与筛选条件对比聚合与 raw 结果，核对本地日期与 UTC 桶边界。
5. 核查 retention 或主动清理是否已删除原始记录。

新增聚合维度必须同步更新表唯一键、小时/日 UPSERT、查询构造器、覆盖测试、清理/备份表组和迁移，避免静默回退 raw 或错误合并数据。

相关文档：[可观测性](observability_and_data_lifecycle.md)、[路由结算](../domains/routing_and_billing.md)、[配置](../interfaces/configuration.md)、[迁移](deployment_and_migrations.md)、[目录](index.md)。
