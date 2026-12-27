# 创建第一个插件

使用[官方模板仓库](https://github.com/TokenFlux/tokenrouter-plugin-template)创建新仓库。模板提供可运行的每日签到后端、用户页面、管理历史页和发布工作流；完整示例在独立仓库维护，主仓库只保留 SDK 测试夹具。

## 准备依赖

模板用 `go.mod` 固定 Go 和 Go SDK 版本，打包工具 `trplugin` 自动使用同一版 Go SDK。Node.js 版本见 `.node-version`，pnpm 和 Web SDK 版本见 `web/package.json`。已发布的 SDK 见[官方资源](index.md#官方资源)。源码联调可以在临时副本中使用 Go replace 与本地 Web SDK 链接，发布前恢复正式依赖并生成锁文件。

从 Web SDK 0.1.0 升级时，检查定义了本地 keyframes 的样式：动画名称必须是可静态确定的字面量。使用 `animation-name: fade; animation-duration: var(--duration)` 可以保留动态时长；由变量决定名称的写法会使构建失败。

1. 把 `go.mod` 的 module 和 `cmd/plugin/main.go` 的内部导入从 `github.com/TokenFlux/tokenrouter-plugin-template` 改为自己的仓库路径。
2. 在 `plugin.json` 和 `web/vite.config.ts` 中同步设置插件 ID，例如 `yourname.checkin`，并更新发布者与仓库地址。
3. 保留英文 name、description 等必需本地化值，按需要添加中文。
4. 运行 `make bootstrap`，提交 `go.sum` 和 `web/pnpm-lock.yaml`。工作流使用冻结的前端依赖，不会代替作者补锁文件。

## 本地联调

模板的 `config.fields[].description` 用于在配置表单显示中英文说明，要求宿主至少为 0.6.1。旧宿主会拒绝未知字段。源码联调时可在 `backend/` 执行 `go build -ldflags="-X main.Version=0.0.0-dev" ./cmd/server` 构建开发宿主。开发版本仅跳过宿主版本上下界，仍检查声明、API、权限与平台。

`make dev` 生成当前机器平台的 `dev/` 目录。把其绝对路径加入宿主的 `plugins.dev_dirs`，开启 `plugins.enabled` 和 `plugins.dev_mode`，重启宿主。开发目录中的权限默认授予，且跳过二进制摘要校验，只应在隔离开发实例中使用。

修改代码后重新执行 `make dev`，再从宿主管理页重启插件。开发记录和配置仅存在于内存；重启宿主会重新读取目录。`pnpm --dir web dev` 使用 SDK 的独立页面 mock，适合界面开发，但 mock 余额和记录不能证明真实宿主持久化。

开发目录的静态资源禁止缓存。若浏览器曾将旧版资源长期缓存，首次切换时请在开发者工具中禁用缓存并重新加载页面，或更换插件版本号。后续重建并重启插件后，普通刷新即可。正式安装包仍使用长期缓存，更新时应更换版本号。

从用户侧菜单完成一次签到，再检查管理历史、账户余额、重复提交和页面刷新。将 `reward` 设为 0 时只记录签到。正数最多 8 位小数，超出精度会在新建记录前返回 `INVALID_REWARD`。提高奖励前请核对插件钱包额度。

调整奖励后，新签到使用新金额。已有有效记录的用户仍看到当天认领的金额，重试沿用原金额和原幂等键。旧模板留下的超精度待处理记录无法入账，修正配置后可由用户再次签到，按修正后的金额完成。

## 构建与安装

```sh
make test pack
```

打包会构建五个平台，验证 manifest、引用资源和归档结构，并在 `release/<version>/` 下生成 `plugin.json`、`checksums.txt` 和 `.tar.gz`。在宿主“插件”页上传当前平台归档，审阅权限并安装。缺少必填配置时安装保持禁用，配置完成后再启用。

业务记录放在宿主 KV；`StateDir` 只保存可丢弃缓存。前端资源公开可读，不得包含密钥。安装目录不可写入运行时数据，版本更新可能删除旧目录。
