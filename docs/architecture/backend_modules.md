# 后端模块地图

本文列出当前后端包的职责、静态依赖方向与主要运行协作，供定位代码和判断变更归属时使用。图中省略外部 Go 库、测试依赖和同层细节；业务规则由各专题说明。

## 章节导航

- [目录与包职责](#package_map)：从包名查找职责。
- [模块内部约定](#module_adapters)：判断核心、适配和测试代码应放在哪里。
- [静态依赖](#static_dependencies)：查看 Go import 方向和约束。
- [网关协作](#gateway_collaboration)：查看请求处理涉及的模块。
- [资金与任务协作](#funding_collaboration)：查看事务、权益和任务完成规则。
- [管理与后台协作](#management_collaboration)：查看设置、通知和观测的关系。
- [模块专题导航](#module_topics)：进入规则和运行专题。

<a id="package_map"></a>
## 目录与包职责

以下路径相对仓库根。树中列出全部顶层模块与领域专有子包；标准适配子包与跨模块集成测试套件按统一约定折叠，见树下说明表。`infra`、`pkg`、`protocol/codec`、`upstream/internal` 为分类目录，Ent 生成子包合并显示；目录同级不代表可相互导入。

```text
backend/
├── cmd/                                                 可执行命令入口
│   ├── cleanup-ingress-reject-logs/                     历史入口拒绝日志的清理命令
│   ├── jwtgen/                                          JWT 辅助命令
│   └── server/                                          服务器参数、版本信息与 app 启动
├── internal/                                            应用内部包；受 Go 导入范围约束
│   ├── provider/                                        上游提供商、凭据、授权、健康和维护
│   │   ├── modelrules/                                  内置提供商的路由身份、型号属性、执行约束和分组合并解析
│   │   ├── qodermodel/                                  Qoder 账号模型别名、快照索引和原生约束
│   │   └── transfer/                                    提供商导入、导出与 CRS 同步的传输值
│   ├── apikey/                                          网关 Key、认证快照、访问策略和失效传播
│   ├── app/                                             应用装配、依赖绑定和运行资源登记
│   │   ├── bootstrap/                                   数据库与 Redis 引导、迁移、密钥、时区及初始数据
│   │   └── lifecycle/                                   分阶段启停、请求屏障、派生任务等待与重启
│   ├── requestlog/                                      请求摘要、内存批写与管理员诊断归属查询
│   ├── plugin/                                          插件安装、配置、运行策略与开发目录
│   │   └── provider/testdata/
│   │       ├── configuration/                           插件配置与密钥注入测试宿主
│   │       └── hostdeath/                               Linux 父进程异常退出测试宿主
│   ├── audit/                                           管理员操作审计与审计数据清理
│   ├── backup/                                          备份、恢复、归档任务及兼容管理入口
│   ├── billing/                                         价格计算、资金、订阅、配额和事务命令
│   │   └── pricing/                                     价卡、模型价格解析、时区加载、时间倍率和纯费用计算
│   ├── bstats/                                          安装统计设置、持久实例标识和官方上报调度
│   ├── config/                                          版本化配置升级、加载、显式引用、默认值和校验
│   ├── creative/                                        创作台任务、临时素材、结果交付和资金恢复
│   ├── egress/                                          代理、TLS 策略、出站目标与故障隔离
│   │   └── urlpolicy/                                   上游地址、允许列表和重定向校验策略
│   ├── gateway/                                         请求准入、平台尝试、输出和完成编排
│   │   ├── admin/httpapi/                               管理员错误规则与纠正设置
│   │   ├── admission/                                   消费资格与分组准入
│   │   ├── audio/                                       语音合成、识别和声音资源请求
│   │   │   └── httpapi/                                 语音请求、资源写入保护和按收据交接用量
│   │   ├── clientmeta/                                  客户端识别、版本规则与审查亲缘线索解析
│   │   ├── compact/                                     压缩请求恢复、流观察与回退规则
│   │   ├── completion/                                  完成快照、结算、记录和有界任务池
│   │   ├── conversation/                                对话与多模态推理的提供商循环、恢复和完成资格
│   │   │   └── httpapi/                                 文本准入、派发适配和用量交接
│   │   ├── counting/                                    无计费的 Messages 与 Responses 计数循环
│   │   │   └── httpapi/                                 计数入口与 HTTP 响应
│   │   ├── deepseektools/httpapi/                       独立搜索、读取、OCR、语音合成与识别
│   │   ├── errorpolicy/                                 最终错误规则匹配、改写与配置快照
│   │   ├── execution/                                   请求、执行契约、原生用量与结果观测
│   │   ├── failover/                                    切号状态、重试预算与退避
│   │   ├── generation/                                  图片与视频共用的候选循环、尝试释放和重试窗口
│   │   │   └── httpapi/                                 图片和视频的请求适配、下载与任务交付
│   │   ├── httpapi/                                     网关协议入口路由与响应写出
│   │   │   └── exchange/                                已选提供商的请求构建、单次调用与响应适配
│   │   ├── image/                                       生图意图、权限与成图判断
│   │   ├── inference/                                   向量与独立 Alpha 搜索的尝试调度、反馈和完成
│   │   │   └── httpapi/                                 向量和独立 Alpha 搜索的准入、改写与计量
│   │   ├── modeldisplay/                                公开模型目录的展示数据和能力信息
│   │   │   └── httpapi/                                 本地模型列表、别名与 Gemini 详情
│   │   ├── modeltrace/                                  Key、分组、工具模型的变换追踪与响应恢复
│   │   ├── moderationflow/                              网关审核主体、Cyber 标记与完成输入
│   │   ├── promptpolicy/                                用户提示词替换及运行规则缓存
│   │   ├── provider/                                    执行目标、路由计划、模型资格与动态设置
│   │   │   ├── capture/                                 从已选目标冻结计费、价格与关联身份
│   │   │   ├── catalogue/                               模型目录、可用性与市场展示
│   │   │   ├── chat/                                    Chat 原生与转换请求执行
│   │   │   ├── compat/                                  跨协议复用的请求兼容规则
│   │   │   ├── credentials/                             请求内令牌获取、失败恢复及共享身份封锁
│   │   │   ├── generatecontent/                         Gemini 与 Antigravity 请求准备和协议执行适配
│   │   │   ├── grok/                                    Grok 出站约束、媒体资格与计量规则
│   │   │   ├── health/                                  请求健康证据与代理断流反馈
│   │   │   ├── images/                                  网关与创作台共享的生图 IR 适配、上游执行、健康与诊断
│   │   │   ├── messages/                                Anthropic Messages、计数和兼容协议执行适配
│   │   │   ├── modelidentity/                           平台模型别名、推理身份和定价身份
│   │   │   ├── modelinput/                              根据最终路由处理模型属性、推理与签名
│   │   │   ├── qoder/                                   Qoder 会话、请求与错误协作
│   │   │   ├── requestdebug/                            请求调试追踪和文件句柄管理
│   │   │   ├── responses/                               Responses 原生、转换、透传与 Grok 专用执行适配
│   │   │   ├── search/                                  独立搜索出站执行与运行设置
│   │   │   ├── selection/                               通用与兼容平台选号、绑定目标及诊断数据
│   │   │   └── transport/                               请求级出站策略与平台 HTTP 传输组合
│   │   ├── realtime/                                    语音连接准入、租约与音频时长观测
│   │   │   └── httpapi/                                 握手、音频帧中继与断开交接
│   │   ├── requeststate/                                请求及尝试副本、路由提示、工具恢复与凭据预算
│   │   ├── searchtools/                                 工具识别、启用规则、搜索模拟与合成输出
│   │   │   └── httpapi/                                 独立 Web 和 X 搜索的 HTTP 入口
│   │   ├── session/                                     会话摘要、隔离、归属与续接状态
│   │   ├── systemone/                                   SystemOne 决策请求的提供商尝试与完成判断
│   │   │   └── httpapi/                                 决策请求、Jev 交换与终态交付
│   │   ├── telemetry/                                   完成观测、诊断与缺失用量采样
│   │   ├── tierpolicy/                                  Fast/Ultrafast 服务档位准入与分组/Key 策略解析
│   │   ├── tokenestimate/                               本地 token 数估算
│   │   ├── video/                                       任务归属、状态、下载与延迟结算
│   │   └── ws/                                          Responses WS 会话、恢复与在线参数
│   │       └── httpapi/                                 WS 升级、逐轮执行与 HTTP 转换
│   ├── idempotency/                                     面板命令认领、重放、冲突与租约清理
│   ├── mcp/                                             MCP 确认、文件及操作调用类型
│   ├── identity/                                        用户、登录身份、会话、强认证和绑定
│   │   ├── authconfig/                                  登录配置值、地址、钉钉配置与微信模式/Scope 规则
│   │   ├── contact/                                     邮箱规范化等联系方式纯规则
│   │   └── httpapi/authctx/                             已认证用户、会话和角色的 HTTP 上下文
│   ├── infra/                                           数据库、网络、日志等技术实现；分类目录
│   │   ├── crypto/                                      AES 加解密
│   │   ├── httpclient/                                  共享连接池、DNS、响应上限、流缓冲与请求工具
│   │   │   ├── proxy/                                   代理地址解析、拨号与池隔离键
│   │   │   └── tlsfingerprint/                          TLS ClientHello、ALPN、指纹拨号与缓存键
│   │   ├── postgres/                                    SQL 连接、事务上下文、迁移及底层查询工具
│   │   ├── redis/                                       Redis 客户端、固定窗口、leader 锁和耗时观测
│   │   │   └── taskqueue/                               异步任务队列的 Lua 入队、租约续期、超时恢复与任务锁
│   │   ├── telemetry/                                   请求关联上下文
│   │   │   ├── logevent/                                技术日志事件值
│   │   │   ├── logging/                                 日志后端、slog 适配与文件管理
│   │   │   └── timing/                                  耗时采集、HTTP trace 与 Server-Timing
│   │   └── timingwheel/                                 可停止的定时任务轮
│   ├── moderation/                                      内容审核、风险处置和留存规则
│   │   └── contract/                                    审核媒体请求与无留存的共享值
│   ├── notification/                                    通知事件、模板、退订和邮件投递
│   │   ├── contract/                                    配额、风险、报告占位符与 SMTP 配置值
│   │   └── smtp/                                        邮件报文、SMTP/TLS 连接与发送确认
│   ├── ops/                                             运行观测、告警、报告和系统维护
│   │   └── maintenance/                                 系统更新、回退、操作互斥与生命周期
│   ├── payment/                                         外部支付订单、渠道、履约与退款
│   ├── pkg/                                             无业务归属的通用工具；分类目录
│   │   ├── apperror/                                    应用错误类别、reason 与安全元数据
│   │   ├── ipmatch/                                     IP 与 CIDR 匹配
│   │   ├── locale/                                      共用语言目录、内容版本和用户错误文案
│   │   ├── logredact/                                   凭据、地址和日志的脱敏与截断
│   │   ├── oauthpkce/                                   OAuth PKCE 生成
│   │   ├── pagination/                                  分页值与切片分页计算
│   │   ├── querycache/                                  查询缓存、过期控制和返回值副本
│   │   ├── requestcontext/                              请求断连隔离和服务端主动终止信号
│   │   └── timezone/                                    Calendar 日期对象和时间文本解析
│   ├── promotion/                                       邀请、优惠码、返利和转入余额
│   ├── protocol/                                        协议 ID、报文与纯转换
│   │   ├── anthropic/                                   Messages 报文、beta、签名和用量事件
│   │   ├── codec/                                       单协议 IR 编解码器；分类目录
│   │   │   ├── chat/                                    OpenAI Chat Completions 请求、响应与流编解码
│   │   │   ├── generatecontent/                         Google Gemini GenerateContent 请求、响应与流编解码
│   │   │   ├── images/                                  Images 生成、编辑、Grok JSON 方言与托管图片工具编解码
│   │   │   ├── messages/                                Anthropic Messages 请求、响应与流编解码
│   │   │   ├── qoderchat/                               Qoder 上游请求编码与包裹式 SSE 流解码
│   │   │   ├── responses/                               OpenAI Responses 请求、响应、图片工具、搜索与压缩编解码
│   │   │   └── search/                                  Alpha Search 命令、设置与引用结果的客户端编解码
│   │   ├── convert/                                     跨协议转换引擎、连续性信封、工具降级与原生重放
│   │   ├── gemini/                                      Gemini/Code Assist 报文、图片及签名处理
│   │   ├── google/                                      Google 错误、OAuth、服务账号和共享报文
│   │   ├── grok/                                        Grok token 估算的协议常量
│   │   ├── ir/                                          协议转换的中间表示、流事件、丢失记录与语义摘要
│   │   ├── openai/                                      Responses、Chat、媒体、WS、Codex 与用量报文
│   │   ├── qoder/                                       Qoder 归一化请求载荷、会话控制与能力拒绝错误
│   │   ├── sse/                                         SSE 帧、增量读取器与写出函数
│   │   ├── systemone/                                   SystemOne 请求、答案与用量的纯校验
│   │   ├── testkit/                                     协议语料、黄金快照、语法与请求校验器及客户端模拟器
│   │   │   ├── cmd/corpus/                              录制语料清洗入库与合规检查命令
│   │   │   └── mockupstream/                            脚本化假上游、录制回放与代理捕获处理器
│   │   └── wirejson/                                    保持报文结构的 JSON 读取与修改
│   ├── modelcatalog/                                    models.dev 目录、内嵌官方补充、供应商身份索引、目录查表和属性合并
│   ├── routing/                                         分组、价格配置、模型目录和请求路线
│   │   ├── accessview/                                  分组访问、能力、模型和调度配置的只读视图
│   │   ├── capability/                                  平台、提供商、协议准入与单步转换纯规则
│   │   └── modelmap/                                    模型匹配和映射动作
│   ├── scheduler/                                       候选筛选、评分、粘性、并发租约和快照
│   │   ├── policy/                                      评分、覆盖参数、RPM、串行队列与诊断值
│   │   └── rediscache/codec/                            完整提供商与无凭据候选快照的存储编码
│   ├── search/                                          外部搜索配置、供应商选择与额度
│   │   └── contract/                                    搜索供应商配置、请求和结果值
│   ├── server/                                          HTTP server、公共路由和入口中间件
│   │   ├── adminapi/                                    管理操作描述、请求 schema 和路由覆盖检查
│   │   ├── clientip/                                    可信代理链中的客户端 IP 提取
│   │   │   └── policy/                                  转发 IP Header 的纯校验规则
│   │   ├── httpconfig/                                  CORS、CSP 和服务器 HTTP 配置值
│   │   ├── httpx/                                       HTTP 输入、响应、错误、ETag 和正文限制工具
│   │   ├── middleware/                                  Recovery、日志、限流、CORS、CSP 和请求元数据
│   │   └── runtimeconfig/                               面板限流与转发 IP 策略的运行配置缓存
│   ├── settings/                                        运行时设置存取、更新通知和管理组合
│   │   ├── composite/                                   领域设置读取、准备、原子持久化和提交后应用
│   │   └── preaggregation/                              Usage/Ops 预聚合设置与运行控制
│   ├── setup/                                           CLI、Web 和自动首次初始化
│   ├── site/                                            站点展示、公告、菜单和页面权限
│   │   ├── content/                                     导航与协议的纯内容类型及解析
│   │   └── filesystem/                                  站点 Markdown 和图片的路径及读取限制
│   ├── team/                                            团队、成员、邀请和归属转移
│   ├── testutil/                                        跨模块测试的通用设施
│   │   ├── assertion/                                   测试断言类型工具
│   │   ├── postgrescontainer/                           真实 PostgreSQL 测试容器
│   │   ├── rediscontainer/                              Redis 测试容器、命名空间与套件
│   │   └── sqlite/                                      SQLite Ent 测试客户端
│   ├── upstream/                                        供应商调用接口和各平台实现
│   │   ├── anthropic/                                   Anthropic 认证交换、指纹、请求与流处理
│   │   │   └── oauth/                                   Anthropic OAuth 参数和纯辅助规则
│   │   ├── antigravity/                                 Antigravity 专用封装、转换、恢复和配额
│   │   ├── bedrock/                                     AWS 签名、模型区域路由及事件流
│   │   ├── deepseek/                                    DeepSeek 模型与用量查询
│   │   ├── gemini/                                      Gemini 请求、响应与凭据交换
│   │   │   └── codeassist/                              Code Assist OAuth、项目激活、模型和资源访问
│   │   ├── grok/                                        Grok/xAI 认证、聊天、媒体、搜索和配额
│   │   ├── internal/                                    仅供 upstream 子包复用的实现；分类目录
│   │   │   ├── googleauth/                              Google Service Account 认证
│   │   │   ├── responsebody/                            上游响应体有界读取与错误体脱敏截断
│   │   │   └── usageclient/                             供应商用量查询的共享 HTTP 客户端
│   │   ├── jev/                                         Jev SystemOne 单次上游请求
│   │   ├── kimi/                                        Kimi 模型、用量及错误识别
│   │   ├── minimax/                                     MiniMax 模型及 M Plan 用量查询
│   │   ├── ollama/                                      Ollama Cloud 会话用量与兼容请求
│   │   ├── opencode/                                    OpenCode 认证、会话头和 Go 用量查询
│   │   ├── openai/                                      OpenAI/Codex 认证、请求、媒体与连接资源
│   │   │   └── ws/                                      Responses 握手、连接池与参数更新
│   │   │       └── relay/                               WebSocket 双向帧转发与指标
│   │   ├── qoder/                                       Qoder 站点、签名、模型、会话与 SSE
│   │   │   └── localauth/                               Qoder 本机授权文件解析（`qoder_localauth` 构建标签隔离）
│   │   ├── usagecontract/                               供应商用量查询的请求格式
│   │   ├── usageprovider/                               Sub2API、New API、Zivv 等用量适配
│   │   ├── usageview/                                   用量、额度、订阅档位和归一化校验
│   │   ├── vertex/                                      Vertex 服务账号与区域请求
│   │   └── zhipu/                                       智谱模型及用量查询
│   ├── usage/                                           用量记录、统计、仪表盘、聚合、清理与导出
│   │   ├── httpapi/
│   │   │   ├── admin/                                   管理员用量、仪表盘、快照与查询缓存
│   │   │   └── ports/                                   用量 HTTP 层的调用方读取接口
│   │   └── postgres/query/                              用户活动、Key 最近 IP 与团队统计的事务内查询
│   └── web/                                             嵌入前端、静态覆盖与 SPA 交付
├── ent/                                                 Ent 生成模型与客户端；仅手写 schema 展开
│   └── schema/                                          持久实体定义与代码生成源
│       └── mixins/                                      实体共用字段定义
├── migrations/                                          前向 SQL 迁移、嵌入和迁移测试
├── tests/integration/                                   跨模块与真实容器集成测试套件（含 plugins/testdata/installation 测试宿主）
└── scripts/                                             构建、检查和测试工具
```

树中折叠的标准适配子包与集成测试套件约定如下（各模块仅创建实际需要的子包）：

| 约定路径 | 职责范围 |
| --- | --- |
| `<module>/httpapi`、`httpapi/dto` | HTTP 路由挂载、鉴权接入、请求/响应 DTO 及脱敏映射（含专有子包时已在树中展开） |
| `<module>/postgres` | PostgreSQL 持久化、Ent/SQL 查询与共享连接事务适配 |
| `<module>/rediscache` | Redis 缓存、原子计数、确认状态或会话存储适配 |
| `<module>/provider` | 外部服务与技术能力适配（如上游凭据与健康、模型目录同步、支付机构、归档存储、bStats 上报、插件子进程与 gRPC 宿主、受根目录约束的本地导出文件） |
| `<module>/testkit` | 模块级测试替身、内存桩与夹具（`protocol/testkit` 因含独立子包已在树中展开） |
| `tests/integration/<suite>` | 跨模块与进程级集成测试，按主题拆分为 `apikey`、`billing`、`catalogue`、`identity`、`identityhttp`、`maintenance`、`mcp`、`migrations`、`payment`、`plugins`、`pricing_contract`、`promotion`、`provider`、`routing`、`settings`、`subscriptions`、`team` |

<a id="module_adapters"></a>
## 模块内部约定

业务根包定义用例、状态与所需接口；`httpapi`、`postgres`、`rediscache`、`provider` 分别承担协议、持久化、运行态与外部能力适配，测试替身归入 `testkit`。业务规则始终留在所属模块核心包内，不散落到适配层。

`app` 注入生产实例、模块配置与跨模块接口实现，并统一登记资源启停；业务模块通过接口接收外部能力，依赖方向始终指向 `app` 之外。

跨模块资金事务由各存储子包共用同一数据库连接完成，HTTP 层仅通过用例读写数据。`billing/pricing`、`routing/capability`、`scheduler/policy` 等纯规则子包可被多个模块直接引用，保证同一规则只写一份。

<a id="static_dependencies"></a>
## 静态依赖

实线箭头表示生产代码的 Go import（从导入方指向被依赖方）。下图选取代表性包展示分层关系，`tools/architecture/` 按来源角色、核心依赖方向和共享契约检查导入。具体登记与验证方式见[依赖规则](../operations/development_workflow.md#backend_dependency_rules)。

```mermaid
flowchart TB
    cmd["cmd/server"] --> app["app"]
    app --> server["server"]
    app --> http["provider/httpapi"]
    app --> store["provider/postgres"]
    app --> core["provider"]
    http --> core
    http --> httpx["server/httpx"]
    store --> core
    store --> pg["infra/postgres"]
    core --> billing["billing"]
    billing --> price["billing/pricing"]
    core --> policy["routing/capability"]
    core --> values["protocol 协议包"]
    app --> adapter["gateway/provider"]
    adapter --> up["upstream/openai"]
    up --> conv["protocol/convert"]
    up --> net["infra/httpclient"]
    conv --> values
    net --> util["pkg 工具"]
```

- `provider` 核心可依赖 `billing`，反向依赖须独立判断。`routing` 核心可以复用 `billing/pricing` 和 `scheduler/policy` 共享契约。`routing/httpapi` 可直接导入 `billing` 根包，这一权限不会传给 `routing` 核心。
- 图片协议依赖：网关读取 GenerateContent 路由提示，网关与上游适配器直接使用 Images 报文及事件解码器。纯协议包从 `wirejson` 借用未转义片段，网络读取、下载、图片容器校验与凭据留在传输层。见[图像转换](protocol_conversion.md#image_conversion)。
- 纯协议边界：`protocol` 只处理协议值与报文转换；提供商资格、配置读取和资金操作归对应业务模块，供应商共享的 Google 认证与用量客户端放在 `upstream/internal`。

<a id="gateway_collaboration"></a>
## 网关协作

`app` 把各业务的 HTTP 处理方法绑定到集中路由。同一业务的请求适配位于自己的 `httpapi` 子包，核心只接收业务值和所需依赖。向量与独立 Alpha 搜索共享 `inference` 尝试生命周期，保留各自的分组、同号重试和计量规则。SystemOne 独立处理重试持槽和逐次核资。普通语音、实时会话与媒体生成分别拥有资源和完成判据。

[全协议执行边界](../decisions/gateway_execution.md)区分业务操作、客户端协议和实际目标。HTTP 文本由 `gateway/conversation` 编排。恢复策略位于 `gateway/failover`，提供商选择与准入、结果快照及协议输出由 `gateway/conversation/httpapi` 绑定。模型列表和 Gemini 模型详情只查本地目录，不派发上游请求，生成请求共用文本选号。媒体与 WS 自主管理生命周期。

多个入口共享的单次调用放在 `gateway/httpapi/exchange`。单一业务独占的 Jev、DeepSeek 工具交换随处理器放置。请求构造器和协议执行器可以使用公共响应写入能力，路由与中间件不反向导入执行器。执行存储在 `app` 按消费方接线，目录、调度与转发分别声明所需读写能力。

以下三张图使用虚线箭头表示运行时调用或能力委托。跨模块能力由 `app` 注入或通过适配器桥接，业务根包之间未必存在直接 Go import。

```mermaid
flowchart LR
    app["app.bindGatewayEndpoints"] --> routes["gateway/httpapi 集中路由"]
    routes -. "认证" .-> key["apikey / identity / team"]
    routes -. "处理函数" .-> handler["各业务的 httpapi"]
    handler --> gateway["业务核心"]
    handler --> shared["公共 HTTP 读写、错误与观测"]
    gateway -. "准入" .-> billing["billing"]
    gateway -. "路线与模型" .-> routing["routing"]
    gateway -. "选择与租约" .-> scheduler["scheduler"]
    gateway -. "审核裁决" .-> moderation["moderation"]
    gateway -. "工具模拟" .-> search["search"]
    gateway -. "已选目标" .-> exchange["协议交换适配"]
    exchange --> shared
    exchange --> adapter["gateway/provider 及目标协议包"]
    adapter -. "凭据与健康" .-> provider["provider"]
    adapter -. "代理与 TLS 策略" .-> egress["egress"]
    adapter -. "供应商交换" .-> upstream["upstream"]
    gateway -. "冻结收据" .-> completion["gateway/completion"]
    completion --> billing
    completion -. "完成记录" .-> usage["usage"]
```

HTTP 层负责客户端输出，`gateway` 负责提供商循环与完成资格，`upstream` 负责单次供应商调用。完成器入队前拷贝提供商、Key、付款主体和用量快照，后台任务只读副本而将 Gin Context 留在请求内；流控与结算边界见[请求生命周期](gateway_request_lifecycle.md)。

<a id="funding_collaboration"></a>
## 资金与任务协作

```mermaid
flowchart TB
    payment["payment"] -. "发放或回收权益" .-> billing["billing · 资金命令"]
    payment -. "返利与促销" .-> promotion["promotion"]
    promotion -. "转入余额或发放权益" .-> billing
    creative["creative"] -. "预占、捕获、释放" .-> billing
    creative -. "生成能力" .-> execution["网关执行适配与 upstream"]
    billing -. "同连接写入" .-> tx["事务参与者"]
    tx -. "任务状态" .-> taskstore["creative 存储"]
    tx -. "归属与额度" .-> owners["主体与额度数据"]
    payment -. "已确定的业务事件" .-> notification["notification"]
```

资金命令与任务状态在同一事务连接内原子更新；外部支付或供应商调用按各自状态机确认，通知与用量日志仅作旁证。

已确认生成成功的任务在交付或结算恢复时直接复用已有结果（模型只调用一次）；退款外部调用位于短事务之间，见[支付与权益](../domains/payments_and_entitlements.md)和[创作台](../domains/creative_studio.md)。

<a id="management_collaboration"></a>
## 管理与后台协作

- 插件宿主边界：`plugin` 核心协调索引缓存、串行安装与版本回滚（仅引用 SDK 契约），`plugin/postgres` 存版本快照，`plugin/provider` 管 HTTPS 验签与子进程。运行时为单实例组件（不经 Redis），由 `app` 异步恢复和停止，见[插件系统](plugin_system.md)。

```mermaid
flowchart TB
    admin["settings/httpapi"] -. "综合更新" .-> composite["settings/composite"]
    composite -. "准备与应用" .-> participants["领域设置参与者"]
    composite -. "原子批量持久化" .-> settings["settings.Store"]
    site["site · 公开设置与页面"] -. "公开字段" .-> settings
    web["web · SPA 与 HTML 注入"] -. "公开数据" .-> site
    business["identity / team / billing / payment"] -. "事件与收件人" .-> notify["notification"]
    ops["ops · 告警与报告"] -. "通知内容" .-> notify
    notify -. "发送与确认" .-> smtp["SMTP"]
    usage["usage 聚合"] -. "预聚合控制" .-> pre["settings/preaggregation"]
    ops -. "预聚合控制" .-> pre
```

`app/lifecycle` 编排后台启停：`audit` 记录操作审计，`idempotency` 协调写命令，`backup` 与 `ops/maintenance` 管理备份恢复及系统更新。关闭顺序见[系统架构](system_architecture.md#startup_and_shutdown)，提交后应用失败与邮件不确定结果见各专题。

<a id="module_topics"></a>
## 模块专题导航

| 模块 | 详细说明 |
| --- | --- |
| app、config、server、setup、web | [系统架构](system_architecture.md)、[配置](../interfaces/configuration.md)、[HTTP 接口](../interfaces/http_api.md)、[部署](../operations/deployment_and_migrations.md) |
| identity、team | [身份与租户](../domains/identity_and_tenancy.md) |
| apikey | [身份与租户](../domains/identity_and_tenancy.md)、[API Key 复合选组与模型重定向](../domains/api_key_routing.md) |
| routing | [路由与结算](../domains/routing_and_billing.md)、[模型目录](../interfaces/model_catalog_and_marketplace.md)、[协议能力](../interfaces/protocol_capabilities.md) |
| provider | [提供商能力矩阵](../interfaces/upstream_provider_matrix.md)、[提供商维护](../operations/provider_maintenance.md)、[上游用量](../interfaces/upstream_usage.md) |
| scheduler | [提供商调度与缓存](provider_scheduling_and_cache.md) |
| gateway | [请求生命周期](gateway_request_lifecycle.md)、[网关策略](../domains/gateway_policy_controls.md)、[错误策略](../interfaces/gateway_error_policy.md) |
| protocol、upstream | [协议转换与中间表示](protocol_conversion.md)、[协议能力](../interfaces/protocol_capabilities.md)、[接口目录中的平台专题](../interfaces/index.md) |
| egress | [传输安全](../operations/upstream_transport_security.md) |
| billing | [路由与结算](../domains/routing_and_billing.md)、[支付与权益](../domains/payments_and_entitlements.md) |
| payment、promotion | [支付与权益](../domains/payments_and_entitlements.md)、[推广与返利](../domains/promotions_and_affiliates.md) |
| creative | [创作台](../domains/creative_studio.md) |
| moderation | [内容审核](../domains/content_moderation.md) |
| search、notification | [搜索编排](../domains/search_orchestration.md)、[通知投递](../domains/notification_delivery.md) |
| requestlog | [请求 ID 与请求查询](../operations/request_lookup.md) |
| usage、audit、ops | [数据生命周期](../operations/observability_and_data_lifecycle.md)、[监控告警](../operations/ops_monitoring_and_alerting.md)、[预聚合](../operations/pre_aggregation.md) |
| backup | [备份与恢复](../operations/deployment_and_migrations.md#maintenance_execution) |
| bstats | [bStats 安装统计](../interfaces/configuration.md#bstats_reporting)、[生命周期](system_architecture.md#startup_and_shutdown) |
| settings、site | [配置](../interfaces/configuration.md)、[HTTP 与页面权限](../interfaces/http_api.md) |
| idempotency | [面板命令幂等](../interfaces/http_api.md#write_idempotency) |
| infra、pkg、testutil、cmd、ent、migrations、tests、scripts | [系统架构](system_architecture.md)、[开发验证](../operations/development_workflow.md)、[部署迁移](../operations/deployment_and_migrations.md) |

MCP 管理通过 `server/adminapi` 共享操作目录并在既有 HTTP 管理链上执行；专用凭据与 OAuth 应用授权归 `identity`（协议适配与 CIMD 读取在 `identity/provider`），临时确认与文件归 `mcp`，详见 [MCP 管理接口](../interfaces/mcp_management.md)。
