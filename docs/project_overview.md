# TokenRouter 项目总览

本文定义 TokenRouter 的产品边界、仓库目录地图、核心术语与事实核验优先级，供初次接触仓库或判断需求归属时阅读；运行时启停与数据归属见[系统架构](architecture/system_architecture.md)。

## 章节导航

- [项目定位与范围](#项目定位与范围)：判断需求是否属于本仓库及新旧品牌标识兼容范围。
- [运行时组成](#运行时组成)：进程、存储与外部上游的职责概览。
- [仓库地图](#仓库地图)：定位后端、前端、迁移、部署与工具目录。
- [核心术语](#核心术语)：校准身份、路由、提供商与计费核心名词。
- [运行形态](#运行形态)：首次初始化、前端交付模式与官方部署入口。
- [事实来源](#事实来源)：代码、测试与文档不一致时的核实顺序。

## 项目定位与范围

TokenRouter 是面向多平台的 AI API 网关与运营管理平台：客户端持平台签发的 API Key 访问 Anthropic、OpenAI、Gemini 等兼容入口，服务端统一完成认证准入、模型路由、提供商调度、协议转换、故障转移、限流并发控制与计量结算，管理端提供用户自助、后台运营、支付订阅与运行观测。

- **仓库职责边界**：网关协议兼容与转发、身份/团队/Key/分组/价卡/提供商调度与结算状态机、Vue 3 控制台与公开页、PostgreSQL 前向迁移与 Redis 运行态、官方构建与部署资产。上游供应商自身可用性及外部支付机构最终清算由对应服务方负责。
- **品牌与兼容标识**：产品展示名为 `TokenRouter`，新发布技术标识为 `tokenrouter`；存量 `sub2api` 配置、导入归档、客户端协议与 Codex 稳定身份哈希种子保持兼容，详细规则见[部署与数据库迁移](operations/deployment_and_migrations.md#product_name_compatibility)。

## 运行时组成

系统按单实例模型部署（一个 Go 后端进程配一个 Vue 3 前端实例，同版本整体升级；工具链精确版本以 `backend/go.mod`、`.node-version` 与 CI 为准）：

| 组件 | 核心职责 | 数据持久性与依赖关系 |
| --- | --- | --- |
| Go 后端 | Gin HTTP 入口、网关转发、业务用例、后台 worker | 主进程，由 Wire 静态装配各模块与基础设施 |
| Vue 3 前端 | 用户面板、管理后台、公开页与首次初始化向导 | 可通过 `embed` 标签内嵌进 Go 二进制，或由外部静态站点独立托管 |
| PostgreSQL | 用户、路由、价卡、订单、订阅、用量、设置与审计主数据 | 权威持久存储，由 Ent schema 与手写前向 SQL 迁移演进 |
| Redis | 缓存快照、限流、并发槽、粘性会话、分布式锁与短期任务队列 | 运行时强依赖；故障时安全入口 fail-close，调度与部分查询按策略回源或降级 |
| 本地目录 / S3 | 数据库备份、导出 CSV、定价离线缓存与站点资源 | 按功能选用本地 `DATA_DIR` 或 S3 兼容对象存储 |

## 仓库地图

| 路径 | 职责范围 | 关键工程约束 |
| --- | --- | --- |
| `backend/cmd/server/` | 命令行入口、版本注入与进程退出 | 含 Wire 生成触发点 |
| `backend/internal/app/` | 依赖图装配、数据库引导（`bootstrap`）与分阶段启停（`lifecycle`） | 业务模块禁止反向导入 `app`；改装配后重新执行 Wire 生成 |
| `backend/internal/server/` | HTTP server、全局中间件链、可信代理 IP 与路由挂载 | 仅做传输接入，业务规则下沉至各领域模块 |
| `backend/internal/gateway/` | 网关准入、选号切换循环、流控保活、WS/Live 与异步完成结算 | 单次上游报文交换委托给 `upstream`，纯转换委托给 `protocol` |
| `backend/internal/protocol/` | 协议报文结构、统一 IR、单协议编解码器（`codec/*`）与跨协议转换（`convert`） | 纯计算叶子包，受标准库白名单与确定性序列化约束 |
| `backend/internal/upstream/` | 各上游平台 HTTP/WS 报文交换、认证刷新与用量查询适配 | 平台包之间互不导入；凭据持久化归 `provider` |
| `backend/internal/<module>/` | 各领域核心用例及 `httpapi`/`postgres`/`rediscache`/`provider` 适配子包 | 完整包职责与静态依赖见[后端模块地图](architecture/backend_modules.md) |
| `backend/ent/schema/`、`migrations/` | 实体 schema 定义与前向 SQL 迁移脚本 | 生产表结构演进一律新增 `migrations/*.sql`，禁止修改已发布迁移 |
| `backend/internal/config/` | 版本化 YAML 启动配置加载、环境变量引用解析与启动校验 | 与 PostgreSQL `settings` 表中的在线运行时设置生命周期分离 |
| `frontend/src/` | Vue 3 视图、共享组件、`src/api/` 类型客户端、Pinia store 与双语词条 | 模块边界见[前端模块与依赖](architecture/frontend_modules.md)，视觉规范见[前端 UI 规范](architecture/frontend_ui_conventions.md) |
| `plugin-sdk/` | 独立发版的 Go 插件 SDK 与 Web 前端插件 SDK | 协议契约见[插件契约](interfaces/plugin_contracts.md) |
| `deploy/`、`tools/`、`.agents/` | Compose/安装脚本、架构与格式检查工具、Agent 协作技能与模板 | 研发与校验入口见[开发、验证与上游同步](operations/development_workflow.md) |

## 核心术语

| 术语 | 精确定义 |
| --- | --- |
| 用户（User）与认证身份 | `User` 是拥有余额、订阅、并发额度和 API Key 的主体；`Auth Identity` 是邮箱、OAuth、Passkey 等登录方式到 `User` 的绑定（与网关 API Key 独立） |
| 团队（Team） | 共享所有权、成员角色与配额范围的组织单元；团队 Key 消费锁定 Team Owner 资金并累计调用成员配额 |
| API Key | 客户端调用网关的凭据与限额载体；普通 Key 绑定单一分组，复合 Key 通过 `前缀/模型` 在多个绑定分组间选组 |
| 分组（Group） | 面向用户的产品与路由策略单元（公开或专属），定义客户端入口协议、模型映射/白名单、基础倍率、调度模式与候选提供商池（可跨平台混合） |
| 价格配置（PricingConfig） | 可被多分组复用的跨平台定价表与计费设置（一个分组至多关联一份；模型权限与改写仍归分组） |
| 提供商（Provider）与平台 | `Provider` 是本地配置的上游账号凭据与调度状态；`Platform` 是其所属上游适配器家族（如 `openai`、`anthropic`、`gemini`、`grok`、`qoder`） |
| 模型名称链 | 请求依次经过客户端原始模型 -> 复合去前缀模型 -> Key 重定向模型 -> 分组映射模型 -> 提供商上游模型（三者可不同，按配置决定白名单与查价阶段） |
| 权益与使用记录 | 权益指可抵扣请求的订阅窗口、钱包余额及团队/Key 配额（以 `billing` 资金事务为准）；`Usage Log` 是请求完成后的统计与审计记录 |
| 运行时设置（Setting） | 存储在 PostgreSQL 并支持后台在线修改的站点/功能策略，区别于进程启动时只读加载的 YAML 配置 |

## 运行形态

- **初始化与正常服务**：未配置且未开启 `AUTO_SETUP` 时仅开放 setup 向导（或执行 `-setup` CLI）；初始化完成后加载配置、执行数据库迁移、构建 Wire 依赖图并按生命周期阶段启动后台任务与 HTTP 服务，收到信号后按序排空在途请求与队列再关闭存储连接。
- **前端交付与部署资产**：开启 `embed` 构建标签时由 Go 进程托管 `backend/internal/web/dist/` 并注入公开设置与 CSP nonce；关闭时仅暴露 API。部署操作手册见库外[中文部署指南](guides/deployment/index.md)与 [Docker 说明](../deploy/DOCKER.md)。

## 事实来源

当文档与代码表现不一致时，按以下权威来源核实意图后再修正错误一方：

1. **对外行为与跨模块流转**：路由与业务实现、接口/集成测试及前端调用方。
2. **持久化结构**：`backend/migrations/*.sql`、Ent schema 源文件与仓储 SQL 查询。
3. **配置与设置**：`backend/internal/config/`、`deploy/config.example.yaml` 及 `settings` 模块读写器。
4. **构建与门禁**：根目录 `Makefile`、`tools/` 检查器与 `.github/workflows/`。

分类导航：[架构](architecture/index.md) · [领域](domains/index.md) · [接口](interfaces/index.md) · [运维](operations/index.md) · [架构决策](decisions/index.md)
