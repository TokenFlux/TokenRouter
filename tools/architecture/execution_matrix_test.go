package architecture

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExecutionEvidence checks real declarations across unit and integration
// build sets. Route coverage is lost when an owning test is renamed or removed,
// even if a snapshot still contains a plausible-looking test name.
func TestExecutionEvidence(t *testing.T) {
	root := filepath.Join("..", "..", "backend", "internal")
	matrix, err := os.Open(filepath.Join(root, "app", "testdata", "golden", "execution_matrix.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer matrix.Close()
	required := map[string]string{}
	aux := map[string]string{
		"/messages/count_tokens":                "TestCountTokensAttemptBoundaries",
		"/responses/input_tokens":               "TestOpenAIResponsesInputTokensContinuation",
		"Gemini :countTokens":                   "TestForwardConvertedGeminiCountTokens_OpenAIAndAnthropicUpstreams",
		"native_compaction_v2":                  "TestOpenAIGatewayService_SelectProviderWithScheduler_NativeCompactionV2Mode",
		"http_continuation":                     "TestOpenAIResponses_RejectsHTTPContinuationOwnedByAnotherUser",
		"responses_image_tools":                 "TestOpenAIGatewayServiceForward_ProviderPolicyStripsExplicitImageTool",
		"/models, /usage":                       "TestProtocolLabRouterEndpointsAndCache",
		"video status/content":                  "TestVideoTasksRedisOwnershipAndCompletion",
		"Live sideband":                         "TestLiveSidebandRewritesEachSessionModelAndRestoresResponse",
		"custom voice read/update/delete/audio": "TestBuildGrokVoiceURL_EncodesCustomVoicePathSegments",
	}
	scanner := bufio.NewScanner(matrix)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		switch {
		case len(fields) == 3:
			name, ok := aux[fields[0]]
			if !ok {
				t.Fatalf("no evidence for auxiliary operation %s", fields[0])
			}
			required[fields[0]] = name
			delete(aux, fields[0])
		case len(fields) == 7 && fields[6] != "native" && fields[6] != "converted":
			required[fields[0]] = fields[6]
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(aux) != 0 || len(required) != 37 {
		t.Fatalf("unexpected protocol coverage count %d, missing %v", len(required), aux)
	}
	found := make(map[string]bool)
	for _, dir := range []string{"app", "gateway", "upstream"} {
		err = filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil && strings.HasPrefix(fn.Name.Name, "Test") {
					found[fn.Name.Name] = true
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for operation, name := range required {
		if !found[name] {
			t.Errorf("%s references missing scenario %q", operation, name)
		}
	}
}
