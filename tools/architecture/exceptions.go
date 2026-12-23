package architecture

// exceptions.go limits capabilities that would violate a package's normal
// boundary. Project paths are relative to the backend module. All paths are exact.

var (
	// These tests require real stores, SDK clients, or transaction participants.
	// Directory and build constraints both matter, even under migrations/.
	integrationImports = map[string]string{
		"internal/gateway/video":     "internal/gateway/rediscache",
		"internal/identity/postgres": "internal/infra/crypto",
		"internal/mcp/httpapi": `database/sql ent ent/runtime entgo.io/ent/dialect entgo.io/ent/dialect/sql
			github.com/modelcontextprotocol/go-sdk/auth github.com/modelcontextprotocol/go-sdk/oauthex internal/identity/postgres golang.org/x/oauth2`,
		"internal/usage/postgres": "internal/audit/postgres internal/ops/postgres",
		"migrations":              "internal/infra/postgres internal/testutil/postgrescontainer github.com/lib/pq github.com/testcontainers/testcontainers-go/modules/postgres",
	}

	// Keep these grants local to the test package; helper subpackages may have
	// different responsibilities even when they inherit the same adapter role.
	testImports = map[string]string{
		"internal/apikey":                           "internal/apikey/postgres",
		"internal/backup":                           "database/sql internal/backup/provider",
		"internal/billing":                          "internal/billing/postgres",
		"internal/gateway/completion":               "internal/gateway/provider internal/gateway/provider/capture internal/gateway/provider/modelidentity",
		"internal/gateway/httpapi/exchange":         "internal/modelcatalog/testkit",
		"internal/gateway/provider/catalogue":       "internal/modelcatalog/testkit",
		"internal/gateway/provider/grok":            "internal/modelcatalog/testkit",
		"internal/gateway/provider/modelinput":      "internal/modelcatalog/testkit",
		"internal/gateway/provider/generatecontent": "internal/modelcatalog/testkit",
		"internal/gateway/provider/images":          "internal/modelcatalog/testkit",
		"internal/gateway/provider/selection":       "internal/modelcatalog/testkit",
		"internal/gateway/ws/httpapi":               "internal/modelcatalog/testkit",
		"internal/identity":                         "internal/identity/postgres internal/identity/provider",
		"internal/identity/provider":                "golang.org/x/crypto/bcrypt",
		"internal/infra/httpclient":                 "github.com/imroc/req/v3 github.com/tidwall/gjson",
		"internal/moderation":                       "database/sql internal/moderation/provider",
		"internal/notification":                     "internal/notification/smtp",
		"internal/ops/maintenance":                  "internal/ops/provider",
		"internal/pkg/requestcontext":               "testing/synctest",
		"internal/protocol/systemone":               "math/rand/v2 runtime",
		"internal/provider":                         "internal/provider/provider",
		"internal/provider/httpapi":                 "github.com/tidwall/gjson internal/modelcatalog/testkit",
		"internal/provider/provider":                "github.com/tidwall/gjson github.com/imroc/req/v3",
		"internal/routing":                          "internal/routing/provider",
		"internal/routing/httpapi":                  "github.com/tidwall/gjson",
		"internal/search":                           "internal/search/provider",
		"internal/server/middleware":                "internal/protocol/systemone github.com/tidwall/gjson",
		"internal/upstream/anthropic":               "github.com/imroc/req/v3 internal/protocol/convert internal/protocol/ir",
		"internal/usage/httpapi/admin":              "database/sql",
	}

	// A grant must be consumed by that exact file. Avoid granting the same
	// import through a broader rule: the neighboring-file tests check this.
	filePermissions = map[string]string{
		// Only the setup entry point may start the minimal bootstrap process.
		"internal/setup/setup.go": "internal/app/bootstrap",
		// The logging bridge alone redirects legacy standard log output.
		"internal/infra/telemetry/logging/logger.go": "log",
		// Explicit I/O exceptions in otherwise pure packages.
		"internal/protocol/codec/images/request_encode.go":     "mime/multipart",
		"internal/protocol/systemone/payload.go":               "mime mime/multipart",
		"internal/protocol/systemone/payload_test.go":          "mime/multipart",
		"internal/pkg/locale/locale.go":                        "embed golang.org/x/text/language",
		"internal/pkg/locale/errors.go":                        "embed",
		"internal/gateway/clientmeta/claude_validator_test.go": "net/http net/http/httptest os",
		"internal/upstream/internal/delivery/delivery.go":      "net/http",
		"internal/upstream/internal/delivery/delivery_test.go": "net/http",
		"internal/upstream/usagecontract/request.go":           "net/http",
		// Keep browser impersonation in the shared pool and two gated clients.
		"internal/app/provider_management.go":         "github.com/imroc/req/v3",
		"internal/infra/httpclient/pool.go":           "github.com/imroc/req/v3",
		"internal/infra/httpclient/req_pool.go":       "github.com/imroc/req/v3",
		"internal/upstream/anthropic/oauth_client.go": "github.com/imroc/req/v3",
		"internal/upstream/openai/privacy_client.go":  "github.com/imroc/req/v3",
		// MCP client registration owns secret hashing in this adapter.
		"internal/identity/provider/mcp_oauth_clients.go": "golang.org/x/crypto/bcrypt",
		// Only telemetry, moderation input and streaming probes inspect raw JSON outside wire layers.
		"internal/infra/telemetry/timing/events.go":            "github.com/tidwall/gjson",
		"internal/infra/telemetry/timing/performance.go":       "github.com/tidwall/gjson",
		"internal/moderation/cyber.go":                         "github.com/tidwall/gjson",
		"internal/moderation/input.go":                         "github.com/tidwall/gjson",
		"internal/provider/provider/system_usage_stream.go":    "github.com/tidwall/gjson",
		"internal/provider/provider/system_usage_transport.go": "github.com/tidwall/gjson",
		"internal/provider/provider/upstream_health.go":        "github.com/tidwall/gjson",
		// Image bounds and converted response handling each have a single owner.
		"internal/upstream/image_bytes.go":                  "golang.org/x/image/webp",
		"internal/upstream/anthropic/response_converted.go": "internal/protocol/convert",
		// Observations can carry native evidence without coupling the execution contract to a transport.
		"internal/gateway/execution/observation.go": "internal/infra/telemetry internal/infra/telemetry/timing internal/protocol/openai",
		"internal/gateway/execution/result.go":      "internal/infra/telemetry internal/infra/telemetry/timing",
		// Cross-store participants use a specific connection or shared session.
		"internal/apikey/postgres/key_store.go":    "internal/billing/postgres internal/usage/postgres/query",
		"internal/gateway/rediscache/session.go":   "internal/scheduler/rediscache",
		"internal/identity/postgres/auth_state.go": "internal/billing/postgres",
		"internal/identity/postgres/user_repo.go":  "internal/billing/postgres internal/usage/postgres/query",
		"internal/team/postgres/team.go":           "internal/usage/postgres/query",
		"internal/usage/postgres/support.go":       "internal/apikey/postgres internal/billing/postgres internal/identity/postgres internal/routing/postgres",
	}
)
