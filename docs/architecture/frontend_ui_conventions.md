# 前端 UI 规范

> 上级目录：[架构文档目录](index.md)

本文约定前端设计 token、全局样式与基础组件规范，适用范围为 `frontend/tailwind.config.js`、`frontend/src/style.css` 及全部 Vue 组件。浅色与深色模式共用语义表面（`surface`）与文字（`ink`）token，组件内部布局由各页面按场景组织。修改前端组件、样式或上述配置文件前，先读本文。

## 章节导航

- [圆角层级](#圆角层级)、[间距约定](#layout_spacing)、[控件尺寸](#控件尺寸)、[开关](#开关)：调整基础样式、布局容器与表单控件时读取。
- [菜单与浮层](#菜单与浮层)、[筛选面板](#filter_panel)、[层级 z-index](#层级-z-index)、[弹窗](#弹窗)：调整浮层、日期选择、筛选与遮罩时读取。
- [全局搜索](#global_search)、[设置表单](#settings_form)、[行列表编辑器](#rule_list_editor)：调整顶栏搜索、设置页或规则列表时读取。
- [断点](#断点)、[加载反馈](#loading_feedback)、[通用图标](#通用图标)、[动画与时长](#ui_motion)、[表格密度](#表格密度)：调整响应式布局、骨架屏、图标、动效与表格时读取。
- [表面与配色](#dark_colors)、[图表主题](#图表主题)、[字体和字号](#typography)：调整颜色、图表与排版时读取。
- [合法例外](#合法例外)、[校验](#校验)：确认局部例外和 `check:ui` 验证规则时读取。

## 圆角层级

圆角数值定义在 `style.css` `:root` 的 `--radius-*` 变量中，`tailwind.config.js` 的 `borderRadius` 只通过 `var()` 引用这些变量：

| token | 值 | 用途 |
| --- | --- | --- |
| `rounded-compact` | 6px | 徽章、chip、tab 项、下拉菜单与选项行、骨架屏、行内代码、小图标块 |
| `rounded-control` | 8px | 按钮、输入框、下拉触发器、侧栏链接、紧凑下拉与操作菜单（`.dropdown`/`.action-menu`/`Select`） |
| `rounded-surface` | 12px | 卡片、表格容器、筛选与日期浮层、toast、代码块 |
| `rounded-dialog` | 16px | 桌面端弹窗（移动端弹窗用 `rounded-surface`） |
| `rounded-full` / `rounded-none` | 无 | 胶囊、进度条、开关；需要直角时覆盖 |

门禁拦截旧尺度名（`rounded-sm/md/lg/xl/2xl/3xl`）、裸 `rounded` 和 `rounded-[...]` 任意值，这些旧键已从配置移除。裸 CSS 的 `border-radius` 只允许写 `var(--radius-*)`、`0` 或 `9999px`。

全局档位有两类局部例外：

- 微型装饰元素（边长不超过 16px，如用量热力图 12px 格子）：最小档 `compact` 的 6px 已达边长一半，允许用组件级局部变量设更小半径（如 `.heatmap-cell` 的 `--radius-cell: 4px`）。
- 创作台输入框 `CreativeComposer` 外壳：`--composer-radius` 取 `dialog + control`（24px）用于底部悬浮区；触发胶囊用 `rounded-full`，上展浮层用 `rounded-surface` 配 `p-1.5` 与 `rounded-compact` 选项行同心。

<a id="layout_spacing"></a>
## 间距约定

### 全局网格与容器布局

所有间距落在 Tailwind 的 4px 网格上，`mt-[2px]`、`padding-left: 17px` 这类任意值会被门禁拦截。表单内的 `space-y-2/3/4/6` 按上下文选择，不设统一档位。

| 场景 | 档位 | 说明 |
| --- | --- | --- |
| 卡片与模块之间 | 16px（`gap-4` / `space-y-4`） | 独立大卡片、统计卡、图表卡、移动端数据卡之间，移动端数据卡与分页器之间 |
| 工具栏与控件组内部 | 8px（`gap-2` / `space-y-2`） | 搜索、筛选、刷新、批量操作工具栏外层及左右分组；窄屏换行行距、共用组件和骨架一致 |
| `TablePageLayout` 区间 | 8px（`gap-2`） | 操作区、筛选区与表格之间统一由布局容器留白；工具栏下的端点条沿用相同间距，不加负外边距 |
| `RuleListEditor` 区间 | 卡片 16px，线形 8px | 标题操作区到卡片列表及卡片行之间 16px；线形行到标题操作区 8px |
| 卡片内边距 | `p-6` / `p-4` | 独立卡片 `p-6`；嵌套面板、网格卡和统计卡 `p-4` |
| 卡片标题行 | `.card-header`（`mx-6 border-b py-6`） | 自带左右缩进 24px 的内容分隔线（`border-black/6`、深色 `dark-700`），不到卡片边缘；卡片用更紧边距时在调用处覆盖 `mx-*` 与 `py-*`，同底色内嵌列表的 `divide-y` 容器同步加同档 `px-*` |

其他通用布局规则：

- 通栏与缩进分隔线：同底色内容卡片的标题下方、底栏上方使用缩进到内容边距的分隔线（`.card-header` 或 `mx-* border-t`）；但若紧邻区域本身是铺满卡片宽度的异色行（如用量排行前三名底色行）、通栏表格或 `gap-px` 网格，头部使用通栏 `border-b border-black/6` 以闭合色块与表头边缘；滚动弹窗与浮层见[弹窗](#弹窗)。
- 筛选与正文间距：筛选弹层内带标签字段按表单间距排列；分页摘要、正文信息组和卡片区块各自按上下文设间距。
- 标题行垂直居中：标题带说明文字时，同行的开关、按钮、徽标等操作区与整块标题和说明垂直居中，不对齐标题行或底边（`AppLayout` 页头、`SettingsCard`、`SettingsSection`、`SettingRow` 均用 `items-center`，自绘页头、卡片标题行和设置行同此）。复选框仍与其标签首行对齐。补充信息放进可选 `page-heading-meta` 插槽（说明下方 8px，如用户仪表盘实时状态条），窄屏纵向堆叠时只在横排断点开启居中。
- 控制台水平内边距：控制台的 header 与 main 共用 `px-4 md:px-6 lg:px-8`，各断点边缘对齐。
- 公共顶栏 `AppHeader`：默认首页和控制台共用。左侧为品牌与返回仪表盘图标；右侧依次为[全局搜索](#global_search)入口、文字导航（模型广场、公告、文档、联系我们、当前语言）、访客主题按钮、分隔线、余额与头像。
- 顶栏导航与首页模式：文字导航末尾不加箭头或下拉标记，公告未读时在文字右上角显示红点。登录用户在头像菜单切主题，访客用顶栏按钮。首页通过 `public-page` 隐藏侧栏开关并预留顶栏高度；自定义 HTML 或 iframe 首页使用全页模式。

全局布局尺寸定义在 `style.css` `:root`。顶栏高、主区 `padding-top`、侧栏遮罩 `top`、侧栏宽和主区 `lg:ml-*` 必须引用这些变量，禁写 `h-14`、`top-14`、`w-56` 字面量或引入 `--main-pad-*` 等重复变量：

| CSS 变量 | 值 | 用途 |
| --- | --- | --- |
| `--header-h` | `3.5rem` | 顶栏高度；吸顶偏移与 `scroll-margin-top` 写 `calc(var(--header-h) + 余量)` 并在注释说明余量来源 |
| `--sidebar-w` | `14rem` | 侧栏展开宽度 |
| `--sidebar-w-collapsed` | `4.5rem` | 侧栏折叠宽度 |

垂直空间由 `AppLayout` 分配：`wrapper`（`flex-col`）-> `.app-main`（`flex-1 flex-col`）-> 页头 + 内容。撑满容器（如 `TablePageLayout`、`CustomPageView`）加 `flex-1 min-h-0`，禁写 `calc(100vh - ...)` 或负 margin。

| 视口模式 | 外壳高度 | 滚动与内边距行为 |
| --- | --- | --- |
| 普通模式 | `min-h-screen` | 保留页头与标准内边距，页面随内容滚动 |
| `full-viewport` | 满幅锁定 | `.app-main` 无内边距，用于全屏工作区 |
| `fit-viewport` | `lg` 起 `h-full min-h-0` | 保留页头与内边距，根容器用 `lg:flex-1 lg:min-h-0` 由卡片内部滚动（如兑换页历史列表）；窄屏自然滚动 |
| `fit-viewport="all"` | 全断点动态视口 | 保留页头与内边距，用于自定义页面；iframe 和 Markdown 在卡片内滚动，避免仅设 `min-h-screen` 导致 iframe 退回 150px |

各业务页面内部的栅格分栏、卡片先后与表格列构成由对应 `.vue` 视图自描述，不在本文逐页登记；跨页面共享的摘要解析（如联系信息 `utils/contactInfo.ts`、公告首段摘要 `components/announcements/announcementDisplay.ts`）直接复用对应模块。

## 控件尺寸

### 按钮、输入与原生控件

- 36px 基线：按钮、输入框和下拉触发器统一 36px（`.btn` 和 `.input` 均为 `min-h-9`）；分页器为 28px 例外，见[表格密度](#表格密度)。在基线类上重复写 `h-9` 会被门禁拦截；紧凑档需提到 36px 时写 `btn-sm/md/lg + h-9`。
- 图标按钮与行内按钮：`.btn-icon`（`h-9 w-9`）和 `.btn-icon-sm`（`h-8 w-8`）自带 `rounded-control` 与居中布局，调用处只补 hover 和颜色类。表格行内等紧凑场景用 `.btn-sm`。
- 操作配色与原生表单控件：主操作用 `.btn-primary`，普通编辑、查询和筛选用 `primary-*`；状态提示、业务分类和第三方品牌用各自配色。radio 与 range 全局 `accent-color` 用 `primary-600`。
- 焦点指示：全站控件不画外圈光晕（`ring`），规则由 `focusIndication.spec.ts` 锁定。
  1. `.btn`、`Toggle` 与下拉触发器（`.input-trigger`）只在 `:focus-visible` 时显示 2px 实线 outline（offset 2px，浅色 `primary-600`、深色 `primary-500`，不参与过渡）。鼠标点击不出外环，按钮按下不缩放。悬停规则见[表面与配色](#dark_colors)。
  2. 文本、数字、搜索、多行输入（`.input`）和组合输入外壳（`.input-frame`）仅在可编辑且未聚焦时悬停改变底色。聚焦后即使指针仍在框内也恢复静止底色和边框，只显示输入光标，不额外增加描边或阴影。校验状态不随焦点变化。
     - 组合输入只在外壳显示一圈边框。标签、可搜索的分组列表、协议地址前缀和支付回调路径与输入区共用该边框。
     - 模型标签和协议地址外壳保留默认的 `primary-900/10` 描边。
  3. 下拉触发器、次级按钮和自定义中性控件用 `aria-expanded` 标识展开状态。展开时保持悬停底色 `bg-surface-hover`，鼠标移入面板后仍保留，不额外加深边框或增加阴影。[筛选按钮](#filter_panel)的生效状态与面板开合无关。
  4. 校验态用 `.input-error`（自带深色变体），调用处不加 `focus:ring*` 或 offset 底色类。
- 复选框：保持原生 `<input type="checkbox">`，由 `style.css` 统一样式（浅色填充 `primary-700`，深色填充 `primary-600`，白色勾选路径描边 1.75，`--motion-fast` 缩放透明过渡，半选显横线）；系统强制配色时回退浏览器原生外观。
- 文本链接：跳转文字用 `.text-link`（常态浅下划线，悬停/聚焦或外层 `.text-link-area` 激活时过渡为品牌色下划线 `primary-600` / 深色 `primary-500`）；Markdown 容器用 `.text-link-content`。
- 文字选中与拖拽：原生按钮、`role="button"` 与 `.btn` 禁止文字选中，按钮内图片禁止拖拽；正文、表格数据和输入内容允许选中复制。
- 账户角色标签：个人资料与用户管理共用 `UserRoleBadge`，管理员用紫色、普通用户用灰色、自定义角色用品牌色，均带 1px 内描边。

<a id="auto_refresh_indicator"></a>
### 自动刷新指示

工具栏启用自动刷新时，给自动刷新图标按钮加 `.btn-auto-refresh-active`。没有独立入口时，标在同一数据的刷新图标按钮上。右上角显示 6px 品牌蓝点，图标保持中性色。蓝点只表示自动刷新已启用，菜单开合、请求加载和倒计时各自独立。

### 选择框、分段切换与输入框图标

- 选择框与下拉触发器：统一用 `components/common/Select.vue`，禁用原生 `<select>`（需代码评审把关）；`Select`、`DateRangePicker`、`DateTimePicker` 触发器组合 `input input-trigger` 与状态类。
- 分组标签：普通分组、复合 Key 映射和仅展示分组名的标签共用 `.group-tag`，单行高 24px。含标签的 `.input-trigger` 缩小上下内边距，保持 36px 高度。
- 分段切换：2 到 5 个互斥选项用 `.segmented`、`.segmented-item`、`.segmented-item-active` 加 `v-segmented`（`directives/segmented.ts`），放进 36px 工具栏加 `h-9 items-stretch`。卡片顶部的下划线页签轨道用 `UsageDetailTabs` 这类 `border-b-2` 指示条样式，系统设置页签用侧栏链接状态。
- 分段视觉细节：选中项保留 1px 描边以保证浅色辨识度；圆角取 `--segmented-item-radius`（`control` 减 1px 边框与 2px 内边距，调整轨道边框或内边距时同步更新）。
- 输入框图标与前后缀：使用 `style.css` 的 `input-icon-wrap`、`input-icon` / `input-icon-right`（可点操作加 `input-icon-action`）与 `input-has-icon` / `input-has-icon-right`。留白由 `inset + slot` 推算：

| 档位 | 类名或变量 | inset | 文本留白 | 用途 |
| --- | --- | --- | --- | --- |
| 默认 | `input-icon-wrap` | `0.75rem` | `2.5rem` | 常规带图标输入框 |
| 大号 | `input-icon-lg` | `0.875rem` | `2.75rem` | 登录注册表单 |
| 窄字符 | `input-icon-text` | 无 | `2rem` | `$` 等字符前缀 |
| 紧凑搜索 | 内联 `--input-icon-slot:1.5rem` | `0.75rem` | `2.25rem` | 紧凑搜索框 |

## 开关

全站开关统一使用 `components/common/Toggle.vue`。手写轨道和滑块组合（`h-6 w-11`、`h-5 w-9`）会被门禁拦截。

- 几何变量：尺寸由 scoped CSS 变量 `--toggle-track-w/h`、`--toggle-thumb`、`--toggle-inset` 控制，开启位移动态计算为 `calc(轨道宽 - 滑块 - 2×边距)`。
- 尺寸与形态：`size="md"`（44×24）和 `size="sm"`（36×20）；`variant="inset"`（默认，滑块内嵌）和 `variant="flush"`（大滑块贴边）。
- 配色：开态默认 `toggle-active`（等同 `bg-primary-600`）；关态通过 `off-tone` 选 `default`（`gray-300`）或 `soft`（`gray-200`）。特殊亮色开态（如 `bg-primary-500`）或 hover 配色用 `on-class` / `off-class` 传入整串类名。
- 异步保存：采用受控模式（`:model-value` + `@update:model-value`），由处理函数确认后写回（参考 `ProvidersView` 可调度开关）。

## 菜单与浮层

### 通用菜单、提示与画布浮层

- 下拉容器几何：紧凑菜单统一用 `rounded-control`（8px）配 `p-1.5`，选项行用 `rounded-compact`（6px）。`.dropdown` 默认 `absolute`（固定定位补 `fixed`，多组补 `p-0`）；行内菜单 `.action-menu` 默认 `fixed`，宽度在调用处指定。
- 菜单项样式：常规项用 `.dropdown-item` / `.dropdown-item-sm`，多分组浮层用 `.dropdown p-0` + `.menu-section` + `.menu-item`（危险操作 `.menu-item-danger`）。菜单文字统一左对齐，尾部对勾显隐时保持文字起点不变。
- 单选下拉态：`Select`、`FilterOptions`、`LocaleSwitcher` 等单选菜单常态无底色，选中项用 `font-medium text-primary-700 dark:text-primary-500` 配尾部对勾，悬停统一 `hover:bg-surface-hover`。
- 下拉框键盘操作：`Select` 展开时按 Esc 只关闭当前菜单并将焦点还给触发按钮。菜单收起后再按 Esc 交由外层弹窗处理。
- 顶栏导航按钮：`.header-nav-link` 在 `md` 起显文字（`font-medium` + `text-ink-ui`，激活变品牌色无底色），`md` 以下为 36px 图标；侧栏开关 `lg` 以下为 36px 方块，纯图标用 `.header-status-icon-button`。
- 信息提示浮层：深底提示（`HelpTooltip`、表格悬停明细等）统一用 `.tooltip-panel`（浅色 `gray-900` 白字；深色 `dark-900` 底、`dark-100` 字、`dark-600` 描边），内部分隔线用 `dark-600`。
- 提示箭头：箭头用 `.tooltip-caret` 旋转方块，调用处补定位与朝外两边（向下 `border-b border-r`、向上 `border-l border-t`、向左 `border-b border-l`、向右 `border-r border-t`）。
- 创作台画布浮层：工具条、设置、历史、输入与空画布胶囊用 `.canvas-island`（85% 白底或 `dark-900`、淡边、模糊与柔影）；32px 按钮用 `.canvas-tool-btn`/`-active`，分隔线 `.canvas-tool-divider`，展开菜单用实底 `.dropdown`。
- 叠图 GIF 控件：叠在图片上的 GIF 播放/停止按钮不用 `.canvas-island`，双主题统一 55% 黑半透明圆底、白色实心图标与 15% 白细描边。

### 遮罩、最大高度与统一浮层定位

| 类别 | token / 常量 | 取值与规则 |
| --- | --- | --- |
| 常规遮罩 | `--overlay-bg` | 浅色 `black/50`，深色 `black/70`；模板写 `bg-[var(--overlay-bg)]`，拦截 `bg-black/50` 字面值 |
| 强遮罩 | `--overlay-bg-strong` | 浅色 `black/70`，深色 `black/85`（用于媒体灯箱等） |
| 浮层最大高度 | `max-h-menu-sm` / `max-h-menu` / `max-h-panel` | 对应 `:root` 的 `15rem` / `20rem` / `26.25rem`；拦截 `max-h-[Npx]`（特例加 `check-ui-allow`），不拦截 `vh`/`dvh`/`calc` |
| 浮层定位 | `utils/floatingPanel.ts` (`getFloatingPanelPosition`)、`composables/useAnchoredPanel.ts` | 浮层定位统一由 `getFloatingPanelPosition` 按触发器对齐并在各断点视口边距内夹取，通过 `fixedHeight`、`align: 'left'` 控制；相对定位下拉菜单用 `useAnchoredPanel` 复用该计算并响应窗口缩放；JS 高度常量见 `constants/overlay.ts`（`SELECT_PANEL_MAX_HEIGHT`、`MIN_COMFORTABLE_PANEL_HEIGHT`） |

### 日期与日期时间选择器

原生 `type="date"` 和 `type="datetime-local"` 配色与深色主题不匹配，统一用自绘组件：

- `DateRangePicker`：左快捷范围、右单月日历，两次点击定起止（反向对调，最晚明天，`dateOnly` 藏子日项）；快捷项和起止日期用[品牌色选中态](#choice_selection)，多日区间用更浅的蓝色带连接，单日不画连接带。
- `DateRangePicker` 关闭与定位：未应用直接取消、点外部或按 Esc 丢弃草稿，弹层打开时 Esc 只关弹层不关外层弹窗；定位由 `getFloatingPanelPosition` 按触发器所在视口左右半边对齐。
- 本地“今天”与跨日更新：使用记录页与无已存范围的仪表盘默认本地“今天”（选“今天”后刷新重算当天边界）。用量排行与 `DateRangePicker` 共用 `useLocalDay`（按下一本地零点调度，兼容夏令时），零点、回焦、后台返回或手动刷新跨日重查；未编辑选区跟随更新，已编辑草稿保留，早发迟到请求不覆盖新请求。
- `DateTimePicker`：值格式为 `YYYY-MM-DDTHH:mm`（空串未设）。左侧单月日历（可选未来、`min` 前置灰），右侧与日历等高时分双列滚动；`placeholder` 说明空值含义，有值右侧显 `×` 清空。快捷项、日期和时间列共用[品牌色选中态](#choice_selection)。
- `DateTimePicker` 写回与快捷项：点确定才写回，“此刻”直写当前时间；`presets` 增左侧快捷列点击直写（公告结束时间为 1、3、7、30 天，从开始时间或现在起算）。Esc 与定位规则同 `DateRangePicker`。

<a id="filter_panel"></a>
## 筛选面板

列表工具栏的筛选面板统一使用 `FilterDropdown`，面板呈可折叠字段列表，单次点击即可切换条件。

- 筛选触发器：统一用 `btn btn-secondary btn-filter`（36×36px 正圆）配 `listFilter` 图标（`md`、描边 2），与旁边的方形刷新等操作区分。筛选字段在面板内展开，工具栏保留关键词搜索。可监听 `open` 按需加载候选项。
- 筛选触发器始终沿用次级按钮的中性边框。有生效条件时加深图标并显示品牌色数量角标（`.filter-trigger-count`），清空条件后恢复默认图标颜色并隐藏角标。
- 面板外壳：宽 `18rem`、`rounded-surface` 配 `p-1.5`，由 `getFloatingPanelPosition` 左对齐防溢出。底部含「重置筛选」，支持 `keep-mounted` 与 `trigger-class`。
- 字段行（`FilterField`）：传 `label` 与 `icon`，标题行高 36px（悬停中性灰）。收起且有值时箭头左侧显示品牌色摘要，展开后隐藏。打开面板时有值字段自动展开，总数不超过 3 个时全展开，支持多字段同时展开。
- 选项行（`FilterOptions`）：props/事件同 `Select`，行高 32px，`.check-mark` 与标题图标同列；选中项无浅蓝底块，用品牌文字（`font-medium text-primary-700 dark:text-primary-500`）配勾选标记，悬停中性灰（`hover:bg-surface-hover`）。
- 分段标题（`kind: 'group'`）：只在该段有匹配行时显示，不计入选项数量、不参与键盘导航。
- 选项图标：每行在勾选标记后保留 16px 图标或状态点。纯文字列表沿用字段图标。提供图标插槽或部分选项带图标、状态点时，缺图项统一显示 `questionCircle`，包括置顶值、临时搜索项和未匹配到品牌的选项。
- 品牌图标：`icon` 插槽中平台用 `PlatformIcon` + `platformIconClass`，品牌/厂商/分组用 `ProviderIcon` 取 `display_brand`/`brand`，模型用 `ModelIcon`。后两者传 `hide-fallback`，缺图时由 `FilterOptions` 显示统一图标。
- 单选语义：后端筛选均为单选，点另项替换、再点已选项取消。首项值为空或 `'all'` 作“全部”不渲染；具体默认值（如运维看板 `1h`）传 `empty-value`，取消选择回到默认值。
- 列表与远程形态：超 6 项静态列表默认显前 5 项加「更多/收起」（选中在后自动展开）；动态列表传 `searchable`（顶部搜索框、`max-h-menu-sm` 滚动）及可选 `creatable`；远程搜索传 `remote` 发 `search`，当前值不在结果中时顶部补 `selected-label` 行。
- 文本筛选：`FilterTextInput` 在 `FilterField` 内匹配 32px 选项行，独立放在工具栏时使用标准 `.input`。有值显 `×`，调用方控制生效并向字段传 `value-text`。工具栏关键词搜索用 `SearchInput`，按完整请求 ID 回车查询用 `RequestIdSearch`。
- 键盘：选项组为 `listbox` 仅一项在 Tab 序内；`↑`/`↓`/`Home`/`End` 移焦，回车/空格选中，Esc 关面板回焦按钮，「重置筛选」后焦点移至首个字段标题。

<a id="table_breakpoint"></a>
## 断点

- 断点常量：`constants/layout.ts` 定义 `BREAKPOINT_SM/MD/LG`（640/768/1024）、`MEDIA_MIN_*`、`MEDIA_MAX_*` 与 `TABLE_DESKTOP_MEDIA_QUERY`（`lg` 别名，供表格、分页与 Ops 五表共用），由 `breakpointTheme.spec.ts` 锁定。
- 表格与单元格：`DataTable` 和根据布局切换数据来源的单元格共用 `useDesktopTableViewport`。跨断点时，表格与卡片的切换和用量数据源的切换在同一次渲染中完成，避免短暂挂载旧布局的控件。
- 区间无重叠：`max` 变体约定为 `max = min - 1px`。JS 使用 `MEDIA_MAX_SM`，避免 `<= 640` 与 CSS 断点错位 1px。
- 门禁与 CSS 例外：JS 断点判断（`useMediaQuery`、`matchMedia`、`innerWidth`）必须引用常量，拦截字面量。CSS `@media` 不支持 `var()`，例外（如 `CustomPageView` 目录抽屉 639px）写字面量加注释并由测试锁定。

## 层级 z-index

层级数值在 `style.css` `:root` 的 `--z-*`、`tailwind.config.js` 的 `zIndex`（仅 `var()` 引用）与 `constants/overlay.ts` 的 `Z_INDEX` 三处同步，由 `zIndexTheme.spec.ts` 校验，门禁拦截 `z-[...]` 与数字字面量：

| 值 | token | 用途 |
| --- | --- | --- |
| 30 | `sidebar-overlay` | 侧栏遮罩 |
| 40 | `sidebar` | 侧栏 |
| 45 | `chart-tooltip` | 图表 tooltip（高于侧栏、低于顶栏和弹窗；弹窗内图表挂在弹窗层） |
| 50 | `header` / `modal` | 顶栏 / 弹窗遮罩（同层由 DOM 顺序和 teleport 决定先后） |
| 60 | `modal-nested` | 嵌套弹窗、筛选面板 |
| 100 | `tooltip` / `announcement` | 弹窗内 tooltip、下拉面板、灯箱 / 公告底层 |
| 120 / 140 | `announcement-raised` / `announcement-top` | 公告层级（递增） |
| 9998 | `menu-overlay` | ActionMenu 点击捕获层 |
| 9999 | `toast` / `action-menu` / `teleport-tooltip` | 通知 / 行内操作菜单 / teleport 提示浮层 |
| 99999 | `help-tooltip` | HelpTooltip（teleport） |
| 100000000 | `tour` | driver.js 引导层（仅登记数值，无工具类；`onboarding.css` 保留字面值与 `!important`） |
| 100000020 | `teleport-dropdown` | Select 等 teleport 下拉（压过引导层） |

局部堆叠上下文不入全局表：`DataTable` 内部（0/20/200/210/220）、`CreativeCanvas` 内部、`CustomPageView` 目录抽屉、弹窗内 sticky 表头（`z-[1]`）加 `check-ui-allow` 豁免。表格内局部 dropdown 直接用 `z-50`。

## 弹窗

- 默认基类 `BaseDialog`：支持 `narrow`、`normal`、`wide`、`extra-wide`、`full` 五档，内置 Esc、外部点击、焦点与滚动锁。输入法组词期间按 Esc 不关闭；面板内含全部控件时可开 `trapFocus`（默认关，版本更新日志启用并在关闭后回焦版本徽标）。
- 头部插槽与滚动：头部含 `subtitle`（`text-xs`）、`header-icon`、`header-actions`，滚动区经 `.modal-content` 隐藏滚动条；分页表单设 `bodyScroll=false` 固定头、页签与底栏（分组、提供商与属性配置均用此模式）。
- 滚动分隔线：头部、内容与底栏靠留白分区（桌面端四周 24px，标题到内容 20px，内容到按钮 24px），静止时不画分隔线。
  - `useScrollEdges` 检测滚动区上下是否有被遮挡的内容，在 `.modal-content` 上标 `data-overflow-top` / `data-overflow-bottom`，对应分隔线（`border-black/6`，深色 `dark-700`）以 `--motion-fast` 淡入。
  - `bodyScroll=false` 时内嵌滚动区经 `useDialogScrollRegion` 登记（`SettingsTabs` 已登记内容区），只控制底栏分隔线，页签轨道本身就分隔了头部。
  - 手写滚动面板（公告列表、登录协议确认、订阅浮层、插件日志）用 `.scroll-divider-b` / `.scroll-divider-t`，把 `useScrollEdges` 的结果绑到 `data-clipped`。
- 贴边分栏工作区：设 `flush` + `bodyScroll=false` 各栏自滚动；侧栏用 `bg-surface-subtle` 加单侧分隔线，底栏与主栏同底、不画顶线。窄屏上下堆叠时 `min-h-0 flex-1` 仅在 `md:` 生效，避免内容被压扁。
- 提供商连接测试参考实现：共用标题、侧栏宽度、三列指标与 `ProviderTestResultView`（决策测试用 `SystemOneTestAnswers`，格式选择在标签旁，问题标识及条件折叠；批量测试详情复用同一结果组件）。
- 嵌套层级与安全凭证：嵌套弹窗传 `z-index="modal-nested"`（`Z_INDEX.MODAL_NESTED`），同层按挂载顺序叠放（如余额记录开充值框）。TOTP、登录验证、提权用 `AuthCardDialog`（居中图标头、无关闭按钮、`p-6`、原地渲染、`z-index` 控嵌套）。
- 公告弹窗：正文用 `AnnouncementArticle`（标题、分钟时间、渐隐 Markdown）。`AnnouncementBell` 定高 `36rem`（未读加粗配青点，7 天内相对时间/更早月日，详情层叠列表并设 `inert`，Esc 先退再关）；`AnnouncementPopup` 随内容高，自动弹出带“知道了”。
- 迁移原则：标准“标题头、内容、按钮行”弹窗统一用 `BaseDialog`；特殊视觉结构保留手写并登记在[合法例外](#合法例外)。

<a id="global_search"></a>
## 全局搜索

- 入口：`AppHeader` 与公开模型广场顶栏将 `GlobalSearchTrigger` 置右首，窄屏仅它收缩；`sm` 起为 36px 拟输入按钮（`w-44`–`w-72`，`min-w-32`），`lg` 起显 `.kbd`（`⌘K`/`Ctrl K`），`sm` 以下为 `.header-nav-link` 图标。
- 面板与快捷键：`GlobalSearchPalette` 在 `App.vue` 挂载一次，状态在 `components/layout/search/globalSearchState.ts`。仅入口挂载且无其他弹窗时响应 `⌘K`/`Ctrl K` 与输入框外 `/`；顶边 `12vh`、最宽 `max-w-2xl`，手机全屏并用“取消”关闭。
- 键盘导航：焦点留在输入框，`aria-activedescendant` 标示当前行。`↑`/`↓` 移动，回车打开，`⌘↵`/`Ctrl↵` 复制模型 ID 不关面板，`Tab`/`Shift+Tab` 切“全部/模型/页面/操作”，Esc 先清查询再关闭；输入法组词期间忽略。
- 结果行与数据源：当前行同 `.menu-item` 悬停态，命中字符用链接品牌色加粗。模型来自模型广场接口经 `utils/marketplaceCatalog.ts` 合并报价，显图标、展示名、等宽 ID 与最低价（多分组加“低至”）。
- 登录后的侧栏和搜索共用 `components/layout/navigationItems.ts`，按会话权限和功能开关过滤页面后移除空分组和空区域。创作台沿用个人页面的可见性规则，单独排在侧栏首位。个人分组常开，管理区紧随其后，默认收起。新手引导通过 `onboarding-reveal` 展开管理区后定位目标。侧栏排序和折叠不改变全局搜索的管理页优先顺序，分组名可检索，同名页面用区域标签区分。
- 访客仅可搜索模型广场、登录、注册和文档页面。操作含建 API 密钥、切主题/语言、逐条[复制 API 端点](../interfaces/configuration.md#site_link_addresses)（按名称或地址搜索）、退出；中英文别名在 `components/layout/search/searchCatalog.ts`。
- 空查询与跳转：空查询依次显最近访问（按账号本地最多 5 条）、推荐模型（`home_featured_models`）和常用页面；无结果提供“在模型广场中搜索”。选模型跳 `/models?q=<模型 ID>`（填搜索、清筛选、闪品牌色描边）；建密钥跳 `/keys?create=1`，弹窗后移参。

<a id="settings_form"></a>
## 设置表单

设置项较多的弹窗与整页表单，使用 `components/common/settings/` 下的组件搭建：

| 组件 | 用途与关键约束 |
| --- | --- |
| `SettingsTabs` | 接收 `tabs`（`key`/`label`/`hidden`）提供同名插槽；面板常驻挂载保留草稿，`hidden` 隐藏当前页签时回首个可见项；切页滚顶，支持方向键/`Home`/`End` |
| `SettingsSection` | 提供 `text-sm font-semibold` 标题、`.input-hint` 说明与 `actions` 插槽；相邻分区自动加 `border-t pt-6`，分区间距 24px、区内 16px；`.input-label` 专用于字段标签 |
| `SettingToggleRow` / `SettingRow` | 布尔项用 `SettingToggleRow`（左标题/说明/可选 `HelpTooltip`、右 `Toggle size="md"` inset；风险提示放 `hint` 插槽）；选择框或短输入框用 `SettingRow` + `field`（宽 `sm:w-56`，窄屏上下排）；控件与标题和说明整体垂直居中 |
| `SettingsSubpanel` | 依赖开关的条件字段放进 `Collapse` 包裹的 `SettingsSubpanel`（`rounded-surface`、淡边框、浅底、`p-4`） |
| `SettingsSegmented` / `SettingsNotice` | 2-5 互斥项用 `SettingsSegmented`（传 `:ariaLabel` 输出 `aria-label`），带图标说明的类型选卡选中显高对比中性描边（`border-black/30 dark:border-dark-400`）；提示用 `SettingsNotice`（`info`/`warning`/`error`） |
| `SettingsCard` | 整页设置分组容器：`text-lg` 头部（`.card-header` 缩进分隔线）、`p-6` 内容、分区间隔 24px；卡内不放保存按钮，工具按钮和总开关放 `actions` 插槽 |
| `LocalizedEditor` / `LocalizedFieldsEditor` | 运营多语言文案：表单内仅编原文，标签行右侧 `text-xs` 译文入口（过期或待选原文语言变琥珀色）；点击开 `modal-nested` 贴边分栏翻译弹窗，支持 `placeholder`/`inputClass`/`layout` |
| `SettingsTagInput` | 逐条录入字符串列表（邮箱后缀、转发 IP 头、模型媒体参数）；组件负责展示与转发事件，分隔、去重和规范化由调用方处理 |
| `BulkApplyField` | 批量编辑包装器：左侧 `${id}-enabled` 复选框控制是否提交，未勾选时内容区加 `inert` 并置灰；布尔项放 `control` 插槽 |

表单校验、字段布局与整页保存规则：

- 校验定位：表单加 `novalidate`，提交先调 `validate()`，自动切到无效字段页签再触发原生校验；业务校验用 toast 并调 `revealField()` 定位（提供商弹窗用 `data-provider-field`），新手引导 `onboarding-reveal` 走同一流程。
- 长短字段布局：开关、选择框和短数字用 `SettingRow` 左右排；URL、密钥、长文本和多行文本用上下布局（`.input-label` -> 满宽输入 -> `.input-hint`），两个以上或同类短字段组（平台阈值、权重、默认值）可用 `md:grid-cols-2` 网格。
- 整页保存栏（`SettingsSaveBar`）：有未保存修改时视口底部居中浮出深色条（浅色 `gray-900`，深色 `dark-900` + `dark-500` 边线；`rounded-dialog` 16px 配 8px 内边距，与内部 `rounded-control` 8px 按钮同心），含“放弃”与“保存设置”。
- 脏状态追踪：每块用 `useDirtyTracker` 记快照（去除只读展示字段如联网搜索已用额度），加载/保存后调 `markClean(key)`；页面用 `provideSettingsSaveRegistry` 建表，子组件用 `useSettingsSaveTarget` 登记保存与 `discard` 重载函数。
- 提交与放弃语义：保存按序只提交脏块，单块失败不影响其他块，全成功提示一次；放弃时等待全部脏块重载完成（含失败块）再解除恢复态，通用设置图片编辑器恢复期间禁用并取消待完成读取。

<a id="dark_colors"></a>
## 表面与配色

浅色与深色模式共用受控中性表面色阶（静态弱底 `--surface-subtle` 比悬停 `--surface-hover` 更克制）。变量以 RGB 通道定义在 `style.css` 的 `:root` / `html.dark` 中，经 `tailwind.config.js` 暴露为支持透明度修饰符的 `bg-surface*` 工具类：

| 层级 | CSS 变量（`-rgb` / 实色） | Tailwind 工具类 | 浅色值 | 深色值 | 适用场景 |
| --- | --- | --- | --- | --- | --- |
| 0. 画布 | `--surface-canvas`（别名 `--page-bg`） | `bg-surface-canvas` | `#FCFCFE` | `#0A0A0B` | 页面根底色（`html`/`body`/`.ba-theme-shell`/`.settings-tabs-sticky`）、深色 `.sidebar` 与深色 `.site-header` |
| 1. 主表面 | `--surface-base` | `bg-surface` | `#FFFFFF` | `#0F0F10` | 同级容器与控件统一底色：卡片、表格（`thead`、`tbody`、固定列、分页栏）、`.input`、`.btn-secondary`、下拉/日期/筛选触发器、端点条、全局搜索入口、弹窗、`.dropdown`、`.action-menu`、`.kbd`、未选复选框、浅色 `.sidebar`、浅色 `.site-header`、`.canvas-island`（`/85`） |
| 2. 静态弱底 | `--surface-subtle` | `bg-surface-subtle` | `#FAFAFA` | `#131315` | 卡片或弹窗内的嵌套子卡与轻度嵌套区域（模型广场模型卡、运维 KPI 与系统状态子卡、`SettingsSubpanel`、贴边弹窗侧栏、展开行、`.segmented` 轨道、引用块、代码块、禁用输入框、细边框中性 chip） |
| 3. 悬停反馈 | `--surface-hover` | `hover:bg-surface-hover` | `#F4F4F5` | `#17171A` | 全部中性交互悬停态（表格行、可排序表头、次级/幽灵按钮、菜单项、侧栏链接、分页按钮） |
| 4. 强中性填充 | `--surface-strong` | `bg-surface-strong` | `#E4E4E7` | `#27272A` | 骨架屏 `.skeleton`、进度条轨道 `.progress`、深色分段选中滑块 |
| 中性徽章与图标底色 | `--surface-badge` | `bg-surface-badge` | 引用 `--surface-hover` | 引用 `--surface-strong` | 灰色标签（含 `.badge-gray`）、计数、状态标记和菜单或卡片内的灰色图标底。文字、边框与彩色状态分别由组件指定 |
| 反色浮层 | `--surface-inverse` | `bg-surface-inverse` | `#18181B` | `#0F0F10` | 深色提示与浮条：`.tooltip-panel`、`.tooltip-caret`、`SettingsSaveBar`、`.code-block` |
| 表格选中行 | `--surface-selected` | `bg-surface-selected` | `#F5FBFF` | `#0E1F23` | `DataTable` 选中行及其固定列不透明底色，避免横向滚动时固定列透底 |

文字色阶以 RGB 通道形式定义在 `style.css` 的 `:root` 与 `html.dark` 中，并由 `tailwind.config.js` 的 `colors.ink` 暴露。两种主题都用中性灰阶区分正文、控件、说明和占位文字，常态导航与表单标签不使用品牌蓝：

| 层级 | CSS 变量（`-rgb` / 实色） | Tailwind 工具类 | 浅色值 | 深色值 | 适用场景 |
| --- | --- | --- | --- | --- | --- |
| 1. 正文与数据 | `--ink-primary` | `text-ink` | `#18181B` | `#FAFAFA` | 页面/卡片/弹窗/分区标题（`h1–h4`）、指标数值、表格主数据（`td`）、输入框内已填文字 |
| 2. 导航与控件 | `--ink-ui` | `text-ink-ui` | `#3F3F46` | `#DEE0E2` | 侧栏与顶栏导航、下拉与菜单项（`.menu-item`/`.dropdown-item`）、次级/幽灵按钮、表单字段标签（`.input-label`/`SettingRow`）、激活态中性页签 |
| 3. 次要与辅助 | `--ink-secondary` | `text-ink-secondary` | `#5B5B64` | `#A1A1AA` | 页面与表单说明、表头（`th`）、侧栏分组标题、非激活页签、次级行内操作文字、空态文案；浅色 `text-gray-500` 经 `:where(html:not(.dark)) .text-gray-500` 映射至 `var(--ink-secondary)` |
| 4. 弱化与占位 | `--ink-muted` | `text-ink-muted` / `placeholder:text-ink-muted` | `#6F6F78` | `#8B8B94` | 全部输入框/选择器/搜索栏占位文字、`.kbd` 快捷键、`.menu-heading`、弱化辅助图标 |

深色文字与中性色阶定义在 `tailwind.config.js` 的 `colors.dark`，深色边框定义在同文件的 `darkEdges`：

| 档位 | 值 | 角色 |
| --- | --- | --- |
| `dark-50` | `#FAFAFA` | 标题和强调文字 |
| `dark-100` | `#DEE0E2` | 正文文字、侧栏导航和顶栏图标默认色 |
| `dark-200` | `#D4D4D8` | 次强文字 |
| `dark-300` | `#A1A1AA` | 次要文字（对应 `--ink-secondary`） |
| `dark-400` | `#8B8B94` | 弱化与占位文字（对应 `--ink-muted`：占位符、`.kbd`、`.menu-heading`） |
| `dark-500` | `#5F5F67` | 图标、禁用文字 |
| `dark-600` | `#3D3D42` | 较强中性填充与分割线 |
| `dark-700` | `#27272A` | 强中性填充（对应 `--surface-strong`） |
| `dark-800` | `#17171A` | 悬停填充（对应 `--surface-hover`） |
| `dark-900` | `#0F0F10` | 主表面（对应 `--surface-base`） |

`borderColor.dark`、`divideColor.dark`、`ringColor.dark` 共用 `darkEdges`（基于 `#FCFCFE` 透明度，与文字背景解耦）：

| 边线档位 | 透明度 | 用途 |
| --- | --- | --- |
| `dark-400` | 18% | 激活边框，如已生效的筛选条件 |
| `dark-500` | 8.5% | 较强边线、选中项细环 |
| `dark-600` | 4.5% | 卡片、输入框、弹层默认边框 |
| `dark-700` | 3.5% | 表格内分隔线、嵌套子卡细边线 |
| `dark-800` | 3% | 顶栏、侧栏和页面分割线，以及其他弱分隔线 |
| `dark-900` | 2% | 最弱边线 |

表面与配色约束：

- 中性控件悬停：搜索、次级按钮、筛选、输入、选择器和非当前页的分页按钮悬停切 `bg-surface-hover` 并保留半透明边；有框自定义控件用 `border control-surface`，无框用 `hover:bg-surface-hover`，不加深边或阴影，禁用/只读不响应。
- 卡片内嵌套子卡：位于 `.card` 内的子卡统一用 `bg-surface-subtle` 配细边框。模型广场的可交互模型卡用 `border-black/6`，运维看板的静态子卡用 `border-gray-200/70`，深色均用 `dark:border-dark-700`。
- 品牌色边界：`primary-*`（`600` `#12A7E8`、深 `500` `#00D2FF`、`700` `#0B8FD8`）与 `accent-*` 色值固定，限主按钮、激活导航/页签/链接、进度条、角标、开关/复选/焦点环、单选字与勾、[选项标签与信息卡](#choice_selection)、`.code` 及图表主线；插件 `--tr-color-*` 映射 `--surface-*`/`--ink-*`。
- 品牌色保真：凡需品牌色之处须取参考组件在对应主题与交互态下的精确 token，严禁替换、调亮调暗或降低透明度（使用 `oil-ui-pro` 等外部 UI 技能时同样适用）；对比度与可读性一律通过布局、字重或周边表面解决。
- 品牌与菜单选中态：未选中悬停统一用 `hover:bg-surface-hover`；`.sidebar-link-active` 用 `bg-primary-100 dark:bg-primary-500/8` 配品牌字，悬停时颜色保持不变（系统设置页签同此），单选菜单仅用品牌字配对勾。
- 柔和中性激活态：紧凑分段（`.segmented`）及分段式时间窗采用柔和中性激活态（浅色 `bg-surface-hover text-ink`，深色 `dark:bg-surface-strong dark:text-white`）。
- 禁用离散中性色：`check:ui` 拦截 `dark-950`、深色 `gray/slate/zinc/neutral/stone/black` 底、浅色低阶灰底、半透明中性底、`<style>` 硬编码底、`text-primary-900/*` 与 `text-slate/zinc/neutral/stone-*`（品牌例外加 `check-ui-allow`）。
- 透明度与中性边框：浅色容器/控件边用 `border-black/8`、分隔线 `border-black/6`；深色统一用 `dark-*`（修饰符与档位透明度相乘，如 `dark:border-dark-600/70` 为 3.15%，裸 CSS 用 `theme('borderColor.dark.600')`），禁 `gray`/`slate` 实色边。
- 页面与导航底色：`html`/`body`/主题壳/滚动条轨道均用 `var(--page-bg)`（无渐变）。`.site-header` 与 `.sidebar` 均用不透明导航底色 `bg-surface dark:bg-surface-canvas`；顶栏与侧栏深色边线用 `dark-800`，控件与卡片用 `dark-600`。
- 新手引导与遮罩：深色 `--overlay-bg` 为 `0.7`、`--overlay-bg-strong` 为 `0.85`。`styles/onboarding.css` 的弹窗主体、箭头、底栏和按钮背景统一读取 `var(--surface-*)`，状态提示盒通过 `--tour-*` 取色。
- Vue Scoped 规则：`<style scoped>` 中深色后代规则必须写 `.dark .component-class`（含滚动条伪元素）。禁止写 `:global(.dark) .component-class`，避免编译为全局 `.dark` 污染根元素。

<a id="choice_selection"></a>
### 选项标签与信息卡

- 选中的短标签用浅蓝底和浅蓝细边，信息卡用更鲜明的品牌蓝描边。选中态统一在 `style.css` 定义，调用处只设置布局、尺寸和业务内容。
- 短标签用 `.choice-chip`，由 `aria-pressed`、`aria-selected` 或直属输入框的 `:checked` 驱动。选中时浅色用 `border-primary-200 bg-primary-100 text-primary-700`，深色用 `dark:border-primary-500/20 dark:bg-primary-500/8 dark:text-primary-500`。
- 选中标签悬停不变色，未选中时使用中性悬停底色。始终保留 1px 边框占位。带勾的短标签使用直属 `.choice-check` 图标（`size="xs"`），由共享样式控制间距。未选中时隐藏勾并将其空间均分到内容两侧，保持文字居中和标签宽度不变。
- 信息卡选中时用 `.choice-card-selected`，边框与卡内 `.choice-sparkline` 的走势线、端点统一用浅色 `primary-600` / 深色 `primary-500`。正文、数值、说明及业务图标保留原色，圆形 `.choice-indicator` 用复选框填色。未选中时用 `.control-surface` 或卡片自身的中性样式。
- 分页当前页（`aria-current="page"`）和窄屏日期快捷标签沿用短标签的选中底色、文字色和 1px 描边。
- 桌面日期快捷列表、选中日期（`aria-pressed`）和时分秒选项（`aria-selected`）只沿用短标签的选中底色和文字色。今日圆点默认用 `bg-ink-secondary`，选中时跟随文字颜色。
- 紧凑分段和只读状态标记保留各自的中性样式。

<a id="trend_chart_guides"></a>
## 图表主题

- 响应式主题：`composables/useChartTheme.ts` 提供响应式 `colors`（`text`/`muted`/`grid`，zinc 色系）；门禁拦截 `classList.contains('dark')`，命令式组件（如 Stripe Elements）用 `watch` 更新外观。
- 带坐标轴的时间趋势图共用 `components/charts/useTrendChart.ts`。横纵网格均为 1px 短虚线，四边以相同虚线独立闭合，不依赖首尾刻度。纵线对齐可见时间刻度（最多 8 个，窄屏自动减少），柱图对齐柱心。数值轴默认四等分，计数轴保持整数步长，双轴图只由左轴绘制水平网格。
- 悬停或触摸选中时显示更深的纵向虚线，与提示框指向同一时段。均值线使用较长的水平虚线，计算口径由各指标决定。卡片缩略图、热力图和环图不使用趋势网格。
- 调色板与字号：分布图统一用 `CHART_PALETTE`（12 色按序取色），“Others”用 `CHART_OTHER_COLOR`，token 趋势序列用 `CHART_SERIES_COLORS`；刻度字号 `CHART_TICK_FONT_SIZE`（10），图例字号 `CHART_LEGEND_FONT_SIZE`（11）。
- 饼图与环图：扇区按原始值绘制，不做对数压缩、不设最小占比、零值不占区，“其他”按实际值计算。分组、端点、成员消费与运维请求时长分布用环形饼图（分组与端点旁留明细表，成员与时长用图例 + tooltip）。
- 分布表悬停：模型、分组与端点分布表的名称与箭头固定用中性主色（`text-gray-900 dark:text-white`），可展开行通过整行悬停底色（`hover:bg-surface-hover`）提供交互反馈；关闭明细或分组 ID `<= 0` 的行无悬停底色。
- 用户仪表盘趋势图（`UserDashboardUsageChart`）：请求数、Token 和实际消费按[时段内模型贡献](../interfaces/http_api.md#user_dashboard_trend)堆叠为直角柱。全期前五按首次出现顺序从下向上分层，同时出现按该桶 Token 降序、模型名升序排列；其他模型用灰色斜纹置顶。图例与柱层同序，排行按指标排序并与柱层同色。悬停占比以完整时段总量为分母。
- 仪表盘模型柱用 `metricTones.ts` 的固定分类色。仪表盘和模型广场的缓存命中率主图折线和图例用 `CHART_SERIES_COLORS.cacheHitRate` 的紫色。图例无边框，柱用圆点、线用短线。摘要卡缩略图统一用折线，颜色跟随[信息卡选中态](#choice_selection)，上期仅用于摘要卡环比。
- 用户仪表盘和模型广场运行数据的主折线与缩略线沿用管理端耗时趋势的同色半透明填充（`components/charts/usageTrendStyle.ts`）。从曲线到零基线保持约 12.5% 不透明度，断线处留白，孤立点不填色。
- 运维看板的切换、吞吐和错误趋势共用 `views/admin/ops/utils/opsTrend.ts`。各序列使用 1.5px 实线，不填充曲线下方区域，图例用同色短线。单点序列保留圆点。
- 管理端用户趋势与运维切换率图的刻度和图例在浅色模式下使用 `useChartTheme` 的 `colors.text`，深色使用 `#D4D4D8`。`TeamMemberUsageCharts` 成员配色与 `DailyRevenueChart` 业务配色保留在组件内。
- 数值格式：token 格式化用 `utils/format.ts` 的 `formatTokens`（两位小数千分位）和 `formatTokensK`（一位小数）；`ProviderTodayStatsCell` 保留 K1/M2 混合精度。

<a id="loading_feedback"></a>
## 加载反馈

### 路由导航进度

路由切换由 `NavigationProgress` 在顶部展示 2px 品牌青细线（不表百分比，仅管路由不管页内请求）。`router/navigationLoading.ts` 在鉴权守卫前按导航编号隔离，结束铺满后由 `animationend` 隐藏（减少动画时静态短退）。

### 骨架屏与操作反馈

数据尚未返回时，在内容位置渲染骨架，保留页头、筛选工具栏、卡片外框和已知文字（表头、移动卡字段名、设置页签），避免加载期间展示误导性的零值或“暂无数据”。通用骨架用 `Skeleton.vue` 与 `.skeleton`（减少动画关闭脉动），装饰块加 `aria-hidden`，容器标明加载标签与 `aria-busy`。

骨架与实际内容保持相同的外部间距。当 `sr-only` 加载提示与骨架同级时，容器用 flex 或 grid 的 `gap-*`，避免 `space-y-*` 把读屏提示计为第一项，给首个可见元素额外添加上边距。

列表骨架与数据行共用父容器的留白。使用 `ContentSkeleton` 时，默认列表首尾不加留白，独立卡片或通栏行通过 `list-class` 和 `row-class` 指定行间距、分隔线和行内边距。原生表格的 `TableSkeletonBody` 通过 `cell-class` 对齐数据单元格。

| 组件 / 场景 | 加载策略 |
| --- | --- |
| 整页与通用组件 | `DashboardSkeleton`、`SettingsSkeleton`、`ModelMarketplaceSkeleton`、`ChartSkeleton`、`ContentSkeleton`、`DataTable` 骨架、`TableSkeletonBody`（保留实际表头并同步可见列数） |
| 公告与热力图 | 仪表盘公告按时间线占位，热力图用日期格子；顶栏公告列表仅在尚无数据时占位，刷新或全标已读保留现有行 |
| 用户仪表盘 | 用量卡、趋势图与 5 行排行仅首次取数显示骨架，刷新或切筛选保留已有数据。实时状态条首次行内骨架，轮询失败显 `` `—` `` 且不弹错误 |
| 仪表盘订阅 | 首次取数时卡片显示骨架，无生效订阅或首次取数失败显示快捷操作。刷新期间和刷新失败后保留上次成功结果 |
| 汇总、分页与表单 | 区分首次加载、失败与成功零值/空态；用量汇总换筛选时等待新范围，同范围刷新可保留旧值；加载更多仅末尾追加；邮件模板切事件/语言后待读取成功才开放编辑 |
| 多布局与支付 | 多布局页面按当前入口显示对应骨架（如直达购买页订阅目录）；支付页首次读单和初始化用骨架，渠道已受理或待外部支付用状态提示 |

提交、刷新、授权跳转、连接测试、任务执行和支付处理等动作使用操作反馈，不用骨架。加载样式与请求、轮询、支付 SDK 及 iframe 挂载时机保持独立。

### 空态

空态统一用 `EmptyState.vue`：裸 24px 中性图标（`text-gray-300 dark:text-dark-600` 无底框）、`gap-2` 与 `text-sm text-ink-secondary` 提示（带说明时标题 `font-medium text-ink`、说明 `text-xs`）；定高图表与紧凑列表传 `compact`。

## 通用图标

通用图标统一使用 `components/icons/Icon.vue`，名称与 `IconName` 类型由同目录 `registry.ts` 管理（Lucide 风格 + Lucide Animated `motion-v` 动效；无官方动画的图形悬停做 400ms 轻缩放；许可与版本见同目录 README/LICENSE）。

- 接口与默认属性：保留 `name`、`size`、`strokeWidth`（默认 1.75、继承 `currentColor`），根节点为单个 SVG 并透传属性与事件。
- 尺寸档位：`xs` 12px（表内微操作）、`sm` 16px（按钮、分页、箭头、关闭、侧栏子项与常用操作）、`md` 18px（侧栏一级导航与顶栏工具）、`lg` 24px（快捷卡主图与灯箱关闭）、`xl` 32px；尺寸不缩减点击区，英文导航省去冗余 Management/Records。
- 悬停与时间轴动效：`animateOnHover` 默认开启，绑定最近交互控件或 `data-icon-trigger`（独立图标响应自身），键盘聚焦同效；每次进入播一次，离开复位，首挂不播。演示时间轴用 `animationActive`（Key 重定向演示由 `animationstart` 触发并重播重置）。
- 停止条件与旋转图标：`disabled`、`aria-disabled`、父级 `inert`、加载转圈与减少动态效果立即停播，状态结束以动画事件为准，不用定时器估算。`animate-spin` 与 `.spinner` 在减少动画模式下静止。展开、排序、选中指示图标设 `:animate-on-hover="false"`。
- 无障碍与焦点：默认 `aria-hidden`、`tabindex="-1"`、`focusable="false"`（含内部图形），`useIconAnimation` 交回或清除点击焦点避免焦点方框；明细提示按钮焦点环用 `focus-visible`。
- 防选中与拖拽：通用和模型品牌图标加 `select-none`。可拖拽行与手柄内的装饰图标加 `pointer-events-none`，避免 Chromium 阻止原生拖拽（如分组排序弹窗与支付提供商列表）。
- 品牌与模型图标：品牌与分组用 `ProviderIcon`，模型用 `ModelIcon`，无品牌平台用 `PlatformIcon`。OpenAI 默认浅黑深白；Google 默认彩 G（传 `color` 切单色如 `currentColor`）。新通用图标入统一映射，上传 SVG 须净化。

<a id="ui_motion"></a>
## 动画与时长

普通交互使用 `style.css` 的动效变量，Tailwind 的 `duration-fast/normal/layout` 仅引用这些变量：

| CSS 变量 | 值 | 用途 |
| --- | --- | --- |
| `--motion-fast` | `150ms` | 按钮、提示、内容淡入（含 `fade-slow` 兼容名） |
| `--motion-normal` | `200ms` | 菜单、开关、短列表、分段背景移动 |
| `--motion-layout` | `220ms` | 折叠、侧栏、弹窗进入、购买页横向翻页 |
| `--motion-exit` | `150ms` | 浮层退出 |
| `--motion-ease` / `--motion-ease-exit` | 公共缓动 | 进入与退出曲线；菜单位移 `--motion-shift`（`4px`） |

核心动效原语与生命周期规则：

- 全局过渡类：置 `@layer` 外防裁剪，含 `fade`/`fade-slow`、`dropdown-fade`/`pop-float`（上展用 `--dropdown-shift`）、`modal`/`pop-fade`（`0.98` 缩放）；`top`/`left`/`bottom` 不过渡，带定位 `transform` 的提示仅用 `fade`。
- `MotionTransition`：透传 Vue Transition 属性，退出时给旧节点设 `inert`；仅暂禁校验失败的表单控件防打断原生校验，避免其他控件闪灰。`v-show` 须传 `persisted`。菜单点击捕获层关闭时即删，面板等退出完再删。
- `HelpTooltip` 默认保留内容。按需挂载的复杂浮层使用 `unmount-on-hide`，由浮层在淡出完成后卸载默认插槽，避免关闭时内容先消失导致面板高度突变。淡出期间重开保留原内容。
- 浮层跟随与外部点击：`Select`、`HelpTooltip` 等经 `useFloatingMotion` 跟随折叠/隐藏/`inert` 祖先自动关闭。`Select`、日期选择器和 `FilterDropdown` 在 `document` 捕获阶段监听外部点击，兼容弹窗内停止冒泡的场景。
- 折叠与展开：`Collapse`（`open`/`lazy`/`unmountOnHide`/`animate=false`/`appear`/`after-enter`/`after-leave`）以 Grid 自适应高度、收起设 `inert`；表格明细用 `ExpandableTableRow`，`<details>` 改用 `Disclosure`，定位跳过动画。
- 分段与内容显现：`vSegmented` 驱动 `::before` 滑块并经 `ResizeObserver` 自适应，不增焦点；`vContentReveal` 对主区、认证区和公开页按 `route.path` 做 150ms 淡入（忽略 query/hash）。
- 弹窗与短列表：`useDialogLifecycle` 保滚动锁至退出完成并防重入（Esc 只关最上层 `BaseDialog`），安全凭证框用 `useLeavingPresence`；Toast 与短列表用 `motion-list`，分页表、虚拟列表和轮询不做逐行动效。
- 减少动态效果：开启后普通变量缩为 `1ms`、位移归零，动态切换偏好取消进行中的淡入；完成与清理依赖动画事件，不用定时器。主题切换时临时关闭过渡。
- 常量与连播：同动效 JS/CSS 共享时长常量；`constants/ui.ts` 的 `COPY_FEEDBACK_MS`（2000）与 `SEARCH_DEBOUNCE_MS`（300）不属过渡档位。公告连播由 `after-leave` 推进，页面级专属动效在各自组件内响应减少动态效果。

<a id="rule_list_editor"></a>
## 行列表编辑器

逐条添加的映射与规则列表使用 `components/common/RuleListEditor.vue`。模型映射使用基于它的 `ModelMappingEditor.vue`，提供商弹窗再封装为 `components/provider/ProviderModelMappingEditor.vue`。

- 展示与事件边界：外壳只管展示，增删排序经 `add`、`remove(index)`、`move(from, to)` 交给父级。添加按钮用带加号的 `btn btn-secondary`（达 `max` 禁用），无独立标题用 `add-placement="footer"`。
- 标题与帮助插槽：头部标题与操作按钮垂直居中、说明另起一行；帮助入口放 `title-suffix` 插槽（如 Key 模型重定向的点击式 `HelpTooltip` 动画演示，关闭卸载、减少动画直显终态）。
- 形态与行操作：空态为 `rounded-control` 虚线框（`empty-text`）；`line` 用分隔线配 `btn-icon` 对齐 36px 输入，`card` 用 `rounded-surface` 浅底卡配 `item-label` 与 `btn-icon-sm`，`arrowUp`/`arrowDown`/`trash` 首尾及 `<= min` 禁用。
- 稳定 key 与焦点：默认用 `createStableObjectKeyResolver` 按对象身份生成 key；基本类型数组（如协议回退目标）传 `:animated="false"`。点击添加聚焦新行首控件，预设和 JSON 导入不移焦点。
- 删除动效与不可变更新：删除非末行绝对定位补位，删除末行留流淡出防与下方重叠，全退出后显空态。行对象原地编辑保身份，结构变化发新数组；不可变场景（如公告定向）用 `WeakMap` 继承展示 key 且不提交。
- 校验与提交：字段错用 `.input-error`/`-text`，汇总错经 `error`（`role="alert"`）展示；按需传 `utils/modelMappingRules.ts` 的 `KEY_REDIRECT_RULES`/`WILDCARD_ONLY_RULES`，提交形状不变（提供商经 `buildModelMappingObject`）。

- 独立标签与分页列表：多标签输入（`ModelTagInput`、`ModelWhitelistSelector`、收件人 chip）与带搜索分页的倍率表独立维护，不套用 `RuleListEditor`。

## 表格密度

全站表格仅有一套密度：表头 `px-4 py-2 text-xs font-medium tracking-wider`，数据格 `px-4 py-3 text-sm`。`.table`、`TablePageLayout` 深度样式和 `DataTable` 三处保持同步。

- 表体与分页容器：表体和 `Pagination` 共用 `rounded-surface` + `overflow-hidden` 外框，直连无外边距；固定高表格用 flex 分配表体高度且分页不收缩。独立卡片/弹窗嵌入 `UsageTable` 传 `flat` 避免双层边框。
- 分页栏尺寸与状态：分页栏总高 36px（控件 28px，上下留白 4px，局部样式压低 `.input` 基线），表头、数据行、固定列与分页栏双主题统一使用主表面 `bg-surface`（由细分割线区分层次）；窄屏同高显上/下页与页数；空结果保留空页，范围 0 至 0 且翻页禁用。
- 移动端卡片基线对齐：左 `text-xs` 标签、右内容用 `items-baseline` 对齐首行文字。首元素为图标、头像或色条时，给首行文字加 `self-baseline`（裸文本包 `<span>`，参考 `GroupBadge`、`UsageTable`、`PlatformBadge`、`CapacityBadge`）。
- 移动端基线补充：同行更高文字元素（如带内边距倍率标签）同加 `self-baseline`；开头图形高于文字时（如 32px 头像）给文字加等高行高 `leading-8`（参考 `UsersView` 邮箱列）。
- 合法密度例外：`DataTable` 按列数自动调横向内边距（`px-2/3/4/6`）防宽表溢出；选择列 `.table-selection-cell` 用 `w-11 min-w-11 px-3 text-center` 配 `h-4 w-4` 复选框，外层通用单元格样式排除该列。
- 固定列规则：启用左侧固定列时，选择列随滚动移出，首个数据列到达左缘后固定；右侧操作列按 `stickyActionsColumn` 固定，自定义 `select` 列放首位。
- 列顺序调整：`DataTable` 经 `columnOrderStorageKey`（稳定独立、同组件多表含类型）开启手柄（`h-5 w-4`）拖拽与左右键调序，支持边缘自动滚动。选择与操作列固定，其余列顺序同步应用于表头、单元格、骨架和移动卡并存本地（隐藏列留位、新增列追加，存储不可用仍支持当页调序），手柄/排序/筛选事件互不干扰。

<a id="table_selection"></a>
### 列表批量选择

- 管理列表通过 `DataTable` 的 `selectable`、稳定的行键和 `selectedKeys` 受控多选。桌面表头复选框仅反映和切换当前页，支持半选。窄屏复选框与卡片首个字段标签同行，加载时在同一位置显示骨架。
- 选中记录后，在筛选工具栏下方显示 `TableSelectionBar`。已选数量包含其他页，本页全选追加可见记录，清除选择清空所有页。全选筛选结果由支持该能力的页面单独提供，批量操作按钮沿用各自权限和提交范围。

<a id="typography"></a>
## 字体和字号

- 字体栈与自托管：`fontFamily.sans` 依次为 Plus Jakarta Sans、`"PingFang SC"`、`"Noto Sans SC Variable"` 与系统字体，等宽为 Geist Mono；字体自托管并在 `main.ts` 先于 `style.css` 引入，由 `fontTheme.spec.js` 校验。
- 中文与 Emoji 回退：苹方限苹果设备，思源黑体切约 100 个 woff2 按需加载。`postcss.config.js` 的 `adjust-noto-sans-sc-font-face` 将思源黑体字重上限改为 600（对齐苹方 Semibold）并剔除彩色 emoji 码位。
- 禁加 Emoji 字体：字体栈不放 `"Apple Color Emoji"`，避免 Jakarta 未加载时 Chrome 用其渲染数字和空格导致变宽。
- 字号层级与下限：最小字号 `text-xs`（12px），门禁拦截 `text-[9px]`/`[10px]`/`[11px]`；正文与表格 `text-sm`，说明 `text-xs`，页标题 `.page-title`（`text-2xl font-bold`），`h1` 不另设字号。文字色阶见[表面与配色](#dark_colors)。
- 余额符号防拆行：金额统一用 `useBalanceDisplay` 的 `formatBalanceAmount` 或 `prefixBalanceSymbol`，禁止手写拼接 `balanceUnitSymbol`；函数会在 emoji 或中文符号与数字间插入 U+2060 防止窄列断行（`$`、`¥` 保持原文）。

## 合法例外

- 营销页和落地页（如 `HomeView`）的 hero 标题允许使用展示级字号。
- `onboarding.css` 覆盖 driver.js 第三方样式时允许使用 `!important`。
- `src/i18n/**` 导览文案 HTML 的内联样式属内容字符串，不参与 token 校验。
- 测试文件里的负断言加 `check-ui-allow` 注释豁免。
- 手写外壳弹窗：指南宽弹窗（`BackupSettings` R2Guide、`SubscriptionsView`）、公告弹窗（`AnnouncementPopup`/`AnnouncementBell`，`z-announcement` 系列）、强遮罩灯箱与 `GlobalSearchPalette`（复用 `useDialogLifecycle`）。
- `RiskControlView` 搜索框的 `pl-9` 图标留白局部保留。
- `ProvidersView` 跟随鼠标的操作菜单不走 `getFloatingPanelPosition`。
- `textarea` 自适应高度、`GroupBadge` 方角、`OpsDashboard` 250ms 路由同步防抖、`CreativeCanvas` 工具条与 `CreativeRunHistory` 条目详情展开动画保持局部写法。

## 校验

`npm --prefix frontend run check:ui`（`scripts/check-ui-tokens.mjs`）随 `lint:check` 与 CI 运行，校验圆角、字号、z-index、`max-h` 任意值、离散中性色与描边、36px 冗余、手写开关、非响应式暗色判断、JS 断点字面量及 `tailwind.config.js` 键。

豁免标记 `check-ui-allow` 规则：

- 必须写在真实注释中并附英文理由，字符串中的标记无效；父元素豁免不继承给子元素。
- HTML 注释放起始标签后绑定该标签，放同级元素间优先绑定后一个元素。
- JS 语句间块注释优先绑定后一句；豁免前一句使用行尾 `// check-ui-allow: ...`，避免格式化移位改变作用对象。
- CSS 豁免放目标声明行尾或紧前方。新增回归测试须断言具体被报语句或元素，不能只核对违规总数。

## 相关文档

- [系统架构](system_architecture.md)：前端在整体部署中的位置和静态资源的交付方式。
- [开发、验证与上游同步](../operations/development_workflow.md)：前端工具链和验证分层。
