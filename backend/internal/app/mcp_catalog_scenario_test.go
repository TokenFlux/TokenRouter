package app

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	mcphttp "github.com/TokenFlux/TokenRouter/internal/mcp/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/server"
	"github.com/TokenFlux/TokenRouter/internal/server/adminapi"
	"github.com/TokenFlux/TokenRouter/internal/server/middleware"
	sitehttp "github.com/TokenFlux/TokenRouter/internal/site/httpapi"
)

// mcp_catalog_scenario_test.go guards the mounted MCP management catalogue
// against drift across backend handlers, schema reflection, and frontend
// administration screens. It covers route assembly in http_routes_admin.go,
// request_log.go, mcp.go, server/adminapi/schema.go, every module's
// management_operations.go, frontend/src/router/routes/admin.ts, and
// frontend/src/i18n/locales/{zh,en}/admin/mcp.ts.
//
// Mounting the real router ensures tests validate the exact operation set
// published at startup. The AST query verifier walks each registered handler
// and its same-package helpers so missing or stale query parameters fail CI
// without requiring a running database or live HTTP calls.

const (
	// opaqueCustomSchemaDescription is the fallback emitted by adminapi when a
	// custom JSON unmarshaler does not implement JSONSchemaDefinition.
	opaqueCustomSchemaDescription = "Custom JSON value interpreted and validated by the HTTP handler."
)

var (
	// retiredQueryRejections lists query parameters that handlers read solely to
	// return a retired-field validation error rather than accepting them as inputs.
	retiredQueryRejections = map[string]map[string]bool{
		"groups.all.list":                    {"platform": true},
		"groups.list":                        {"platform": true},
		"groups.models_list_candidates.list": {"platform": true},
	}

	// adminRoutePathPattern extracts literal route paths declared in admin.ts.
	adminRoutePathPattern = regexp.MustCompile(`path:\s*'([^']+)'`)
	// mcpModuleKeyPattern extracts object keys inside the admin.mcp.modules block.
	mcpModuleKeyPattern = regexp.MustCompile(`(?m)^\s*(?:'([^']+)'|([a-zA-Z0-9_-]+)):\s*'`)
)

// astPackageIndex retains parsed function declarations and operation definitions
// inside one backend Go package for static query-parameter verification.
type astPackageIndex struct {
	funcs         map[string]*ast.FuncDecl     // top-level functions and Type.Method declarations
	structs       map[string]map[string]string // struct name -> field name -> field type name
	opIDs         map[string]map[string]string // map variable name -> map key -> operation ID
	registrations []astHandlerRegistration     // adminapi.Register calls discovered in this package
}

// astHandlerRegistration pairs one registered operation ID with the handler
// function or receiver-qualified method wired through adminapi.Register.
type astHandlerRegistration struct {
	operationID string // stable catalog operation identifier
	handlerKey  string // function name or ReceiverType.MethodName
	file        string // source file containing the registration
}

// astQueryUsage summarizes static query reads discovered by traversing one
// handler call graph inside its package.
type astQueryUsage struct {
	keys    map[string]bool // literal query parameter names read from gin.Context
	dynamic bool            // handler iterates raw URL query parameters
}

// TestMCPCatalogMatchesFrontendRoutesAndLocales checks every mounted MCP
// operation against the real frontend administrator router and locale files.
// Any BrowserPath pointing to a nonexistent route or any Module missing a
// Chinese or English display label fails before release.
func TestMCPCatalogMatchesFrontendRoutesAndLocales(t *testing.T) {
	catalog := mountedFullMCPCatalog(t)
	repoRoot := filepath.Join("..", "..", "..")

	adminRoutesRaw, err := os.ReadFile(filepath.Join(repoRoot, "frontend", "src", "router", "routes", "admin.ts"))
	require.NoError(t, err)
	validRoutes := map[string]bool{}
	for _, match := range adminRoutePathPattern.FindAllStringSubmatch(string(adminRoutesRaw), -1) {
		validRoutes[match[1]] = true
	}
	require.NotEmpty(t, validRoutes)

	zhModules := parseMCPModuleLocaleKeys(t, filepath.Join(repoRoot, "frontend", "src", "i18n", "locales", "zh", "admin", "mcp.ts"))
	enModules := parseMCPModuleLocaleKeys(t, filepath.Join(repoRoot, "frontend", "src", "i18n", "locales", "en", "admin", "mcp.ts"))

	var failures []string
	for _, op := range catalog.Operations() {
		if op.BrowserPath != "" {
			basePath, _, _ := strings.Cut(op.BrowserPath, "?")
			if !validRoutes[basePath] {
				failures = append(failures, op.ID+": unknown BrowserPath "+op.BrowserPath)
			}
		}
		if !zhModules[op.Module] {
			failures = append(failures, op.ID+": missing zh module label "+op.Module)
		}
		if !enModules[op.Module] {
			failures = append(failures, op.ID+": missing en module label "+op.Module)
		}
	}
	require.Empty(t, failures, strings.Join(failures, "\n"))
}

// TestMCPCatalogSchemasHaveNoOpaqueCustomTypes walks every mounted input schema
// to prevent custom json.Unmarshaler types from collapsing to empty schemas. It
// also verifies key dynamic configuration maps, pointer enums, and regex query
// patterns stay discoverable through describe_operation.
func TestMCPCatalogSchemasHaveNoOpaqueCustomTypes(t *testing.T) {
	catalog := mountedFullMCPCatalog(t)

	for _, op := range catalog.Operations() {
		assertNoOpaqueCustomSchema(t, op.ID, "input", schemaToMap(t, op.Input))
	}

	for _, groupOpID := range []string{"groups.create", "groups.update"} {
		op, ok := catalog.Get(groupOpID)
		require.True(t, ok, groupOpID)
		bodyProps := schemaProps(t, schemaProps(t, schemaToMap(t, op.Input))["body"])
		routingPolicy := unwrapNullableObjectMap(t, bodyProps["routing_policy"])
		featuresConfig := schemaMap(t, schemaProps(t, routingPolicy)["features_config"])
		metrics := schemaMap(t, schemaProps(t, featuresConfig)["marketplace_runtime_metrics"])
		metricProps := schemaProps(t, metrics)
		for _, key := range []string{"ttft", "tps", "cache_hit_rate", "avg_duration"} {
			prop := schemaMap(t, metricProps[key])
			require.Equal(t, "boolean", prop["type"], "%s marketplace_runtime_metrics.%s type", groupOpID, key)
		}
		featureProps := schemaProps(t, featuresConfig)
		for _, key := range []string{"hide_marketplace_max_discount", "hide_marketplace_rate_multiplier", "web_search_emulation", "bedrock_cc_compat"} {
			require.Contains(t, featureProps, key, "%s missing features_config.%s", groupOpID, key)
		}
	}

	assertPointerEnumContains(t, catalog, "groups.update", "scheduler_type", "basic", "advanced")
	assertPointerEnumContains(t, catalog, "announcements.update", "status", "draft", "active", "archived")
	assertPointerEnumContains(t, catalog, "announcements.update", "notify_mode", "silent", "popup")
	assertPointerEnumContains(t, catalog, "promo_codes.update", "status", "active", "disabled")

	usersList, ok := catalog.Get("users.list")
	require.True(t, ok)
	require.NoError(t, usersList.Validate(map[string]any{"query": map[string]any{"attr[7]": "enterprise"}}))
	require.Error(t, usersList.Validate(map[string]any{"query": map[string]any{"attr[0]": "invalid"}}))

	for _, providerOpID := range []string{"providers.create", "providers.update", "providers.bulk_update.create"} {
		op, ok := catalog.Get(providerOpID)
		require.True(t, ok, providerOpID)
		bodyProps := schemaProps(t, schemaProps(t, schemaToMap(t, op.Input))["body"])
		require.NotEmpty(t, schemaMap(t, bodyProps["credentials"])["description"], providerOpID)
		require.NotEmpty(t, schemaMap(t, bodyProps["extra"])["description"], providerOpID)
	}
	for _, paymentOpID := range []string{"payment.providers.create", "payment.providers.update", "payment.providers.test.create"} {
		op, ok := catalog.Get(paymentOpID)
		require.True(t, ok, paymentOpID)
		bodyProps := schemaProps(t, schemaProps(t, schemaToMap(t, op.Input))["body"])
		require.NotEmpty(t, schemaMap(t, bodyProps["config"])["description"], paymentOpID)
	}
	settingsUpdate, ok := catalog.Get("settings.update")
	require.True(t, ok)
	settingsBodyProps := schemaProps(t, schemaProps(t, schemaToMap(t, settingsUpdate.Input))["body"])
	require.NotEmpty(t, schemaMap(t, settingsBodyProps["responses_ws"])["description"])

	providersImport, ok := catalog.Get("providers.data.create")
	require.True(t, ok)
	require.NoError(t, providersImport.Validate(map[string]any{
		"body": map[string]any{
			"data": map[string]any{
				"type":      "tokenrouter-data",
				"version":   float64(2),
				"proxies":   []any{},
				"providers": []any{map[string]any{"name": "partial-missing-creds"}},
			},
		},
	}))

	paymentDraftTest, ok := catalog.Get("payment.providers.test.create")
	require.True(t, ok)
	require.NoError(t, paymentDraftTest.Validate(map[string]any{
		"body": map[string]any{"provider_key": "stripe"},
	}))
}

// TestMCPCatalogQueryParamsMatchHandlers statically compares query keys read by
// registered HTTP handlers against the query properties declared on each
// mounted MCP operation. Missing parameters fail because MCP rejects unknown
// query keys, and stale declared parameters fail to keep discovery accurate.
func TestMCPCatalogQueryParamsMatchHandlers(t *testing.T) {
	catalog := mountedFullMCPCatalog(t)
	internalRoot := filepath.Join("..")

	packages := scanHTTPPackages(t, internalRoot)
	var checked int
	var failures []string
	for _, pkg := range packages {
		for _, reg := range pkg.registrations {
			op, exists := catalog.Get(reg.operationID)
			if !exists {
				continue
			}
			fn := pkg.funcs[reg.handlerKey]
			if fn == nil {
				continue
			}
			checked++
			usage := collectHandlerQueryUsage(pkg, fn)
			querySchema := op.Input.Properties["query"]
			require.NotNil(t, querySchema, op.ID)

			declared := map[string]bool{}
			for name := range querySchema.Properties {
				if name == "timezone" {
					continue
				}
				declared[name] = true
			}

			retired := retiredQueryRejections[op.ID]
			for key := range usage.keys {
				if key == "timezone" || retired[key] {
					continue
				}
				if !declared[key] {
					failures = append(failures, op.ID+" ("+reg.file+"): missing declared query param "+key)
				}
			}
			if usage.dynamic && len(querySchema.PatternProperties) == 0 {
				failures = append(failures, op.ID+" ("+reg.file+"): reads dynamic URL query keys without PatternProperties")
			}

			if op.Alias != "" {
				continue
			}
			for key := range declared {
				if !usage.keys[key] {
					failures = append(failures, op.ID+" ("+reg.file+"): unused declared query param "+key+" in "+reg.handlerKey)
				}
			}
		}
	}
	slices.Sort(failures)
	require.Empty(t, failures, strings.Join(failures, "\n"))
	require.Greater(t, checked, 350, "expected AST query audit to verify the full mounted management surface")
}

// mountedFullMCPCatalog mounts all application, request-log, page, and MCP
// management routes onto a single Gin engine and seals their adminapi catalogue.
func mountedFullMCPCatalog(t *testing.T) *adminapi.Catalog {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	noop := func(c *gin.Context) { c.Next() }
	limiter := middleware.NewRateLimiter(nil)
	security := httpRouteSecurity{
		JWT:         inventoryJWT,
		Admin:       inventoryAdmin,
		Audit:       inventoryAudit,
		StepUp:      inventoryStepUp,
		BackendAuth: inventoryBackendAuth,
		BackendUser: inventoryBackendUser,
		Panel:       middleware.NewPanelRateLimiter(limiter, nil),
		AuthLimiter: limiter,
	}
	server.RegisterCommonRoutes(r)
	routeInventoryMount[authRouteMount](t, provideAuthRouteMount)(v1, security)
	routeInventoryMount[userRouteMount](t, provideUserRouteMount)(v1, security)
	routeInventoryMount[adminRouteMount](t, provideAdminRouteMount)(v1, security, noop)
	routeInventoryMount[gatewayRouteMount](t, provideGatewayRouteMount)(r)
	routeInventoryMount[paymentRouteMount](t, providePaymentRouteMount)(v1, security)
	routeInventoryMount[pluginRouteMount](t, providePluginRouteMount)(v1, security)
	sitehttp.NewPageHandler(nil).Register(v1, sitehttp.PageRouteMiddleware{
		JWT:           security.JWT,
		BackendUser:   security.BackendUser,
		Admin:         security.Admin,
		PanelGlobal:   security.Panel.Global(),
		PanelPublicIP: security.Panel.PublicIP(),
		Audit:         security.Audit,
	})
	requests := v1.Group("/admin/requests", security.Admin, security.Audit)
	adminapi.Register(requests, ManagementOperations["requests.list"], noop)
	adminapi.Register(requests, ManagementOperations["requests.health"], noop)
	adminapi.Register(requests, ManagementOperations["requests.get"], noop)
	mcpHandler := mcphttp.NewHandler(nil, nil, nil, nil, nil, mcphttp.Options{})
	require.NoError(t, mcpHandler.Mount(r, security.Admin, security.Audit))

	catalog, err := adminapi.FromRoutes(r.Routes())
	require.NoError(t, err)
	return catalog
}

// parseMCPModuleLocaleKeys reads the modules object inside an admin MCP locale
// TypeScript file and returns every declared module identifier.
func parseMCPModuleLocaleKeys(t *testing.T, path string) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	text := string(raw)
	start := strings.Index(text, "modules: {")
	require.GreaterOrEqual(t, start, 0, "modules block not found in "+path)
	body := text[start+len("modules: {"):]
	end := strings.Index(body, "\n    },")
	require.Greater(t, end, 0, "modules block terminator not found in "+path)

	keys := map[string]bool{}
	for _, match := range mcpModuleKeyPattern.FindAllStringSubmatch(body[:end], -1) {
		if match[1] != "" {
			keys[match[1]] = true
		} else if match[2] != "" {
			keys[match[2]] = true
		}
	}
	require.NotEmpty(t, keys, "no module keys parsed from "+path)
	return keys
}

// schemaToMap converts a compiled adminapi input schema into a generic JSON
// object so app tests inspect its published structure without importing schema libraries.
func schemaToMap(t *testing.T, schema any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(schema)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

// schemaMap asserts that value is a non-nil JSON schema object map.
func schemaMap(t *testing.T, value any) map[string]any {
	t.Helper()
	out, ok := value.(map[string]any)
	require.True(t, ok, "expected JSON schema object, got %T", value)
	return out
}

// schemaProps returns the properties sub-map of a JSON schema object.
func schemaProps(t *testing.T, value any) map[string]any {
	t.Helper()
	obj := schemaMap(t, value)
	props, ok := obj["properties"].(map[string]any)
	require.True(t, ok, "expected properties map in %v", obj)
	return props
}

// assertNoOpaqueCustomSchema recursively checks that no schema node fell back
// to the generic custom-unmarshaler placeholder description.
func assertNoOpaqueCustomSchema(t *testing.T, opID, path string, node any) {
	t.Helper()
	switch current := node.(type) {
	case map[string]any:
		if desc, ok := current["description"].(string); ok {
			require.NotEqualf(t, opaqueCustomSchemaDescription, desc, "operation %s schema %s fell back to opaque custom-unmarshaler placeholder; implement JSONSchemaDefinition()", opID, path)
		}
		for key, child := range current {
			assertNoOpaqueCustomSchema(t, opID, path+"."+key, child)
		}
	case []any:
		for i, child := range current {
			assertNoOpaqueCustomSchema(t, opID, path+"["+strconv.Itoa(i)+"]", child)
		}
	}
}

// unwrapNullableObjectMap returns the object branch of a direct or nullable
// pointer JSON schema map so callers can inspect nested properties uniformly.
func unwrapNullableObjectMap(t *testing.T, value any) map[string]any {
	t.Helper()
	obj := schemaMap(t, value)
	if _, ok := obj["properties"].(map[string]any); ok {
		return obj
	}
	if branches, ok := obj["anyOf"].([]any); ok {
		for _, branch := range branches {
			if b, ok := branch.(map[string]any); ok {
				if _, hasProps := b["properties"].(map[string]any); hasProps {
					return b
				}
			}
		}
	}
	t.Fatalf("schema has no object properties: %+v", obj)
	return nil
}

// assertPointerEnumContains checks that a nullable *string body field exposes
// all expected oneof values on its non-null string branch.
func assertPointerEnumContains(t *testing.T, catalog *adminapi.Catalog, opID, field string, expected ...string) {
	t.Helper()
	op, ok := catalog.Get(opID)
	require.True(t, ok, opID)
	bodyProps := schemaProps(t, schemaProps(t, schemaToMap(t, op.Input))["body"])
	prop := schemaMap(t, bodyProps[field])
	branches, ok := prop["anyOf"].([]any)
	require.True(t, ok && len(branches) > 0, "%s.%s expected nullable anyOf", opID, field)
	branch := schemaMap(t, branches[0])
	enumVals, ok := branch["enum"].([]any)
	require.True(t, ok, "%s.%s missing enum on string branch", opID, field)
	for _, value := range expected {
		require.Contains(t, enumVals, value, "%s.%s missing enum value %q", opID, field, value)
	}
}

// scanHTTPPackages parses every non-test Go package containing adminapi
// registrations under internalRoot so query reads can be traced statically.
func scanHTTPPackages(t *testing.T, internalRoot string) []*astPackageIndex {
	t.Helper()
	dirs := map[string][]string{}
	err := filepath.WalkDir(internalRoot, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" || entry.Name() == "ent" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		dir := filepath.Dir(path)
		dirs[dir] = append(dirs[dir], path)
		return nil
	})
	require.NoError(t, err)

	var result []*astPackageIndex
	fset := token.NewFileSet()
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		files := dirs[dir]
		var parsed []*ast.File
		hasAdminAPI := false
		for _, file := range files {
			node, parseErr := parser.ParseFile(fset, file, nil, 0)
			require.NoError(t, parseErr, file)
			parsed = append(parsed, node)
			for _, imp := range node.Imports {
				if strings.Trim(imp.Path.Value, `"`) == "github.com/TokenFlux/TokenRouter/internal/server/adminapi" {
					hasAdminAPI = true
				}
			}
		}
		if !hasAdminAPI {
			continue
		}
		pkg := buildASTPackageIndex(files, parsed)
		if len(pkg.registrations) > 0 {
			result = append(result, pkg)
		}
	}
	return result
}

// buildASTPackageIndex extracts operation ID maps, receiver-qualified function
// bodies, struct field types, and adminapi.Register handler bindings.
func buildASTPackageIndex(paths []string, files []*ast.File) *astPackageIndex {
	pkg := &astPackageIndex{
		funcs:   map[string]*ast.FuncDecl{},
		structs: map[string]map[string]string{},
		opIDs:   map[string]map[string]string{},
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			switch node := decl.(type) {
			case *ast.FuncDecl:
				if node.Body == nil {
					continue
				}
				key := node.Name.Name
				if recv := receiverTypeName(node); recv != "" {
					key = recv + "." + node.Name.Name
				}
				pkg.funcs[key] = node
			case *ast.GenDecl:
				switch node.Tok {
				case token.TYPE:
					for _, spec := range node.Specs {
						typeSpec, ok := spec.(*ast.TypeSpec)
						if !ok {
							continue
						}
						structType, ok := typeSpec.Type.(*ast.StructType)
						if !ok {
							continue
						}
						fields := map[string]string{}
						for _, field := range structType.Fields.List {
							typeName := baseTypeName(field.Type)
							if typeName == "" {
								continue
							}
							for _, name := range field.Names {
								fields[name.Name] = typeName
							}
						}
						pkg.structs[typeSpec.Name.Name] = fields
					}
				case token.VAR:
					for _, spec := range node.Specs {
						valueSpec, ok := spec.(*ast.ValueSpec)
						if !ok || len(valueSpec.Names) != 1 || len(valueSpec.Values) != 1 {
							continue
						}
						composite, ok := valueSpec.Values[0].(*ast.CompositeLit)
						if !ok {
							continue
						}
						mapping := map[string]string{}
						for _, elt := range composite.Elts {
							kv, ok := elt.(*ast.KeyValueExpr)
							if !ok {
								continue
							}
							key, ok := stringLiteral(kv.Key)
							if !ok {
								continue
							}
							if id := extractDefinedOperationID(kv.Value); id != "" {
								mapping[key] = id
							}
						}
						if len(mapping) > 0 {
							pkg.opIDs[valueSpec.Names[0].Name] = mapping
						}
					}
				}
			}
		}
	}
	for i, file := range files {
		relPath := paths[i]
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			varTypes := collectFuncParamTypes(fn)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Register" {
					return true
				}
				ident, ok := sel.X.(*ast.Ident)
				if !ok || ident.Name != "adminapi" || len(call.Args) < 3 {
					return true
				}
				opID := resolveOperationIDExpr(pkg.opIDs, call.Args[1])
				handlerKey := resolveHandlerKey(pkg, varTypes, call.Args[len(call.Args)-1])
				if opID != "" && handlerKey != "" {
					pkg.registrations = append(pkg.registrations, astHandlerRegistration{
						operationID: opID,
						handlerKey:  handlerKey,
						file:        relPath,
					})
				}
				return true
			})
		}
	}
	return pkg
}

// extractDefinedOperationID reads the ID field literal from an adminapi.Define call.
func extractDefinedOperationID(expr ast.Expr) string {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return ""
	}
	composite, ok := call.Args[0].(*ast.CompositeLit)
	if !ok {
		return ""
	}
	for _, elt := range composite.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		ident, ok := kv.Key.(*ast.Ident)
		if ok && ident.Name == "ID" {
			id, _ := stringLiteral(kv.Value)
			return id
		}
	}
	return ""
}

// resolveOperationIDExpr maps an adminapi.Register operation argument such as
// ManagementOperations["users.list"] or oauthOperations["status"] to its ID.
func resolveOperationIDExpr(opIDs map[string]map[string]string, expr ast.Expr) string {
	index, ok := expr.(*ast.IndexExpr)
	if !ok {
		return ""
	}
	key, ok := stringLiteral(index.Index)
	if !ok {
		return ""
	}
	switch target := index.X.(type) {
	case *ast.Ident:
		if id := opIDs[target.Name][key]; id != "" {
			return id
		}
	case *ast.SelectorExpr:
		if id := opIDs[target.Sel.Name][key]; id != "" {
			return id
		}
	}
	return key
}

// receiverTypeName returns the unqualified receiver type name for a method declaration.
func receiverTypeName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	return baseTypeName(fn.Recv.List[0].Type)
}

// baseTypeName strips pointer wrappers and generic type arguments from a type expression.
func baseTypeName(expr ast.Expr) string {
	switch node := expr.(type) {
	case *ast.StarExpr:
		return baseTypeName(node.X)
	case *ast.IndexExpr:
		return baseTypeName(node.X)
	case *ast.IndexListExpr:
		return baseTypeName(node.X)
	case *ast.Ident:
		return node.Name
	case *ast.SelectorExpr:
		return node.Sel.Name
	default:
		return ""
	}
}

// collectFuncParamTypes maps receiver and parameter identifiers in fn to their
// unqualified Go type names for static method dispatch resolution.
func collectFuncParamTypes(fn *ast.FuncDecl) map[string]string {
	types := map[string]string{}
	addFields := func(list *ast.FieldList) {
		if list == nil {
			return
		}
		for _, field := range list.List {
			typeName := baseTypeName(field.Type)
			if typeName == "" {
				continue
			}
			for _, name := range field.Names {
				types[name.Name] = typeName
			}
		}
	}
	addFields(fn.Recv)
	addFields(fn.Type.Params)
	return types
}

// resolveExprType resolves an identifier or struct field selector chain to its
// unqualified type name using the enclosing function's parameter types.
func resolveExprType(pkg *astPackageIndex, varTypes map[string]string, expr ast.Expr) string {
	switch node := expr.(type) {
	case *ast.Ident:
		return varTypes[node.Name]
	case *ast.SelectorExpr:
		parent := resolveExprType(pkg, varTypes, node.X)
		if fields := pkg.structs[parent]; fields != nil {
			return fields[node.Sel.Name]
		}
	}
	return ""
}

// resolveHandlerKey maps a Gin handler registration expression to its package
// function name or ReceiverType.MethodName key.
func resolveHandlerKey(pkg *astPackageIndex, varTypes map[string]string, expr ast.Expr) string {
	switch node := expr.(type) {
	case *ast.Ident:
		return node.Name
	case *ast.SelectorExpr:
		if recv := resolveExprType(pkg, varTypes, node.X); recv != "" {
			if _, ok := pkg.funcs[recv+"."+node.Sel.Name]; ok {
				return recv + "." + node.Sel.Name
			}
		}
		return node.Sel.Name
	default:
		return ""
	}
}

// collectHandlerQueryUsage traces Gin query reads through fn and any same-package
// helper calls, substituting constant string and boolean arguments along edges.
func collectHandlerQueryUsage(pkg *astPackageIndex, fn *ast.FuncDecl) astQueryUsage {
	usage := astQueryUsage{keys: map[string]bool{}}
	walkFuncQueryUsage(pkg, fn, map[string]string{}, map[string]bool{}, map[string]bool{}, &usage)
	return usage
}

// walkFuncQueryUsage inspects statements inside fn with bound parameter values
// and avoids cycles by tracking active function-argument signatures.
func walkFuncQueryUsage(pkg *astPackageIndex, fn *ast.FuncDecl, strEnv map[string]string, boolEnv map[string]bool, visited map[string]bool, out *astQueryUsage) {
	key := fn.Name.Name
	if recv := receiverTypeName(fn); recv != "" {
		key = recv + "." + fn.Name.Name
	}
	visitKey := key + "|" + formatEnvSignature(strEnv, boolEnv)
	if visited[visitKey] {
		return
	}
	visited[visitKey] = true
	varTypes := collectFuncParamTypes(fn)
	walkStmtList(pkg, varTypes, fn.Body.List, strEnv, boolEnv, visited, out)
}

// walkStmtList walks statements while pruning static boolean branches whose
// guard parameter is known to be false (such as parseCyberWarningFilter(..., false)).
func walkStmtList(pkg *astPackageIndex, varTypes map[string]string, stmts []ast.Stmt, strEnv map[string]string, boolEnv map[string]bool, visited map[string]bool, out *astQueryUsage) {
	for _, stmt := range stmts {
		walkStmt(pkg, varTypes, stmt, strEnv, boolEnv, visited, out)
	}
}

// walkStmt traverses one statement node and skips branches guarded by a known
// false boolean parameter before delegating expression inspection.
func walkStmt(pkg *astPackageIndex, varTypes map[string]string, stmt ast.Stmt, strEnv map[string]string, boolEnv map[string]bool, visited map[string]bool, out *astQueryUsage) {
	if stmt == nil {
		return
	}
	switch node := stmt.(type) {
	case *ast.BlockStmt:
		walkStmtList(pkg, varTypes, node.List, strEnv, boolEnv, visited, out)
	case *ast.IfStmt:
		walkStmt(pkg, varTypes, node.Init, strEnv, boolEnv, visited, out)
		walkExpr(pkg, varTypes, node.Cond, strEnv, boolEnv, visited, out)
		if cond, known := evalStaticBool(node.Cond, boolEnv); known {
			if cond {
				walkStmt(pkg, varTypes, node.Body, strEnv, boolEnv, visited, out)
			} else {
				walkStmt(pkg, varTypes, node.Else, strEnv, boolEnv, visited, out)
			}
			return
		}
		walkStmt(pkg, varTypes, node.Body, strEnv, boolEnv, visited, out)
		walkStmt(pkg, varTypes, node.Else, strEnv, boolEnv, visited, out)
	default:
		ast.Inspect(stmt, func(n ast.Node) bool {
			if n == stmt {
				return true
			}
			if nestedIf, ok := n.(*ast.IfStmt); ok {
				walkStmt(pkg, varTypes, nestedIf, strEnv, boolEnv, visited, out)
				return false
			}
			if call, ok := n.(*ast.CallExpr); ok {
				inspectCallForQueries(pkg, varTypes, call, strEnv, boolEnv, visited, out)
			}
			return true
		})
	}
}

// walkExpr inspects expressions for nested query-reading calls.
func walkExpr(pkg *astPackageIndex, varTypes map[string]string, expr ast.Expr, strEnv map[string]string, boolEnv map[string]bool, visited map[string]bool, out *astQueryUsage) {
	if expr == nil {
		return
	}
	ast.Inspect(expr, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			inspectCallForQueries(pkg, varTypes, call, strEnv, boolEnv, visited, out)
		}
		return true
	})
}

// inspectCallForQueries records direct Gin query reads, shared pagination calls,
// raw URL query map iteration, and same-package helper invocations.
func inspectCallForQueries(pkg *astPackageIndex, varTypes map[string]string, call *ast.CallExpr, strEnv map[string]string, boolEnv map[string]bool, visited map[string]bool, out *astQueryUsage) {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		switch fun.Sel.Name {
		case "Query", "DefaultQuery", "GetQuery", "QueryArray":
			if len(call.Args) == 0 && isURLQueryCall(fun.X) {
				out.dynamic = true
				return
			}
			if len(call.Args) >= 1 {
				if key, ok := evalStaticString(call.Args[0], strEnv); ok && key != "" {
					out.keys[key] = true
				}
			}
		case "ParsePagination":
			out.keys["page"] = true
			out.keys["page_size"] = true
		case "ParseExportWatchIDsParam":
			out.keys["watch_ids"] = true
		default:
			if recv := resolveExprType(pkg, varTypes, fun.X); recv != "" {
				if callee := pkg.funcs[recv+"."+fun.Sel.Name]; callee != nil {
					childStr, childBool := bindCalleeArgs(callee, call.Args, strEnv, boolEnv)
					walkFuncQueryUsage(pkg, callee, childStr, childBool, visited, out)
				}
			}
		}
	case *ast.Ident:
		if callee := pkg.funcs[fun.Name]; callee != nil {
			childStr, childBool := bindCalleeArgs(callee, call.Args, strEnv, boolEnv)
			walkFuncQueryUsage(pkg, callee, childStr, childBool, visited, out)
		}
	}
}

// bindCalleeArgs maps constant string and boolean arguments from a call site to
// the target function's parameter names.
func bindCalleeArgs(callee *ast.FuncDecl, args []ast.Expr, parentStr map[string]string, parentBool map[string]bool) (map[string]string, map[string]bool) {
	childStr := map[string]string{}
	childBool := map[string]bool{}
	if callee.Type.Params == nil {
		return childStr, childBool
	}
	var paramNames []string
	for _, field := range callee.Type.Params.List {
		for _, name := range field.Names {
			paramNames = append(paramNames, name.Name)
		}
	}
	for i, arg := range args {
		if i >= len(paramNames) {
			break
		}
		if value, ok := evalStaticString(arg, parentStr); ok {
			childStr[paramNames[i]] = value
		}
		if value, ok := evalStaticBool(arg, parentBool); ok {
			childBool[paramNames[i]] = value
		}
	}
	return childStr, childBool
}

// isURLQueryCall reports whether expr is a selector ending in URL (e.g. c.Request.URL).
func isURLQueryCall(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "URL"
}

// evalStaticString resolves a string literal or bound string parameter name.
func evalStaticString(expr ast.Expr, env map[string]string) (string, bool) {
	if value, ok := stringLiteral(expr); ok {
		return value, true
	}
	if ident, ok := expr.(*ast.Ident); ok {
		value, exists := env[ident.Name]
		return value, exists
	}
	return "", false
}

// evalStaticBool resolves true/false literals, negated booleans, and bound bool parameters.
func evalStaticBool(expr ast.Expr, env map[string]bool) (bool, bool) {
	switch node := expr.(type) {
	case *ast.Ident:
		switch node.Name {
		case "true":
			return true, true
		case "false":
			return false, true
		default:
			value, exists := env[node.Name]
			return value, exists
		}
	case *ast.UnaryExpr:
		if node.Op == token.NOT {
			value, ok := evalStaticBool(node.X, env)
			return !value, ok
		}
	}
	return false, false
}

// stringLiteral decodes a Go basic string literal expression.
func stringLiteral(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	return value, err == nil
}

// formatEnvSignature serializes bound parameter environments into a deterministic
// cache key for cycle prevention.
func formatEnvSignature(strEnv map[string]string, boolEnv map[string]bool) string {
	var parts []string
	for _, key := range slices.Sorted(maps.Keys(strEnv)) {
		parts = append(parts, key+"="+strEnv[key])
	}
	for _, key := range slices.Sorted(maps.Keys(boolEnv)) {
		parts = append(parts, key+"="+strconv.FormatBool(boolEnv[key]))
	}
	return strings.Join(parts, ",")
}
