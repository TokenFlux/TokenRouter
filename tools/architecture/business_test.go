package architecture

import "testing"

// business_test.go checks that contracts and implementation permissions
// propagate only to their intended callers.

func TestBusinessDirections(t *testing.T) {
	for _, tc := range []struct {
		dir, target string
		allow       bool
	}{
		{"site", "notification/contract", true},
		{"site", "notification/contract/private", false},
		{"site", "billing/pricing", true},
		{"site", "billing/httpapi/dto", false},
		{"site", "gateway/execution", false},
		{"plugin", "pkg/locale", true},
		{"plugin/provider", "pkg/locale", true},
		{"plugin", "server/runtimeconfig", false},
		{"plugin", "server/unknown", false},
		{"plugin/provider", "server", false},
		{"plugin/provider", "server/runtimeconfig", false},
		{"plugin/provider", "server/unknown", false},
		{"creative/httpapi", "provider", false},
		{"provider/postgres", "identity/httpapi/authctx", false},
		{"provider/httpapi", "identity/httpapi/authctx", true},
		{"ops", "notification", false},
		{"ops", "notification/smtp", false},
		{"routing", "billing/pricing", true},
		{"routing", "billing", false},
		{"routing/httpapi", "billing", true},
		{"routing/postgres", "billing", false},
		{"routing", "billing/postgres", false},
		{"team", "identity", true},
		{"identity", "team", false},
		{"identity/postgres", "team", true},
		{"team", "identity/provider", false},
		{"settings", "provider", false},
		{"settings", "server/runtimeconfig", false},
		{"settings/composite", "server/runtimeconfig", true},
		{"settings", "usage", false},
		{"settings/composite", "usage", true},
		{"settings/preaggregation", "usage", false},
		{"ops", "idempotency", false},
		{"ops/maintenance", "idempotency", true},
		{"ops/maintenance", "provider", false},
		{"ops", "provider", true},
		{"gateway", "billing", false},
		{"gateway/completion", "billing", true},
		{"gateway/completion", "gateway/ws/httpapi", false},
		{"app", "testutil", false},
		{"app", "gateway/testkit", false},
		{"gateway/httpapi", "gateway/session/testkit", false},
		{"gateway/provider", "modelcatalog/testkit", false},
		{"gateway/testkit", "provider/provider", true},
		{"upstream/grok", "upstream/grok/testkit", false},
		{"newmodule", "notification/contract", false},
	} {
		l := locate("internal/" + tc.dir + "/example.go")
		reason := l.reject(modulePath+"/internal/"+tc.target, false)
		if (reason == "") != tc.allow {
			t.Errorf("%s -> %s: want allow=%v, reason=%q", tc.dir, tc.target, tc.allow, reason)
		}
	}
}

// External clients cannot inherit the module's persistence or HTTP permissions.
func TestProviderIsolation(t *testing.T) {
	for _, file := range []string{"gateway/provider/images/example.go", "plugin/provider/example.go", "provider/provider/example_test.go"} {
		l := locate("internal/" + file)
		for _, target := range []string{"ent", "ent/account", "internal/infra/postgres", "internal/infra/postgres/more", "internal/identity/httpapi/authctx"} {
			if l.projectImport(target) == "" {
				t.Errorf("%s can import %s", file, target)
			}
		}
	}
}
