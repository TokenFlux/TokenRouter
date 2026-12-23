package architecture

import "strings"

// business.go records collaborations under internal/. Keys and targets in
// these tables are relative to internal/; they cannot name external packages.
// Owning a module does not imply permission to import any other business core.

const (
	businessModules = `apikey audit backup billing bstats creative egress gateway idempotency identity mcp
		modelcatalog moderation notification ops payment plugin promotion provider requestlog routing scheduler
		search settings site team usage`

	// A participant reads settings. Only the composite writer has the inverse edge.
	settingsParticipants = `audit billing bstats creative gateway identity moderation notification ops payment
		promotion provider routing scheduler search site team usage`

	// Only explicitly published value packages are shared. DTOs and arbitrary
	// children of these packages remain private.
	sharedContracts = `billing/pricing egress/urlpolicy gateway/clientmeta identity/contact moderation/contract notification/contract
		provider/modelrules routing/accessview routing/capability routing/modelmap scheduler/policy search/contract site/content
		upstream/usageview`

	gatewayFormats = "protocol protocol/anthropic protocol/convert protocol/ir protocol/openai protocol/wirejson upstream"
	gatewayWire    = gatewayFormats + ` protocol/codec/generatecontent protocol/codec/images protocol/gemini protocol/google protocol/grok protocol/sse protocol/systemone
		upstream/anthropic upstream/antigravity upstream/gemini upstream/grok upstream/openai upstream/qoder`
	gatewayServices = "apikey billing egress egress/provider modelcatalog moderation ops provider provider/provider routing scheduler"
)

var (
	// Core-to-core edges do not grant access to the target's implementations.
	coreDependencies = map[string]string{
		"apikey":             "billing identity routing team",
		"creative":           "billing modelcatalog routing scheduler usage",
		"identity":           "billing",
		"moderation":         "egress",
		"ops":                "apikey provider scheduler",
		"ops/maintenance":    "idempotency",
		"payment":            "billing",
		"provider":           "billing egress usage",
		"requestlog":         "usage",
		"routing":            "modelcatalog provider",
		"scheduler":          "provider routing",
		"team":               "billing identity",
		"usage":              "billing",
		"settings/composite": settingsParticipants,

		// Execution flows own their dependencies independently of the gateway root.
		"gateway/admission":    "apikey billing routing scheduler",
		"gateway/audio":        "provider",
		"gateway/completion":   "billing routing usage",
		"gateway/conversation": "provider scheduler",
		"gateway/counting":     "scheduler",

		"gateway/inference":      "provider scheduler",
		"gateway/errorpolicy":    "egress",
		"gateway/failover":       "provider routing scheduler",
		"gateway/generation":     "provider scheduler",
		"gateway/image":          "modelcatalog routing",
		"gateway/modeltrace":     "routing",
		"gateway/moderationflow": "apikey moderation ops usage",
		"gateway/realtime":       "provider",
		"gateway/requeststate":   "provider routing",

		"gateway/searchtools": "scheduler search",
		"gateway/session":     "scheduler",
		"gateway/systemone":   "provider",
		"gateway/tierpolicy":  "apikey routing",
		"gateway/video":       "scheduler",
		"gateway/ws":          "billing moderation provider routing scheduler",
	}

	// Role capabilities are independent of individual module collaborations.
	roleImports = map[string]string{
		"http":     "server/httpx server/adminapi server/clientip identity/httpapi/authctx",
		"postgres": "infra/postgres/...",
		"redis":    "infra/redis/...",
		"provider": "infra/httpclient/...",
	}

	// Production access to technical services, wire formats and other modules'
	// APIs is scoped to the source role. Test-only access never flows back.
	packageImports = map[string]dependencySet{
		"gateway/systemone/httpapi":     {Production: "apikey apikey/httpapi billing egress egress/provider infra/httpclient moderation ops protocol protocol/openai protocol/systemone provider provider/provider routing upstream upstream/jev", Tests: "billing/testkit identity scheduler"},
		"gateway/searchtools/httpapi":   {Production: "apikey apikey/httpapi billing moderation protocol/wirejson provider scheduler upstream/grok", Tests: "identity modelcatalog/provider routing"},
		"gateway/realtime/httpapi":      {Production: "apikey apikey/httpapi egress provider upstream upstream/grok", Tests: "billing routing scheduler"},
		"gateway/inference/httpapi":     {Production: "apikey apikey/httpapi billing egress protocol/wirejson provider routing", Tests: "identity scheduler"},
		"gateway/generation/httpapi":    {Production: "apikey apikey/httpapi billing egress moderation protocol protocol/ir provider routing scheduler upstream upstream/grok upstream/openai", Tests: "billing/testkit"},
		"gateway/deepseektools/httpapi": {Production: "apikey apikey/httpapi billing egress egress/provider infra/httpclient infra/httpclient/tlsfingerprint moderation ops protocol provider provider/provider scheduler upstream upstream/deepseek"},
		"gateway/audio/httpapi":         {Production: "apikey apikey/httpapi billing egress moderation protocol/wirejson provider", Tests: ""},
		"gateway/counting/httpapi":      {Production: "apikey apikey/httpapi billing egress protocol protocol/convert protocol/ir protocol/openai protocol/wirejson provider routing scheduler upstream upstream/gemini usage", Tests: "identity infra/httpclient infra/httpclient/tlsfingerprint provider/provider"},
		"gateway/conversation/httpapi":  {Production: "apikey apikey/httpapi billing egress moderation ops protocol protocol/codec/generatecontent protocol/gemini protocol/ir protocol/openai protocol/wirejson provider routing scheduler upstream upstream/openai usage", Tests: "billing/testkit identity upstream/anthropic"},
		"apikey":                        {Production: "protocol", Tests: "config creative scheduler"},
		"apikey/httpapi":                {Production: "billing idempotency/httpapi identity routing team", Tests: "routing/httpapi/dto"},
		"apikey/postgres":               {Production: "billing identity routing team"},
		"apikey/testkit":                {Production: "billing config identity routing"},
		"audit/httpapi":                 {Production: "identity/httpapi"},
		"backup":                        {Tests: "infra/postgres"},
		"backup/httpapi":                {Tests: "identity"},
		"billing":                       {Tests: "gateway/provider/modelidentity modelcatalog/provider routing routing/testkit server/httpx testutil/sqlite upstream/grok"},
		"billing/httpapi":               {Production: "audit/httpapi idempotency/httpapi"},
		"billing/postgres":              {Tests: "testutil/sqlite"},
		"billing/testkit":               {Production: "gateway/provider gateway/provider/capture gateway/provider/modelidentity modelcatalog/provider routing routing/testkit"},
		"creative":                      {Production: "gateway/image protocol protocol/codec/images upstream", Tests: "apikey billing/testkit config gateway/completion gateway/provider/modelidentity identity modelcatalog/testkit moderation provider provider/provider"},
		"creative/httpapi":              {Production: "gateway/image"},
		"creative/postgres":             {Production: "billing", Tests: "gateway/image"},
		"creative/provider":             {Production: "routing", Tests: "gateway/image"},
		"creative/rediscache":           {Production: "gateway/image"},
		"egress":                        {Tests: "billing"},
		"egress/httpapi":                {Production: "idempotency/httpapi provider/transfer", Tests: "billing"},
		"identity":                      {Tests: "billing/postgres config notification notification/smtp promotion scheduler site"},
		"identity/httpapi":              {Production: "billing billing/httpapi/dto idempotency/httpapi", Tests: "apikey apikey/httpapi/dto config gateway gateway/admission routing routing/httpapi/dto settings"},
		"identity/postgres":             {Production: "billing team"},
		"identity/testkit":              {Production: "config gateway/admission promotion settings site"},
		"mcp/httpapi":                   {Production: "audit identity identity/httpapi identity/provider", Tests: "infra/crypto testutil/postgrescontainer"},
		"modelcatalog/provider":         {Tests: "billing gateway/provider/modelidentity upstream/grok"},
		"moderation":                    {Production: "upstream", Tests: "upstream/openai"},
		"moderation/postgres":           {Tests: "identity/postgres"},
		"notification/testkit":          {Production: "settings"},
		"ops":                           {Production: "infra/lease settings/preaggregation", Tests: "notification notification/smtp notification/testkit server/httpx"},
		"ops/httpapi":                   {Production: "idempotency idempotency/httpapi server/middleware", Tests: "settings"},
		"ops/postgres":                  {Production: "idempotency", Tests: "testutil/rediscontainer"},
		"ops/provider":                  {Tests: "settings"},
		"payment/httpapi":               {Production: "billing billing/httpapi idempotency/httpapi identity identity/httpapi"},
		"payment/postgres":              {Tests: "billing billing/postgres settings testutil/sqlite"},
		"payment/provider":              {Tests: "billing"},
		"payment/testkit":               {Production: "billing billing/postgres promotion"},
		"plugin":                        {Tests: "infra/crypto"},
		"plugin/httpapi":                {Tests: "identity"},
		"promotion/httpapi":             {Production: "idempotency/httpapi identity identity/httpapi/dto"},
		"promotion/postgres":            {Production: "billing identity"},
		"provider": {
			Production: "infra/lease protocol protocol/anthropic protocol/gemini protocol/google protocol/grok protocol/openai",
			Tests:      "config infra/timingwheel modelcatalog ops routing server/httpx upstream/antigravity upstream/grok upstream/openai",
		},
		"provider/httpapi": {
			Production: "idempotency idempotency/httpapi protocol/openai protocol/systemone routing usage",
			Tests: `billing egress egress/provider gateway gateway/failover idempotency/testkit infra/httpclient/tlsfingerprint modelcatalog
			protocol protocol/anthropic protocol/grok routing/provider upstream upstream/anthropic upstream/antigravity upstream/grok upstream/openai upstream/qoder`,
		},
		"provider/postgres": {Production: "billing egress"},
		"provider/provider": {
			Production: `billing egress egress/provider modelcatalog protocol protocol/anthropic protocol/convert protocol/gemini protocol/google protocol/grok protocol/ir protocol/openai
			protocol/qoder protocol/sse protocol/systemone routing scheduler upstream upstream/anthropic upstream/anthropic/oauth upstream/antigravity
			upstream/bedrock upstream/deepseek upstream/gemini upstream/gemini/codeassist upstream/grok upstream/jev upstream/kimi upstream/minimax
			upstream/ollama upstream/openai upstream/opencode upstream/qoder upstream/usagecontract upstream/usageprovider upstream/vertex upstream/zhipu usage`,
			Tests: "gateway gateway/failover gateway/requeststate gateway/session infra/lease modelcatalog/testkit server/httpx settings",
		},
		"routing":                 {Production: "protocol", Tests: "apikey billing billing/testkit gateway/provider gateway/provider/catalogue gateway/provider/modelidentity modelcatalog/provider modelcatalog/testkit protocol/openai provider/provider scheduler server/httpx"},
		"routing/httpapi":         {Production: "apikey/httpapi/dto billing idempotency idempotency/httpapi modelcatalog protocol provider", Tests: "apikey idempotency/testkit"},
		"routing/postgres":        {Tests: "modelcatalog"},
		"routing/provider":        {Production: "modelcatalog"},
		"scheduler/rediscache":    {Production: "egress provider", Tests: "billing protocol protocol/openai provider/provider"},
		"search/provider":         {Tests: "testutil/rediscontainer"},
		"settings/preaggregation": {Tests: "ops"},
		"settings/composite":      {Production: "gateway/promptpolicy gateway/ws server/runtimeconfig"},
		"settings/httpapi":        {Production: "billing billing/httpapi creative gateway/promptpolicy identity identity/authconfig identity/httpapi identity/httpapi/dto notification payment promotion provider site site/httpapi/dto usage", Tests: "ops"},
		"settings/testkit": {Production: `billing config gateway gateway/admission gateway/promptpolicy gateway/testkit identity identity/provider promotion provider
			scheduler server/runtimeconfig site team upstream/anthropic upstream/antigravity upstream/grok usage`},
		"team":          {Tests: "apikey notification notification/smtp notification/testkit site"},
		"team/postgres": {Production: "billing", Tests: "apikey/postgres billing/postgres"},
		"usage":         {Production: "settings/preaggregation", Tests: "infra/timingwheel"},
		"usage/httpapi": {Production: "apikey billing idempotency/httpapi ops", Tests: "gateway/httpapi identity routing settings"},
		"usage/postgres": {
			Production: "apikey billing identity provider settings/preaggregation team",
			Tests:      "audit billing/postgres ops routing testutil/rediscontainer",
		},

		"gateway/modeldisplay/httpapi": {Production: "apikey billing routing modelcatalog protocol protocol/gemini protocol/openai protocol/grok upstream/gemini upstream/openai", Tests: "identity modelcatalog/provider provider/modelrules"},
		"gateway/admin/httpapi":        {Production: "egress server/adminapi", Tests: "settings settings/testkit"},
		"gateway/httpapi": {
			Production: gatewayWire + " " + gatewayServices + " apikey/httpapi infra/httpclient/... upstream/deepseek upstream/jev upstream/openai/ws/... usage",
			Tests:      "billing/testkit identity modelcatalog/provider protocol/testkit server/middleware settings settings/testkit team upstream/grok/testkit upstream/ollama",
		},
		"gateway/ws/httpapi": {
			Production: gatewayWire + " " + gatewayServices + " apikey/httpapi infra/httpclient/... upstream/deepseek upstream/jev upstream/openai/ws/... usage",
			Tests:      "billing/testkit identity modelcatalog/provider protocol/testkit server/middleware settings settings/testkit team upstream/grok/testkit upstream/ollama",
		},
		"gateway/httpapi/testkit": {Production: "scheduler protocol"},
		"gateway/provider": {
			Production: gatewayWire + " " + gatewayServices + " identity search settings protocol/qoder upstream/bedrock upstream/gemini/codeassist upstream/ollama upstream/opencode upstream/vertex",
			Tests:      "billing/testkit config infra/timingwheel modelcatalog/provider protocol/testkit routing/testkit scheduler/rediscache scheduler/rediscache/codec search/provider server/httpx settings/testkit team usage",
		},
		"gateway/testkit": {Production: `billing billing/testkit identity infra/timingwheel modelcatalog/testkit moderation ops provider provider/provider provider/qodermodel
		routing search settings upstream/antigravity upstream/grok upstream/qoder usage`},
		"gateway/admission":     {Tests: "identity"},
		"gateway/completion":    {Tests: "billing/testkit identity modelcatalog/provider routing/testkit"},
		"gateway/conversation":  {Production: "protocol/sse"},
		"gateway/image":         {Production: "protocol/codec/images"},
		"gateway/session":       {Production: "protocol/grok", Tests: "protocol/sse"},
		"gateway/tokenestimate": {Tests: "protocol/testkit"},
		"gateway/video":         {Tests: "testutil/rediscontainer"},
	}
)

// businessImport evaluates ordinary modules after the global and adapter
// prohibitions. Dedicated leaf and platform policies never reach this code.
func (l location) businessImport(target string) bool {
	owner := strings.TrimPrefix(l.module, "internal/")
	dir := strings.TrimPrefix(l.dir, "internal/")
	if within(target, l.module) {
		return true
	}
	if within(target, "ent") {
		return l.role == "postgres" || dir == "identity/testkit" || dir == "payment/testkit" || l.test && dir == "billing"
	}
	if target == "migrations" {
		return l.test && l.role == "postgres"
	}
	if within(target, "plugin-sdk/go") {
		return owner == "plugin" && (l.role == "provider" || matches("plugin-sdk/go/manifest plugin-sdk/go/index plugin-sdk/go/pluginpb/v1", target))
	}
	dep, ok := strings.CutPrefix(target, "internal/")
	if !ok {
		return false
	}
	scope := l.businessScope(owner, dir)
	if l.role == "core" && listed(businessModules, dep) {
		// A role grant or a shared value declaration cannot open a core-to-core edge.
		if listed(coreDependencies[scope], dep) || dep == "settings" && listed(settingsParticipants, owner) {
			return true
		}
		if !l.test {
			return false
		}
	}
	if matches("pkg/ infra/telemetry/...", dep) || listed(sharedContracts, dep) || matches(roleImports[l.role], dep) {
		return true
	}
	if l.test && (dep == "testutil/assertion" || l.role == "postgres" && dep == "testutil/postgrescontainer" || l.role == "redis" && dep == "testutil/rediscontainer") {
		return true
	}
	if owner == "gateway" && l.role == "core" && (listed(gatewayFormats, dep) || l.test && listed("apikey billing provider routing scheduler", dep)) {
		return true
	}
	return packageImports[scope].allows(dep, l.test)
}

// Helpers inherit their owning role, never an unrelated role's fallback.
// Independent use cases have a narrower scope than the module root.
func (l location) businessScope(owner, dir string) string {
	if l.role == "fixture" || dir == owner {
		return dir
	}
	if op := gatewayHTTPBusiness(l.dir); op != "" {
		return "gateway/" + op + "/httpapi"
	}
	if l.role == "core" && owner != "gateway" && owner != "settings" && !within(dir, "ops/maintenance") {
		return owner
	}
	child, _, _ := strings.Cut(strings.TrimPrefix(dir, owner+"/"), "/")
	return owner + "/" + child
}
