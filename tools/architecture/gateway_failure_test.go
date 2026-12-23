package architecture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// gateway_failure_test.go checks the boundary between protocol evidence,
// recovery, monitoring and public display across ordinary and tagged files.

// TestGatewayFailureOwnership rejects policy calls that would let an output
// projection make a second recovery decision or rematch a truncated log.
func TestGatewayFailureOwnership(t *testing.T) {
	for _, src := range backendSources(t) {
		if strings.HasSuffix(src.Path, "_test.go") {
			continue
		}
		monitor := strings.HasPrefix(src.Path, "internal/ops/") || (strings.HasPrefix(src.Path, "internal/gateway/") && strings.HasPrefix(filepath.Base(src.Path), "ops_"))
		recovery := strings.HasPrefix(src.Path, "internal/gateway/failover/")
		if !monitor && !recovery {
			continue
		}
		fs := token.NewFileSet()
		f, err := parser.ParseFile(fs, filepath.Join("../../backend", src.Path), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch selector.Sel.Name {
			case "MatchRule", "ResolveResponse", "ClassifyStreamFailure", "MessagesEventStatus", "ExplicitFailureStatus":
				t.Errorf("%s: %s must consume the dispatch decision", fs.Position(call.Pos()), selector.Sel.Name)
			}
			return true
		})
	}
}
