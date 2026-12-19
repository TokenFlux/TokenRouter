package architecture

import (
	"slices"
	"strings"
	"testing"
)

// check_test.go protects package boundaries and stable file-level diagnostics.

func TestPackagePatterns(t *testing.T) {
	for _, tc := range []struct {
		pattern     string
		root, child bool
	}{
		{"internal/pkg", true, false},
		{"internal/pkg/", false, true},
		{"internal/pkg/...", true, true},
		{"", false, false},
	} {
		if matches(tc.pattern, "internal/pkg") != tc.root ||
			matches(tc.pattern, "internal/pkg/a/b") != tc.child ||
			matches(tc.pattern, "internal/pkgextra/a") {
			t.Errorf("unexpected path match for %q", tc.pattern)
		}
	}
}

func TestCheckDiagnostics(t *testing.T) {
	const target = modulePath + "/internal/infra/postgres"
	handler := source{Path: "internal/billing/httpapi/example.go", Imports: []importRef{{target, 18}, {target, 4}}}
	other := source{Path: "internal/creative/httpapi/example.go", Imports: []importRef{{target, 6}}}
	got, err := check([]source{other, handler, handler})
	if err != nil {
		t.Fatal(err)
	}
	want := []violation{
		{handler.Path, 4, target, "HTTP 层应通过业务用例访问存储"},
		{handler.Path, 18, target, "HTTP 层应通过业务用例访问存储"},
		{other.Path, 6, target, "HTTP 层应通过业务用例访问存储"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("diagnostics = %+v, want %+v", got, want)
	}
}

func TestUnregisteredImports(t *testing.T) {
	for _, target := range []string{modulePath + "extra/internal/billing", "golang.org/x/crypto/ssh", "unknown/client"} {
		got, err := check([]source{{Path: "internal/app/example.go", Imports: []importRef{{target, 3}}}})
		if err != nil || len(got) != 1 || !strings.Contains(got[0].Reason, "第三方库") {
			t.Errorf("unregistered import %s: %v %v", target, got, err)
		}
	}
}
