package architecture

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// exceptions_test.go checks that narrow grants are necessary, consumed and
// inaccessible to other files in the same package or its descendants.

func TestFilePermissionsHaveConsumers(t *testing.T) {
	files := backendSources(t)
	used := map[string]map[string]bool{}
	for _, f := range files {
		if _, ok := filePermissions[f.Path]; !ok {
			continue
		}
		used[f.Path] = map[string]bool{}
		for _, imp := range f.Imports {
			used[f.Path][strings.TrimPrefix(imp.Path, modulePath+"/")] = true
		}
	}
	roots, err := standardRoots()
	if err != nil {
		t.Fatal(err)
	}
	for file, targets := range filePermissions {
		name := "neighbor.go"
		if strings.HasSuffix(file, "_test.go") {
			name = "neighbor_test.go"
		}
		dir := path.Dir(file)
		for target := range strings.FieldsSeq(targets) {
			if !used[file][target] {
				t.Errorf("unused file grant: %s -> %s", file, target)
			}
			if strings.HasPrefix(target, "internal/") {
				target = modulePath + "/" + target
			}
			root, _, _ := strings.Cut(target, "/")
			for _, neighbor := range []string{path.Join(dir, name), path.Join(dir, "other", name)} {
				if locate(neighbor).reject(target, roots[root]) == "" {
					t.Errorf("permission leaked to %s -> %s", neighbor, target)
				}
			}
		}
	}
}

func TestMigrationImportsRequireIntegration(t *testing.T) {
	for _, tc := range []struct {
		file, tag string
		allow     bool
	}{
		{"new_test.go", "integration", true},
		{"new_integration_test.go", "integration && !windows", true},
		{"new_integration_test.go", "integration || windows", false},
		{"new_integration_test.go", "integration && !integration", false},
		{"new_integration_test.go", "", false},
		{"helpers_test.go", "", false},
		{"other/child_test.go", "integration", false},
		{"new.go", "integration", false},
	} {
		t.Run(tc.file+"/"+tc.tag, func(t *testing.T) {
			root := t.TempDir()
			filename := filepath.Join(root, "migrations", tc.file)
			if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
				t.Fatal(err)
			}
			text := `package migrations
import (
 _ "` + modulePath + `/internal/infra/postgres"
 _ "github.com/lib/pq"
 _ "github.com/testcontainers/testcontainers-go/modules/postgres"
)
`
			if tc.tag != "" {
				text = "//go:build " + tc.tag + "\n\n" + text
			}
			if err := os.WriteFile(filename, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			files, err := scan(root)
			if err != nil {
				t.Fatal(err)
			}
			got, err := check(files)
			if err != nil {
				t.Fatal(err)
			}
			want := 3
			if tc.allow {
				want = 0
			}
			if len(got) != want {
				t.Errorf("expected %d rejections, got %+v", want, got)
			}
		})
	}
}

func TestPackageGrants(t *testing.T) {
	for _, tc := range []struct {
		file, target       string
		integration, allow bool
	}{
		{"internal/upstream/anthropic/stream_reader.go", "internal/protocol/sse", false, true},
		{"internal/upstream/anthropic/stream_reader.go", "internal/protocol/convert", false, false},
		{"internal/upstream/anthropic/response_converted.go", "internal/protocol/convert/private", false, false},
		{"internal/upstream/anthropic/renamed_test.go", "internal/protocol/ir", false, true},
		{"internal/upstream/anthropic/other/new_test.go", "internal/protocol/ir", false, false},
		{"internal/gateway/testkit/example.go", "internal/modelcatalog/testkit", false, true},
		{"internal/gateway/provider/images/split_test.go", "internal/modelcatalog/testkit", false, true},
		{"internal/gateway/provider/images/split.go", "internal/modelcatalog/testkit", false, false},
		{"internal/gateway/provider/images/child/split_test.go", "internal/modelcatalog/testkit", false, false},
		{"internal/gateway/provider/images/split.go", "internal/modelcatalog", false, true},
		{"internal/gateway/video/split_test.go", "internal/gateway/rediscache", false, false},
		{"internal/gateway/video/split_test.go", "internal/gateway/rediscache", true, true},
		{"internal/gateway/completion/other_test.go", "internal/gateway/provider", false, true},
		{"internal/gateway/completion/other_test.go", "internal/gateway/provider/responses", false, false},
		{"internal/ops/rediscache/extra_test.go", "internal/testutil/rediscontainer", false, false},
		{"internal/ops/rediscache/extra_test.go", "internal/testutil/rediscontainer", true, true},
		{"internal/ops/rediscache/extra.go", "internal/testutil/rediscontainer", false, false},
		{"internal/identity/postgres/extra_test.go", "internal/infra/crypto", false, false},
		{"internal/identity/postgres/extra_test.go", "internal/infra/crypto", true, true},
		{"internal/mcp/httpapi/extra_test.go", "ent/runtime", true, true},
		{"internal/mcp/httpapi/extra_test.go", "ent/runtime", false, false},
		{"internal/mcp/httpapi/extra_test.go", "ent/user", true, false},
		{"internal/apikey/postgres/key_store.go", "internal/identity/postgres", false, false},
		{"internal/apikey/postgres/key_store.go", "internal/billing/postgres/other", false, false},
		{"internal/usage/postgres/other.go", "internal/billing/postgres", false, false},
		{"internal/usage/postgres/other_test.go", "internal/billing/postgres", false, true},
		{"internal/gateway/httpapi/contract/new.go", "internal/gateway/rediscache", false, false},
		{"internal/gateway/provider/images/more.go", "internal/gateway/provider/images/testkit", false, false},
	} {
		l := locate(tc.file)
		l.integration = tc.integration
		reason := l.reject(modulePath+"/"+tc.target, false)
		if (reason == "") != tc.allow {
			t.Errorf("%s -> %s (integration=%t): want allow=%v, reason=%q", tc.file, tc.target, tc.integration, tc.allow, reason)
		}
	}
}
