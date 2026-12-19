package postgres

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	"github.com/TokenFlux/TokenRouter/ent/group"
	keycore "github.com/TokenFlux/TokenRouter/internal/apikey"
)

// nonAuthGroupColumns lists Ent group columns intentionally excluded from
// GetByKeyForAuth because they are display metadata, audit/soft-delete columns,
// or scheduler/legacy fields absent from APIKeyAuthGroupSnapshot and unread on
// the authentication path. Full Key reads load these via groupEntityToKeyView.
var nonAuthGroupColumns = []string{
	group.FieldCreatedAt,
	group.FieldUpdatedAt,
	group.FieldDeletedAt,
	group.FieldLocalization,
	group.FieldDescription,
	group.FieldDuplicateOperationID,
	group.FieldDisplayBrand,
	group.FieldSortOrder,
	group.FieldAllowMessagesDispatch,
	group.FieldMcpXMLInject,
	group.FieldSupportedModelScopes,
	group.FieldDefaultMappedModel,
	group.FieldRequireOauthOnly,
	group.FieldRequirePrivacySet,
	group.FieldAvailabilityProbeConfig,
}

// TestKeyAuthGroupSelectFieldsCoversGroupSchema checks that every Ent group
// column is either projected by GetByKeyForAuth or explicitly classified as
// non-auth metadata, preventing DEFAULT TRUE policy columns and fallback links
// from silently inverting or disappearing when omitted.
func TestKeyAuthGroupSelectFieldsCoversGroupSchema(t *testing.T) {
	require.Contains(t, keyAuthGroupSelectFields, group.FieldOpenaiPersistentEnabled)
	require.Contains(t, keyAuthGroupSelectFields, group.FieldUnavailableFallbackGroupID)
	for _, col := range keyAuthGroupSelectFields {
		require.False(t, slices.Contains(nonAuthGroupColumns, col), "duplicate classification for %s", col)
	}
	combined := slices.Concat(keyAuthGroupSelectFields, nonAuthGroupColumns)
	require.ElementsMatch(t, group.Columns, combined)

	fallbackID := int64(42)
	view := authGroupEntityToKeyView(&dbent.Group{
		OpenaiPersistentEnabled:    true,
		UnavailableFallbackGroupID: &fallbackID,
	})
	require.True(t, view.AllowsOpenAIPersistent())
	require.NotNil(t, view.UnavailableFallbackGroupID)
	require.Equal(t, fallbackID, *view.UnavailableFallbackGroupID)
	require.False(t, authGroupEntityToKeyView(&dbent.Group{OpenaiPersistentEnabled: false}).AllowsOpenAIPersistent())
}

// TestKeyAuthGroupSelectFieldsMatchesAuthViewAndSnapshot verifies via AST and
// reflection that keyAuthGroupSelectFields covers every dbent.Group field read
// by authGroupEntityToKeyView, matches APIKeyAuthGroupSnapshot, and accounts
// for every extra field copied by groupEntityToKeyView for full reads.
func TestKeyAuthGroupSelectFieldsMatchesAuthViewAndSnapshot(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "key_view.go", nil, 0)
	require.NoError(t, err)

	entityFieldToColumn := entGroupFieldColumns(t)
	authReadCols := collectGroupParamColumns(t, file, "authGroupEntityToKeyView", entityFieldToColumn)
	require.ElementsMatch(t, authReadCols, keyAuthGroupSelectFields)

	extraReadCols := collectGroupParamColumns(t, file, "groupEntityToKeyView", entityFieldToColumn)
	expectedNonAuth := slices.Concat(extraReadCols, []string{group.FieldDeletedAt, group.FieldAllowMessagesDispatch})
	require.ElementsMatch(t, expectedNonAuth, nonAuthGroupColumns)

	snapshotCols := snapshotGroupColumns(t)
	require.ElementsMatch(t, snapshotCols, keyAuthGroupSelectFields)
}

func entGroupFieldColumns(t *testing.T) map[string]string {
	t.Helper()
	typ := reflect.TypeFor[dbent.Group]()
	out := make(map[string]string, typ.NumField())
	for field := range typ.Fields() {
		if !field.IsExported() || field.Name == "Edges" {
			continue
		}
		col, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		require.NotEmpty(t, col, "missing json column tag on dbent.Group.%s", field.Name)
		out[field.Name] = col
	}
	return out
}

func collectGroupParamColumns(t *testing.T, file *ast.File, funcName string, fieldToCol map[string]string) []string {
	t.Helper()
	var fn *ast.FuncDecl
	for _, decl := range file.Decls {
		if candidate, ok := decl.(*ast.FuncDecl); ok && candidate.Recv == nil && candidate.Name.Name == funcName {
			fn = candidate
			break
		}
	}
	require.NotNil(t, fn, "function %s not found in key_view.go", funcName)
	require.Len(t, fn.Type.Params.List, 1)
	require.Len(t, fn.Type.Params.List[0].Names, 1)
	paramName := fn.Type.Params.List[0].Names[0].Name

	seen := make(map[string]struct{})
	var cols []string
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		ident, ok := sel.X.(*ast.Ident)
		if !ok || ident.Name != paramName {
			return true
		}
		col, exists := fieldToCol[sel.Sel.Name]
		require.True(t, exists, "%s reads unknown dbent.Group field %s", funcName, sel.Sel.Name)
		if _, dup := seen[col]; !dup {
			seen[col] = struct{}{}
			cols = append(cols, col)
		}
		return true
	})
	return cols
}

func snapshotGroupColumns(t *testing.T) []string {
	t.Helper()
	typ := reflect.TypeFor[keycore.APIKeyAuthGroupSnapshot]()
	cols := make([]string, 0, typ.NumField())
	for field := range typ.Fields() {
		if !field.IsExported() {
			continue
		}
		col, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		require.NotEmpty(t, col, "missing json tag on APIKeyAuthGroupSnapshot.%s", field.Name)
		if col == "openai_persistent_disabled" {
			col = group.FieldOpenaiPersistentEnabled
		}
		cols = append(cols, col)
	}
	return cols
}
