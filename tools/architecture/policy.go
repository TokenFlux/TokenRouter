package architecture

import (
	"path"
	"slices"
	"strings"
)

// policy.go checks each source role against the imported package, before applying narrow grants.

const (
	modulePath = "github.com/TokenFlux/TokenRouter"

	retired = `internal/service/... internal/repository/... internal/handler/... internal/domain/... internal/model/...
internal/platform/... internal/routes/... internal/app/legacybridge/... internal/gateway/forward/... internal/gateway/text/...
internal/gateway/media/... internal/gateway/embedding/... internal/gateway/search/...
internal/gateway/httpapi/attemptsupport/... internal/gateway/httpapi/dto/... internal/gateway/httpapi/mediaentry/...
internal/gateway/httpapi/textattempt/... internal/gateway/provider/openaiforward/... internal/gateway/provider/messageforward/...
internal/gateway/provider/googleforward/... internal/gateway/provider/grokforward/... internal/gateway/provider/imageforward/...`
)

// Tests adds imports to Production without granting them to ordinary files.
type dependencySet struct {
	Production string
	Tests      string
}

type location struct {
	file        string
	dir         string
	module      string
	role        string
	leaf        string
	platform    string
	test        bool
	integration bool
}

func (d dependencySet) allows(target string, test bool) bool {
	return matches(d.Production, target) || test && matches(d.Tests, target)
}

// A trailing slash selects descendants only. A trailing /... also selects the package itself.
func matches(patterns, target string) bool {
	for pattern := range strings.FieldsSeq(patterns) {
		if root, tree := strings.CutSuffix(pattern, "/..."); tree {
			if within(target, root) {
				return true
			}
		} else if pattern == target || strings.HasSuffix(pattern, "/") && strings.HasPrefix(target, pattern) {
			return true
		}
	}
	return false
}

func within(value, directory string) bool {
	return value == directory || strings.HasPrefix(value, directory+"/")
}

func nearest(directory string, table map[string]dependencySet) string {
	for dir := directory; dir != "." && dir != "/"; dir = path.Dir(dir) {
		if _, ok := table[dir]; ok {
			return dir
		}
	}
	return ""
}

func isBusiness(module string) bool {
	name, ok := strings.CutPrefix(module, "internal/")
	return ok && listed(businessModules, name)
}

func fixturePackage(dir string) bool {
	parts := strings.Split(dir, "/")
	return within(dir, "tests/integration") || within(dir, "internal/testutil") ||
		len(parts) > 2 && parts[0] == "internal" && parts[2] == "testkit" ||
		within(dir, "internal/gateway/httpapi/testkit") || within(dir, "internal/gateway/session/testkit") || within(dir, "internal/upstream/grok/testkit")
}

// gatewayHTTPBusiness identifies a vertical HTTP adapter. Its core sibling
// never inherits the adapter's imports. Nested packages keep that ownership.
func gatewayHTTPBusiness(dir string) string {
	rest, ok := strings.CutPrefix(dir, "internal/gateway/")
	if !ok {
		return ""
	}
	operation, child, found := strings.Cut(rest, "/")
	if found && within(child, "httpapi") && operation != "httpapi" && operation != "provider" {
		return operation
	}
	return ""
}

// Classify sources and targets by the same adapter roots. A nested
// implementation such as gateway/ws/httpapi must be isolated in both directions.
func adapterRole(dir string) string {
	switch {
	case within(dir, "internal/upstream/anthropic/rediscache"):
		return "redis"
	case gatewayHTTPBusiness(dir) != "", within(dir, "internal/server"), within(dir, "internal/web"):
		return "http"
	case within(dir, "internal/config"), within(dir, "internal/notification/smtp"), within(dir, "internal/site/filesystem"):
		return "provider"
	}
	parts := strings.SplitN(dir, "/", 4)
	if len(parts) < 3 || parts[0] != "internal" || !listed(businessModules, parts[1]) {
		return ""
	}
	switch parts[2] {
	case "postgres", "provider":
		return parts[2]
	case "rediscache":
		return "redis"
	case "httpapi":
		return "http"
	}
	return ""
}

// Match registered fixtures before pure packages: protocol/testkit needs
// fixture libraries but must still obey its leaf's internal dependencies.
func locate(filename string) location {
	dir := path.Dir(filename)
	parts := strings.Split(dir, "/")
	l := location{file: filename, dir: dir, module: parts[0], test: strings.HasSuffix(filename, "_test.go")}
	if parts[0] == "internal" && len(parts) > 1 {
		l.module = strings.Join(parts[:2], "/")
	}
	l.leaf = nearest(dir, leafDependencies)
	// A separately registered HTTP child consumes the pure display values.
	// Its parent remains closed to all HTTP and provider dependencies.
	if l.leaf == "internal/gateway/modeldisplay" && gatewayHTTPBusiness(dir) == "modeldisplay" {
		l.leaf = ""
	}
	l.platform = nearest(dir, platformDependencies)
	_, registered := technicalDependencies[l.module]
	if !registered && !isBusiness(l.module) && l.module != "internal/app" && l.module != "cmd" && l.module != "tests" {
		return l
	}
	if l.module == "internal/upstream" && dir != l.module && l.platform == "" && l.leaf == "" &&
		!within(dir, "internal/upstream/internal/googleauth") && !within(dir, "internal/upstream/internal/usageclient") {
		return l
	}
	switch {
	case fixturePackage(dir):
		l.role = "fixture"
	case within(dir, "internal/pkg"), within(dir, "internal/protocol"),
		strings.HasPrefix(dir, "internal/") && (slices.Contains(parts, "dto") || slices.Contains(parts, "contract")),
		l.leaf != "" && !strings.HasPrefix(l.leaf, "internal/app/"):
		l.role = "pure"
	case l.module == "cmd", l.module == "internal/app", l.module == "internal/setup":
		l.role = "assembly"
	case l.module == "ent", l.module == "migrations":
		l.role = "schema"
	case l.module == "internal/infra":
		l.role = "infra"
	default:
		l.role = adapterRole(dir)
		if l.role == "" && parts[0] == "internal" {
			l.role = "core"
			if l.module == "internal/upstream" {
				l.role = "upstream"
			}
		}
	}
	return l
}

// @project-doc docs/operations/development_workflow.md#backend_dependency_rules
func (l location) reject(imported string, standard bool) string {
	if l.role == "" {
		if matches("bytes context errors fmt strings testing", imported) {
			return ""
		}
		return "未登记的模块或平台仅允许基础标准库"
	}
	if target, ok := strings.CutPrefix(imported, modulePath+"/"); ok {
		return l.projectImport(target)
	}
	if imported == modulePath {
		return l.projectImport("")
	}
	if !within(imported, "internal") && !within(imported, "ent") && l.exception(imported) {
		return ""
	}
	if standard {
		return l.standardImport(imported)
	}
	if l.allowsLibrary(imported) {
		return ""
	}
	return "该第三方库未对 " + l.role + " 角色开放"
}

// Exceptions have no wildcard syntax: a grant never covers a child import.
func listed(names, target string) bool {
	for name := range strings.FieldsSeq(names) {
		if target == name {
			return true
		}
	}
	return false
}

func (l location) exception(target string) bool {
	return listed(filePermissions[l.file], target) ||
		l.test && (listed(testImports[l.dir], target) || l.integration && listed(integrationImports[l.dir], target))
}

func (l location) allowsLibrary(target string) bool {
	switch target {
	case "github.com/tidwall/gjson", "github.com/tidwall/sjson":
		if target == "github.com/tidwall/gjson" && l.test && l.module == "internal/app" {
			return true
		}
		wire := listed("internal/gateway internal/protocol internal/upstream", l.module)
		return wire && listed("core pure http provider upstream", l.role)
	case "github.com/testcontainers/testcontainers-go", "github.com/testcontainers/testcontainers-go/wait":
		return l.dir == "internal/testutil/rediscontainer"
	}
	return roleLibraries[l.role].allows(target, l.test)
}

func (l location) standardImport(target string) string {
	if l.role == "pure" {
		if matches(pureStandard, target) || target == "net" && (within(l.dir, "internal/pkg/ipmatch") || within(l.dir, "internal/egress/urlpolicy")) {
			return ""
		}
		return "纯计算包仅可使用指定标准库，文件与网络访问应留在适配层"
	}
	if !l.test && strings.HasPrefix(l.file, "internal/") && (target == "log" || within(target, "log/syslog")) {
		return "生产日志请使用 log/slog 或共享日志实现"
	}
	if within(target, "database/sql") && (l.role == "core" || l.role == "redis" || l.role == "http") {
		return "SQL 访问应留在 PostgreSQL 适配层"
	}
	if l.role == "core" && (within(target, "net/rpc") || !l.test && within(target, "net/http")) {
		return "核心用例应通过接口使用网络能力"
	}
	if !l.test && (l.module == "internal/backup" && l.role == "core" || within(l.dir, "internal/ops/maintenance")) && matches("os/... net/http/... database/sql/...", target) {
		return "维护用例的 I/O 应放在适配层"
	}
	return ""
}

func protocolAdapter(dir string) string {
	rest, ok := strings.CutPrefix(dir, "internal/gateway/provider/")
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(rest, "/")
	switch name {
	case "messages", "responses", "chat", "generatecontent", "images":
		return name
	}
	return ""
}

func (l location) projectImport(target string) string {
	if matches(retired, target) {
		return "已移除的包不能重新引入"
	}
	if within(target, "internal/app") && strings.HasPrefix(l.file, "internal/") && l.module != "internal/app" {
		if l.module == "internal/setup" && target == "internal/app/bootstrap" && l.exception(target) {
			return ""
		}
		return "业务代码不能反向依赖应用装配层"
	}
	if !l.test && l.role != "fixture" {
		// Only an operation or the assembly layer may acquire a provider.
		if within(l.dir, "internal/gateway/httpapi") && within(target, "internal/gateway/provider/selection") {
			return "公共 HTTP 与单次交换不能选择提供商"
		}
		business := gatewayHTTPBusiness(l.dir)
		// Registration, shared writers, discovery and management have no
		// dependencies on outbound protocol executors.
		if l.dir == "internal/gateway/httpapi" || business == "admin" || business == "modeldisplay" {
			if within(target, "internal/gateway/httpapi/exchange") || protocolAdapter(target) != "" {
				return "路由、公共读写、目录与管理入口不能依赖上游执行器"
			}
		}
		if business == "modeldisplay" && within(target, "internal/gateway/provider") {
			return "模型列表和详情只能查询本地目录"
		}
		if to := gatewayHTTPBusiness(target); to != "" && within(l.dir, "internal/gateway") && business != to {
			return "业务 HTTP 处理器只能由本业务或应用装配层调用"
		}
		if from, to := protocolAdapter(l.dir), protocolAdapter(target); from != "" && to != "" && from != to {
			return "目标协议适配器之间不能相互调用"
		}
		if within(target, "tests/integration") || within(target, "internal/testutil") || slices.Contains(strings.Split(target, "/"), "testkit") {
			return "生产代码不能导入测试夹具"
		}
	}
	if reason := l.adapterBoundary(target); reason != "" {
		return reason
	}
	if matches("internal/testutil/rediscontainer internal/testutil/postgrescontainer", target) && l.test && !l.integration {
		return "容器夹具要求 integration 构建约束"
	}
	if l.module == "internal/upstream" {
		if platform := nearest(target, platformDependencies); platform != "" && platform != l.platform {
			return "上游平台不能依赖其他平台的实现"
		}
	}
	if l.exception(target) {
		return ""
	}
	switch {
	case l.leaf != "":
		if !leafDependencies[l.leaf].allows(target, l.test) {
			return "超出 " + l.leaf + " 的专用依赖范围"
		}
	case l.platform != "":
		if !platformDependencies[l.platform].allows(target, l.test) {
			return "超出 " + l.platform + " 的平台边界"
		}
	case l.role == "pure":
		return "尚未登记纯包的内部依赖"
	case isBusiness(l.module):
		if !l.businessImport(target) {
			if l.role == "core" && isBusiness(target) {
				return "业务核心依赖未登记，请核对 business.go 中的依赖方向"
			}
			return "未声明 " + l.dir + " 到该包的依赖"
		}
	case l.module == "internal/app", l.module == "cmd", l.module == "tests":
		// The composition root and cross-module scenarios assemble all modules.
	default:
		if !technicalDependencies[l.module].allows(target, l.test) {
			return "未声明 " + l.module + " 到该包的依赖"
		}
	}
	return ""
}

func (l location) adapterBoundary(target string) string {
	adapter := adapterRole(target)
	pg := adapter == "postgres" || within(target, "ent") || within(target, "internal/infra/postgres")
	redis := adapter == "redis" || within(target, "internal/infra/redis")
	switch l.role {
	case "core":
		if l.test {
			if within(target, l.module) && adapter != "" && !l.exception(target) {
				return "核心测试使用具体适配器需按测试包授权"
			}
			return ""
		}
		if l.module == "internal/plugin" && matches("plugin-sdk/go/sdk/... plugin-sdk/go/pkgfmt/... plugin-sdk/go/plugintest/... plugin-sdk/go/internal/...", target) {
			return "插件核心只能使用 SDK 契约"
		}
		if target == "internal/server/runtimeconfig" {
			return ""
		}
		if adapter != "" || pg || redis || within(target, "internal/infra/httpclient") || nearest(target, platformDependencies) != "" {
			return "核心应依赖业务契约，具体实现由 app 注入"
		}
	case "http":
		if !l.test && (pg || redis) {
			return "HTTP 层应通过业务用例访问存储"
		}
	case "redis":
		if pg {
			return "Redis 适配层不能访问 PostgreSQL"
		}
	case "postgres":
		if redis {
			return "PostgreSQL 适配层不能访问 Redis"
		}
	}
	return ""
}
