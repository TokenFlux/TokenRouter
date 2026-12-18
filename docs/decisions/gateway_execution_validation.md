# 全协议网关重构验收记录

验收日期为 2026-12-18。基线是 `4b9095848`，首轮执行代码版本为 `7e38beedf`。本记录区分本地行为回放、真实 PostgreSQL 与 Redis 集成、模拟供应商交换和待授权的真实上游请求。设计、旧包去向及裁决见[全协议网关的执行边界](gateway_execution.md)。

## 覆盖口径

[全协议执行矩阵](../../backend/internal/app/testdata/golden/execution_matrix.tsv)记录 26 个客户端协议、1 个上游专用协议、10 类辅助操作。矩阵将每个候选的启用协议收窄为一个目标，分别尝试自动转换和仅原生模式。协议级可达性还会受到分组、模型、账号、会话和媒体约束的限制。

同一协议按平台、认证方式、OAuth 身份、来源、操作及目标分别计数。Gemini 对话、生图和编辑分开统计。Qoder 只有上游专用入口。首轮统计来自能力枚举。复审后，每个可达组合都对应一个独立的本地执行子测试。

| 平台 | 原生 | 单步转换 |
| --- | ---: | ---: |
| Anthropic | 5 | 15 |
| OpenAI | 20 | 34 |
| Gemini | 9 | 15 |
| Antigravity | 3 | 3 |
| Grok | 22 | 24 |
| Qoder | 0 | 4 |
| Kimi | 3 | 9 |
| 智谱 | 2 | 6 |
| DeepSeek | 9 | 9 |
| MiniMax | 3 | 9 |
| Jev | 1 | 0 |
| OpenCode | 7 | 12 |
| 合计 | 84 | 140 |

[原文本路线](../../backend/internal/app/testdata/golden/routes.txt)、[图片路线](../../backend/internal/app/testdata/golden/image_routes.txt)及已有逐行覆盖报告均保持原样。矩阵末段只列可达的单目标组合，未列组合应拒绝。原生与转换按协议对统计，实际报文是否透传还取决于请求形态和认证策略，详见原路线中的 `cursor_chat_responses_input` 等分支。

能力矩阵对应的场景名和辅助操作归属由[架构测试](../../tools/architecture/execution_matrix_test.go)检查。静态检查用于发现缺失入口和测试，实际行为通过下列用例核对。

## 复审后的执行验证

以 `f18e48e61` 为修复前版本，复审代码截止于 `220bce64d`。保留原始 TSV 和其他黄金文件，在 [TestGatewayExecutionMatrix](../../backend/internal/app/execution_matrix_scenario_test.go) 枚举每条合法路线时立即执行该组合。选定单个目标协议，并按平台、提供商类型和认证模式构造合成凭据。

| 本地场景 | 数量 | 验证边界 |
| --- | ---: | --- |
| 对话与多模态 | 136 | HTTP 请求到脚本上游，核对单次派发、协议、客户端 SSE 语法、返回标记和用量。Agent Identity 使用临时签名密钥及预绑定任务 |
| 图片生成及编辑 | 40 | 检查目标路径、提示词、图片返回和成图记录，覆盖原生、跨协议和托管图片工具 |
| 其他 HTTP 操作 | 35 | 覆盖视频提交、语音及资源、专项工具、搜索、压缩、向量和决策，核对路由、认证、响应和是否记用量 |
| 会话 | 13 | 10 条 Responses WS 原生与 HTTP 桥接、2 条 Grok Realtime 文字会话及 1 条 Live 创建。Live 使用模拟租约、存储、证明及观察者交接 |
| 合计 | 224 | 使用本地服务器及内存记录器。每条路线至少一个正向场景，异常与持久化测试另列 |

[反例检查](../../tools/check_gateway_mutations.py)分别验证七种错误会使指定用例失败。各用例先跑原实现，再在独立的临时编译覆盖文件中引入错误。未改动生产工作区文件、路由快照或对外配置。

| 模拟缺陷 | 负责检出的测试 |
| --- | --- |
| 视频生成入口为空、Chat 被错派至其他目标 | `TestGatewayExecutionMatrix` 的 Grok 视频生成及 Kimi Chat 转 Messages 子测试 |
| 跳过提供商分组归属检查 | `TestVideoOwnerCannotMigrate` |
| 下载前未保存完成收据 | `TestVideoCompletedBeforeDownloadFailure` |
| 已认领视频仍按普通溢出策略丢弃 | `TestClaimedVideoSurvivesQueueOverflow` |
| 取消签名修复预算 | `TestSignatureRepairBudgetAcrossAttempts` |
| 用正数判定是否上报用量 | `TestConvertedReportedZero` |

`TestNativeCompletionRuntimeOneFinancialEffect/video` 在真实 Redis 与 PostgreSQL 中验证认领与资金去重。夹具保存 12 秒的创建快照，实际完成为 9 秒，按 720p 每秒 0.14 美元计费。模拟扣款确认丢失，释放认领后以另一请求再次结算。余额由 10 降至 8.74，Key 额度累计 1.26，保留一条 9 秒用量记录。

矩阵的内存账本仅检查本地用量与完成资格，未逐条对照真实供应商账单。进程在认领后突然崩溃仍受 Redis 认领有效期约束。关闭、队列拒绝、任务执行失败和进程崩溃是不同的恢复边界。

### 复审回归结果

| 检查 | 结果 |
| --- | --- |
| `make verify` | 通过。Go Lint 零问题，单元、数据库集成、前端 4,010 项、SDK、嵌入构建与安装脚本通过 |
| `make fmt-check`、`make fmt-go-check BASE=f18e48e61`、`git diff --check f18e48e61`、`make check-docs` | 通过，变更范围中有 97 个手写 Go 文件 |
| `go -C backend test ./internal/protocol/...` 和应用协议实验室 | 通过，包含能力枚举、真实入口到本地上游的 224 个子测试及原有转换场景 |
| `TOKENROUTER_CLIENTLAB_MODE=scripted make test-clientlab` | 通过。CLI 连接本地网关与脚本上游，未配置真实上游模式 |
| `python3 tools/check_gateway_mutations.py` | 七组对照通过。每个基线用例通过，临时改坏代码后目标测试按预期失败 |
| 定向 `go test -race` 与 `-race -tags=integration` | 路线矩阵、签名预算、用量状态与快照、WS 轮次及转发、完成提交、视频归属与认领、资金重放通过 |
| Wire 和发布目标 | Wire 两次生成无差异，`wireinject` 编译通过。Linux、macOS 的 amd64 和 arm64 以及 Windows amd64 嵌入版本均编译通过，运行测试限本机 macOS arm64 |

### 复审性能复测

在同一台机器以 `GOMAXPROCS=4` 交替运行两个版本的 `BenchmarkMessagesFirstContent`。与集成测试同时运行的 10 轮结果中，每项 650 ms，首正文中位耗时为 34.09 → 36.06 µs。此时基线的单轮首正文耗时在 27.85 至 47.95 µs 之间波动。

待其他检查结束后，使用固定工作量 `-test.benchtime=20000x` 独立运行 12 轮。以下为各版本中位数，未复现并行检查期间的耗时增长。本轮只复测受用量采集影响的 Messages 转换读取器。文末的首轮性能对照另有基线与测试范围。

| 指标 | 修复前 | 复审后 |
| --- | ---: | ---: |
| SSE 首正文 | 20.83 µs | 19.98 µs |
| 同一夹具全轮 | 36.86 µs | 35.76 µs |
| 分配次数 | 447 | 445 |
| 分配字节 | 71,790.5 B | 71,677 B |

## 风险与证据

| 边界 | 核对内容 | 代表用例 |
| --- | --- | --- |
| 选路 | 同号沿用查价的目标，新尝试重读能力，Cursor 不经多次转换 | `TestTextPlanIsPrivate`、`TestTextIngressUsesBoundTargetOnce` |
| 透传与取消 | 原生直通无转换记录、连接租约丢失、等待同号重试时取消 | `TestRecordPersistsProtocolConversionAndLeavesPassthroughNil`、`TestPassthroughLifecycle_LeaseLossSendsRetryClose`、`TestStandaloneAttemptCanceledDuringWait` |
| Messages | 正常签名拒绝、完整 JSON 后读错、截断和无关错误，验证派发次数及关闭 | `TestAsConverted_SignatureRetryAndOrderInvariants`、`TestForwardConvertedAnthropic_OrderCacheTTLSigRetryAndCarrierDispatch` |
| 原生和转换输出 | SSE 终态、未提交错误、断流收尾、断连后保留用量 | `TestNativeMessagesSSEUsesProtocolReader`、`TestReadConverted_DisconnectDrainUsageValidationAndOAuthToolRestore` |
| 图片与创作台 | 预览去重、部分成图、模式转换、交付失败后不重提 | `TestProtocolLabImageRetryBoundary`、`TestRunnerCapsUnrequestedServiceTierAndStopsAfterPost200GIFDownloadFailure` |
| 视频 | 旧缓存归属、复合绑定删除、不同用户或 Key、12 路并发认领、失败释放与跨实例重读 | `TestVideoTasksRedisOwnershipAndCompletion` |
| 语音与工具 | 四次 Voice 选择上限、收到音频才计费、上传限制、有效页数与时长 | `TestVoiceRetryUsesOriginalFourAttemptBudget`、`TestGrokRealtimeBillingResultRequiresObservedAudio`、`TestUploadFor`、`TestToolExecutorExecute` |
| 专项请求 | 无效决策用量免扣、向量输出后停切号、计数不提交生成费用 | `TestSystemOneMissingUsageRetainsSuccessfulRequest`、`TestEmbeddingsOutputClosesRetryWindow`、`TestCountTokensAttemptBoundaries` |
| 会话 | 跨轮设置、预热和续接、旁路取消、连接池关闭 | `TestWSRuntimeAcrossTurns`、`TestSidebandCancelledAfterClaimReleasesWithoutTarget`、`TestWSPoolRepeatedStartAndClose` |
| 释放与结算 | 等待取消、异常释放、缓存分桶、重复提交仅一次资金变更 | `TestStandaloneAttemptPanicReleasesOnce`、`TestUnifiedNativeUsageSurvivesCaptureAndRecord`、`TestNativeCompletionRuntimeOneFinancialEffect` |
| 内部调用 | 分组映射、指定协议、探针与网关的采样和模型属性 | `TestProbeSelectUsesEntryRoute`、`TestQoderAttributeRoutesAcrossPreviewProbeAndGateway` |

### 计量与去重

按矩阵的操作列关联下表。用户资金事务按计费键和 API Key 联合去重，本地诊断 ID 保留在用量日志中。兼容读取规则见[请求标识](../operations/request_lookup.md#billing_identity)，事务和价格精度见[用量结算](../domains/routing_and_billing.md#usage_settlement)。

| 操作 | 用量证据与完成条件 | 计费身份 |
| --- | --- | --- |
| 对话、向量、压缩、决策及单独工具 | 原生用量桶、工具调用次数或有效计价单位。决策无有效用量时仍交付结果 | 请求快照中的计费键。已带 `web_search:` 的操作保留原键 |
| 公开图片与图片工具 | 终态成图、尺寸、帧数或模型价卡指定的用量。交付失败保留已生成结果 | 本次请求的计费键 |
| 视频生成、编辑、扩展及查询下载 | 创建时只保存证据。完成态存在有效地址后依据任务时长和分辨率结算 | `grok-video:` 加稳定任务标识，检查 `TestVideoSettlementIdentity` |
| 语音与实时语音 | 合成字符数、识别时长或已观测音频活动的会话时长 | Grok 分别使用 `grok_audio:`、`grok_realtime:`。DeepSeek 走工具请求计费键 |
| Responses WS | 每轮的实际上游用量，跳过本地预热 | 有轮次请求 ID 时由该 ID 覆盖连接级身份 |
| 计数、模型及用量查询、声音管理、Live 与旁路 | 按相应入口规则预检或校验权限，不产生生成费用 | 无生成扣费 |
| 创作台、提供商测试和探针 | 创作台按保存的任务结果恢复，测试和探针按上游尝试单独记录系统成本 | [创作台资金动作](../domains/creative_studio.md#creative_task_lifecycle)按任务区分预占、捕获、释放和记录。系统请求保留独立 ID |

### 跨版本读取与回退

仓内 Redis 集成用例覆盖手动注入旧格式归属和服务重建。另用 Go 测试覆盖文件分别在基线 `gateway/media` 和当前 `gateway/video` 上编译独立测试程序。两个程序只通过同一个临时 Redis 8.4 交换数据。基线写入、新版读取、基线重读及反向流程共六步均通过。

| 状态 | 写入方 | 另一版本 | 写入方再次访问 |
| --- | --- | --- | --- |
| 视频 | 保存创建信息和分组归属 | 原映射移除后恢复提供商，拒绝其他用户或 Key，复用时长、分辨率、计费型号和原任务键 | 第二次认领失败，避免重复结算 |
| Responses | 创建会话占用窗口 | 同一持有者续租，拒绝其他持有者删除 | 原持有者可删除 |
| Live | 保存通话、租约和模型映射 | 读取原身份并认领旁路控制权 | 按持有者释放并关闭 |

该验证覆盖 Redis 数据和控制权。未执行生产部署回滚或跨版本迁移已建立的网络连接。

<a id="performance"></a>
## 性能对照

Apple M5 Pro，macOS arm64，Go 1.27.5，`GOMAXPROCS=4`。从基线提交导出源码，在同一台机器上单独构建测试二进制。每轮交替新旧顺序，表中为各版本独立中位数。输入始终固定，服务端及客户端均在本机，延迟不含真实供应商网络和生成时间。

性能采样截止于 `c6f8373be`。随后 `7e38beedf` 将视频创建、完成和记账的去重键生成合并到完成器。下列下载基准止于二进制写出，不含该结算步骤。最终版本另行执行视频认领竞态、跨版本读取和工程检查。

首轮全量检查并行时图片 JSON 准入耗时波动约 26%。为隔离负载，以下微基准按 8 轮、每项 650 ms 重测。首个正文时间从初始化内存输出端起算，忽略 SSE 前导帧。2 MiB 指请求场景，实际字节数由基准夹具构造。

| 场景 | 基线 | 重构后 | 变化 |
| --- | ---: | ---: | ---: |
| 解析小请求 | 1.033 µs | 1.039 µs | +0.63% |
| 解析大请求 | 54.69 µs | 55.02 µs | +0.61% |
| Messages SSE 首个正文 | 20.92 µs | 21.12 µs | +0.95% |
| 同一 SSE 夹具全轮（含准备） | 38.17 µs | 37.42 µs | −1.96% |
| Responses → Messages 请求转换，2 MiB | 10.508 ms | 10.787 ms | +2.66% |
| 同路线流转换，5,000 帧 | 4.232 ms | 4.284 ms | +1.24% |
| 8 MiB JSON 的 GIF 参数检查 | 971.62 µs | 963.53 µs | −0.83% |
| 图片 JSON 准入 | 1.764 µs | 1.742 µs | −1.25% |
| 图片 multipart 准入 | 4.374 µs | 4.378 µs | +0.09% |
| 并发获取并归还 WS 连接 | 1.581 µs | 1.592 µs | +0.70% |
| 调度租约注册和释放 | 109.25 ns | 108.30 ns | −0.87% |

针对 2 MiB 转换另做 10 轮、每轮 120 次的固定工作量复测。耗时为 10.619 → 10.632 ms（+0.12%），每次分配 37,602,852 → 37,602,558 字节。原生 SSE 的起始与增量用量解析各为零分配。该复测没有稳定复现前一轮的耗时差距。

### 端到端内存夹具

用 Go 测试覆盖文件复用旧版和新版同语义的 HTTP 替身。比较原生 Messages 的缓冲及流式路径，以及 15 条历史消息转 Responses 的一次交换。首轮发现原生缓冲结果保留整个尝试对象，额外分配 640 字节。缩小读取结果，合法 JSON 避免整包复制。修正后各跑 8 轮，每项 600 ms。

| 交换 | 基线耗时 | 重构后耗时 | 分配字节/次（前 → 后） | 分配次数（前 → 后） |
| --- | ---: | ---: | ---: | ---: |
| 原生 Messages JSON | 5.837 µs | 5.631 µs | 8,467 → 8,314 | 73 → 71 |
| 原生 Messages SSE | 17.66 µs | 17.36 µs | 14,831 → 14,811 | 180 → 180 |
| Messages → Responses | 172.89 µs | 175.65 µs | 312,983 → 313,237 | 2,530.5 → 2,530.5 |

原生请求夹具各轮结束时均未观测到 goroutine 净增长。合包后测试二进制从约 20 MiB 增至 30 MiB。另以每轮 20,000 次、6 轮测量测试进程峰值 RSS，空跑 17.36 → 23.96 MiB，带负载 24.60 → 30.45 MiB。进程峰值包括链接进来的测试代码和运行时，不能当作生产进程内存增幅。

### 大载荷与并发

以同一 Go 测试覆盖文件注入合成载荷，每个版本交替运行 8 轮，每轮 120 次。上传从内存构造一个 8 MiB 文件并走图片编辑 multipart 解析，仅检验上传与引用识别。下载通过 `WriteGrokMediaContentResponse` 转发 32 MiB 的 HTTP 206 内容，计数接收端验证总字节数，未访问网络或生成付费媒体。

| 操作 | 单次耗时（前 → 后） | 每次堆分配（前 → 后） | 测试进程峰值 RSS（前 → 后） |
| --- | ---: | ---: | ---: |
| 图片编辑上传 | 2.821 → 2.771 ms | 21,388,282 → 21,388,279 B | 73.45 → 73.80 MiB |
| 视频二进制下载 | 563.52 → 551.13 µs | 34,800 → 34,800 B | 78.59 → 78.73 MiB |

调度并发读取使用独立 Redis 8.4，预置 1,000 个槽位。32 个 goroutine 并发读取同一提供商，交替运行 8 轮，每轮 600 ms。每次读取中位耗时 29.58 → 29.25 µs（−1.13%），两版均为 504 B、18 次分配。该指标只覆盖读取并发数，不含排队与选路。

WS 连接池基准在并行循环中获取并释放租约。定向竞态测试另覆盖并发释放、等待取消、关闭和重复启停。以上结果反映本地代码路径，不能推算公网首字延迟、供应商吞吐或长时间线上负载。

## 首轮验证命令与边界

| 验证 | 本地结果 |
| --- | --- |
| `make verify` | 通过。包含 Go Lint、单元与集成测试、真实 PostgreSQL 与 Redis 夹具、前端和 SDK 检查、构建、嵌入、脚本及安装器测试。前端 486 个文件、4,010 项测试通过 |
| `make fmt-go-check BASE=4b9095848` 与 `git diff --check 4b9095848` | 通过。覆盖全部提交，检查了 489 个新增或修改的手写 Go 文件 |
| `go -C backend generate ./cmd/server` | 连续两次输出相同，生成文件与提交一致。`wireinject` 编译通过 |
| `CGO_ENABLED=0 go build -trimpath -tags=embed -ldflags='-s -w' ./cmd/server` | Linux 和 macOS 各自的 amd64、arm64，以及 Windows amd64 均编译通过。运行测试仅在本机 macOS arm64 上执行 |
| `go -C backend test ./internal/protocol/...` | 通过，原生协议、转换定律、脱敏语料和流式场景均包含在内 |
| `go -C backend test ./internal/app -run 'TestProtocolLab\|TestProtocolConversionRoutes\|TestGatewayExecutionMatrix' -count=1` | 通过，独立复核协议与能力矩阵 |
| `TOKENROUTER_CLIENTLAB_MODE=scripted make test-clientlab` | 通过。真实 CLI 子进程连接进程内网关和脚本上游，未运行真实供应商模式 |
| `go test -race` 定向检查 | 完成器、调度、恢复、转换、语音、媒体、WS、Live、连接池、请求凭据与健康反馈通过。视频认领额外使用 `-tags=integration` 和 Redis |
| `go test -race -count=20` 重复检查 | 完成队列停机与溢出、视频结算身份、尝试释放、Realtime 准入、Live 观察者与旁路、WS 丢失租约及连接池取消与关闭均通过 |

### 复测方法

- 在相同架构及 Go 版本下分别构建基线与当前测试二进制。使用 `GOMAXPROCS=4`，`-test.run '^$'`，`-test.benchmem` 和 `-test.benchtime=650ms`，交替运行。峰值 RSS 取 macOS `/usr/bin/time -l` 的 maximum resident set size。
- 请求和流使用 `BenchmarkParseGatewayRequest_New_Small`、`BenchmarkParseGatewayRequest_New_Large`、`BenchmarkRequestConversion2MB`、`BenchmarkStreamConversion5000Frames`，转换只选 `responses_to_messages/new`。
- 其余仓内基准为 `BenchmarkMessagesFirstContent`、`BenchmarkValidateGIFJSONControls8MB`、`BenchmarkImageRequestAdmission`、`BenchmarkOpenAIWSPoolAcquire`、`BenchmarkWrapReleaseOnDone`。基线使用相同的首正文夹具适配旧读取器签名。
- 调度读取使用 `BenchmarkProviderConcurrency/zset/slots=1000`，通过测试覆盖文件将顺序读取循环替换为 `b.SetParallelism(8)` 和 `b.RunParallel`，保留原始槽位初始化与清理。
- 临时覆盖的测试夹具仅替换测试文件。原生请求使用 `nativeFlowTestPorts` 的合成 JSON 和 SSE，旧版注入当时 HTTP 层的两个 SSE 解析函数。历史会话沿用 `TestRunConvertedResponses_MessagesPreservesFullLongHistoryAndBindsDigest` 的正文和脚本响应。

## 未验证范围

没有挂载生产凭据、调用真实模型、生成收费媒体或执行发布。真实供应商的模型可用性、权限、计费回执、音视频生成及公网连接稳定性仍需独立验证。脚本测试中的真实 CLI 只验证客户端协议和调用链。真实上游模式使用[隔离容器](../../tools/clientlab/README.md#live-canary-container)，事先确认测试身份、范围与开销。
