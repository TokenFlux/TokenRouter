package gemini

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// schema.go adapts JSON Schema maps in place to the restricted seven-key
// lowercase subset accepted by Antigravity and internal Gemini function
// declarations. Internal Gemini declarations reject $defs, $ref, allOf, anyOf,
// oneOf, tuple item arrays, nullable type unions, empty enum entries, and
// numeric or string length validators. Root definitions expand through their
// final slash component up to a bounded depth so cyclic references terminate,
// allOf merges immediate object branches with deterministic required ordering,
// and unions or tuple items select a ranked representative schema before
// unsupported keywords are stripped.
//
// Unsupported validation keywords are preserved as "[Constraint: ...]" hints in
// description before key whitelisting removes them, while empty lowercase
// object schemas receive a required "reason" string parameter. Boolean schemas
// carrying enum literals keep their boolean type and move allowed values into
// description so tool callers keep emitting JSON booleans; other non-string
// enum literals stringify and coerce to "string", while empty string elements
// and empty enum arrays are dropped. Because CleanJSONSchema and
// DeepCleanUndefined mutate caller-owned maps in place, callers isolate shared
// schemas beforehand when needed.

const (
	// maxSchemaRefDepth bounds recursive $ref definition expansion so cyclic
	// self-referencing $defs schemas terminate without exhausting stack space.
	maxSchemaRefDepth = 32
)

// antigravityWhitelistedKeys lists the sole schema keywords permitted on
// Antigravity internal Gemini declarations after constraint migration.
var antigravityWhitelistedKeys = map[string]bool{
	"type":        true,
	"description": true,
	"properties":  true,
	"required":    true,
	"items":       true,
	"enum":        true,
	"title":       true,
}

// CleanJSONSchema adapts schema in place to the restricted internal Gemini
// schema subset used by Antigravity and returns the mutated map, or nil when
// schema is nil. Root $defs and definitions are extracted and deleted before
// bounded $ref expansion and recursive normalization.
//
// Reference expansion, allOf merging, union branch selection, constraint hint
// migration, empty-object "reason" injection, boolean enum preservation, and
// empty enum pruning narrow or loosen JSON Schema validation rules to avoid
// upstream HTTP 400 rejections. Callers pass an unshared map or nil because
// nested containers are mutated in place.
func CleanJSONSchema(schema map[string]any) map[string]any {
	if schema == nil {
		return nil
	}
	// Extract and delete root $defs and definitions before expanding nested
	// $ref targets so root definition keys never reach the final whitelist.
	flattenRefs(schema, extractDefs(schema), 0)

	cleaned := cleanJSONSchemaNode(schema)
	result, ok := cleaned.(map[string]any)
	if !ok {
		return nil
	}

	return result
}

// DeepCleanUndefined deletes map entries whose value equals the exact string
// "[undefined]" across nested map[string]any and []any containers in place.
// Nil inputs and scalar array elements remain unchanged; callers supply acyclic
// containers.
func DeepCleanUndefined(value any) {
	if value == nil {
		return
	}
	switch v := value.(type) {
	case map[string]any:
		for k, val := range v {
			// Delete map keys holding the literal "[undefined]" placeholder string
			// while keeping positional elements inside JSON arrays untouched.
			if s, ok := val.(string); ok && s == "[undefined]" {
				delete(v, k)
				continue
			}
			DeepCleanUndefined(val)
		}
	case []any:
		for _, val := range v {
			DeepCleanUndefined(val)
		}
	}
}

// extractDefs deletes map-valued root "$defs" and "definitions" entries from
// schema in place and returns their combined definition map. Legacy
// "definitions" entries overwrite duplicate "$defs" keys, while non-map values
// stay untouched on schema.
func extractDefs(schema map[string]any) map[string]any {
	defs := make(map[string]any)
	if d, ok := schema["$defs"].(map[string]any); ok {
		maps.Copy(defs, d)
		delete(schema, "$defs")
	}
	if d, ok := schema["definitions"].(map[string]any); ok {
		maps.Copy(defs, d)
		delete(schema, "definitions")
	}
	return defs
}

// flattenRefs expands string "$ref" entries in schema using defs up to
// maxSchemaRefDepth hops by matching the final slash-separated segment and
// deep-copying missing definition keys. Cyclic or deeper references stop
// expanding once depth reaches maxSchemaRefDepth so later whitelisting strips
// any remaining "$ref" safely.
func flattenRefs(schema map[string]any, defs map[string]any, depth int) {
	if len(defs) == 0 || depth >= maxSchemaRefDepth {
		return
	}

	if ref, ok := schema["$ref"].(string); ok {
		delete(schema, "$ref")
		// Resolve root definition names from the trailing slash segment without
		// interpreting external URI prefixes or JSON Pointer escapes.
		parts := strings.Split(ref, "/")
		refName := parts[len(parts)-1]

		if defSchema, exists := defs[refName]; exists {
			if defMap, ok := defSchema.(map[string]any); ok {
				// Preserve keys already declared at the $ref site and deep-copy
				// newly populated containers before recursive cleanup mutates them.
				for k, v := range defMap {
					if _, has := schema[k]; !has {
						schema[k] = deepCopy(v)
					}
				}
				flattenRefs(schema, defs, depth+1)
			}
		}
	}

	for k, v := range schema {
		if k == "properties" {
			if props, ok := v.(map[string]any); ok {
				for _, propVal := range props {
					if propMap, isMap := propVal.(map[string]any); isMap {
						flattenRefs(propMap, defs, depth+1)
					}
				}
				continue
			}
		}
		if subMap, ok := v.(map[string]any); ok {
			flattenRefs(subMap, defs, depth+1)
		} else if subArr, ok := v.([]any); ok {
			for _, item := range subArr {
				if itemMap, ok := item.(map[string]any); ok {
					flattenRefs(itemMap, defs, depth+1)
				}
			}
		}
	}
}

// deepCopy recursively allocates fresh map[string]any and []any containers from
// src so later in-place schema cleanup cannot mutate shared definitions. Nil
// inputs return nil, while scalar values and other dynamic types return as
// supplied.
func deepCopy(src any) any {
	if src == nil {
		return nil
	}
	switch v := src.(type) {
	case map[string]any:
		dst := make(map[string]any, len(v))
		for k, val := range v {
			dst[k] = deepCopy(val)
		}
		return dst
	case []any:
		dst := make([]any, len(v))
		for i, val := range v {
			dst[i] = deepCopy(val)
		}
		return dst
	default:
		return src
	}
}

// cleanJSONSchemaNode normalizes one schema node in place, enforcing the
// seven-key Antigravity whitelist on every schema map while treating entries
// inside "properties" as user-named sub-schema definitions. Non-map values
// return unchanged.
//
// Immediate allOf merging and ranked anyOf/oneOf branch selection run before
// recursive property and item cleaning so contributed fields also pass key
// whitelisting. Empty lowercase object schemas gain a required "reason"
// property before nullable type normalization and enum sanitization.
func cleanJSONSchemaNode(value any) any {
	schemaMap, ok := value.(map[string]any)
	if !ok {
		return value
	}

	// Merge immediate allOf branches first so contributed properties and
	// required names participate in property traversal and whitelisting below.
	mergeAllOf(schemaMap)

	// Fold anyOf or oneOf into the parent before recursing into properties or
	// items when type is absent, empty, or "object" so contributed branch fields
	// also pass recursive whitelist cleaning.
	var unionArray []any
	typeStr, _ := schemaMap["type"].(string)
	if typeStr == "" || typeStr == "object" {
		if anyOf, isArr := schemaMap["anyOf"].([]any); isArr {
			unionArray = anyOf
		} else if oneOf, isArr := schemaMap["oneOf"].([]any); isArr {
			unionArray = oneOf
		}
	}
	if len(unionArray) > 0 {
		if bestBranch := extractBestSchemaFromUnion(unionArray); bestBranch != nil {
			if bestMap, isMap := bestBranch.(map[string]any); isMap {
				mergeSelectedUnionBranch(schemaMap, bestMap)
			}
		}
	}

	if props, hasProps := schemaMap["properties"].(map[string]any); hasProps {
		for propName, propVal := range props {
			props[propName] = cleanJSONSchemaNode(propVal)
		}
	} else {
		delete(schemaMap, "properties")
	}

	if items, hasItems := schemaMap["items"]; hasItems {
		if itemsArr, isArr := items.([]any); isArr {
			// Collapse tuple item arrays to their highest-ranked representative
			// schema because Gemini array declarations accept a single item schema.
			best := extractBestSchemaFromUnion(itemsArr)
			bestMap, isMap := best.(map[string]any)
			if !isMap || bestMap == nil {
				// Substitute a string item schema when an empty or zero-scored
				// tuple array yields no object/array/scalar representative.
				bestMap = map[string]any{"type": "string"}
			}
			schemaMap["items"] = cleanJSONSchemaNode(deepCopy(bestMap))
		} else if itemsMap, isMap := items.(map[string]any); isMap {
			schemaMap["items"] = cleanJSONSchemaNode(itemsMap)
		} else {
			delete(schemaMap, "items")
		}
	}

	// Record unsupported validation bounds as readable description suffixes
	// before the seven-key whitelist deletes those validation keywords.
	migrateConstraints(schemaMap)

	for k := range schemaMap {
		if !antigravityWhitelistedKeys[k] {
			delete(schemaMap, k)
		}
	}

	// Inject a required "reason" string property into empty lowercase object
	// schemas so Antigravity upstream accepts zero-parameter tool definitions.
	if t, isStr := schemaMap["type"].(string); isStr && t == "object" {
		props, _ := schemaMap["properties"].(map[string]any)
		if len(props) == 0 {
			schemaMap["properties"] = map[string]any{
				"reason": map[string]any{
					"type":        "string",
					"description": "Reason for calling this tool",
				},
			}
			schemaMap["required"] = []any{"reason"}
		}
	}

	pruneInvalidRequired(schemaMap)
	normalizeTypeAndEnum(schemaMap)

	return schemaMap
}

// mergeSelectedUnionBranch copies missing fields, properties, and string
// required entries from bestMap into schemaMap in place. Explicit parent keys
// remain authoritative, and non-string entries inside malformed required arrays
// are skipped without panicking on non-comparable values.
func mergeSelectedUnionBranch(schemaMap, bestMap map[string]any) {
	for k, v := range bestMap {
		switch k {
		case "properties":
			sourceProps, ok := v.(map[string]any)
			if !ok {
				continue
			}
			targetProps, _ := schemaMap["properties"].(map[string]any)
			if targetProps == nil {
				targetProps = make(map[string]any, len(sourceProps))
				schemaMap["properties"] = targetProps
			}
			for pk, pv := range sourceProps {
				if _, exists := targetProps[pk]; !exists {
					targetProps[pk] = deepCopy(pv)
				}
			}
		case "required":
			sourceReq, ok := v.([]any)
			if !ok {
				continue
			}
			var targetReq []any
			if existingReq, isArr := schemaMap["required"].([]any); isArr {
				for _, er := range existingReq {
					if s, isStr := er.(string); isStr && !containsAnyString(targetReq, s) {
						targetReq = append(targetReq, s)
					}
				}
			}
			for _, rv := range sourceReq {
				if s, isStr := rv.(string); isStr && !containsAnyString(targetReq, s) {
					targetReq = append(targetReq, s)
				}
			}
			if len(targetReq) > 0 {
				schemaMap["required"] = targetReq
			}
		default:
			if _, exists := schemaMap[k]; !exists {
				schemaMap[k] = deepCopy(v)
			}
		}
	}
}

// pruneInvalidRequired removes non-string, duplicate, and orphaned entries from
// schemaMap["required"] in place. When properties exist, only required names
// matching a declared property survive; an empty result deletes "required".
func pruneInvalidRequired(schemaMap map[string]any) {
	req, hasReq := schemaMap["required"].([]any)
	if !hasReq {
		delete(schemaMap, "required")
		return
	}
	props, hasProps := schemaMap["properties"].(map[string]any)
	var validReq []any
	for _, r := range req {
		rStr, isStr := r.(string)
		if !isStr || containsAnyString(validReq, rStr) {
			continue
		}
		if hasProps {
			if _, exists := props[rStr]; !exists {
				continue
			}
		}
		validReq = append(validReq, rStr)
	}
	if len(validReq) > 0 {
		schemaMap["required"] = validReq
	} else {
		delete(schemaMap, "required")
	}
}

// normalizeTypeAndEnum normalizes schemaMap["type"] in place to a single
// lowercase string and sanitizes schemaMap["enum"] for Antigravity's protobuf
// Schema contract. Missing types default to "object", null-only types become
// "string", and removed null alternatives append "(nullable)" once to
// description.
//
// Boolean schemas with enum arrays retain type "boolean", delete "enum", and
// record any non-empty allowed values as a description constraint hint so tool
// callers keep producing JSON booleans. Other schemas filter empty strings out
// of enum, stringify non-string literals while coercing type to "string", and
// delete enum whenever no non-empty values remain or enum is not a slice.
func normalizeTypeAndEnum(schemaMap map[string]any) {
	isNullable := false
	if typeVal, exists := schemaMap["type"]; exists {
		selectedType := ""
		switch v := typeVal.(type) {
		case string:
			lower := strings.ToLower(v)
			if lower == "null" {
				isNullable = true
				selectedType = "string"
			} else if lower != "" {
				selectedType = lower
			} else {
				selectedType = "string"
			}
		case []any:
			// Pick the first non-null type string from a JSON Schema type union
			// and fall back to "string" when only "null" or blanks were listed.
			for _, elem := range v {
				if ts, ok := elem.(string); ok {
					lower := strings.ToLower(ts)
					if lower == "null" {
						isNullable = true
					} else if selectedType == "" && lower != "" {
						selectedType = lower
					}
				}
			}
			if selectedType == "" {
				selectedType = "string"
			}
		default:
			selectedType = "object"
		}
		schemaMap["type"] = selectedType
	} else {
		schemaMap["type"] = "object"
	}

	// Append "(nullable)" once to description when a null alternative was
	// collapsed out of the schema's type union or literal.
	if isNullable {
		appendDescriptionToken(schemaMap, "(nullable)", "nullable")
	}

	enumVals, ok := schemaMap["enum"].([]any)
	if !ok {
		delete(schemaMap, "enum")
		return
	}

	if schemaMap["type"] == "boolean" {
		// Internal Gemini Schema.enum only accepts non-empty strings, while
		// coercing boolean parameters to "string" causes models to send quoted
		// string arguments to MCP tools expecting booleans. Keep type "boolean"
		// and preserve allowed values in description instead.
		hints := formatNonEmptyEnumValues(enumVals)
		delete(schemaMap, "enum")
		if len(hints) > 0 {
			appendConstraintHint(schemaMap, "enum: "+strings.Join(hints, ", "))
		}
		return
	}

	// Coerce scalar non-string enum literals to strings and drop empty strings
	// because internal Gemini protobuf validation rejects non-string and empty
	// entries. Compound objects or arrays drop the whole enum so Go map syntax
	// never leaks into upstream enum values.
	filtered := make([]any, 0, len(enumVals))
	hasNonString := false
	for _, val := range enumVals {
		switch v := val.(type) {
		case string:
			if v != "" {
				filtered = append(filtered, v)
			}
		case map[string]any, []any:
			delete(schemaMap, "enum")
			return
		case nil:
			hasNonString = true
			filtered = append(filtered, "null")
		default:
			hasNonString = true
			formatted := fmt.Sprintf("%v", v)
			if formatted != "" {
				filtered = append(filtered, formatted)
			}
		}
	}
	if len(filtered) == 0 {
		// Delete empty enum arrays so upstream validators never receive an
		// empty enum field or reject an empty enum element.
		delete(schemaMap, "enum")
		return
	}
	schemaMap["enum"] = filtered
	if hasNonString {
		schemaMap["type"] = "string"
	}
}

// formatNonEmptyEnumValues formats non-empty scalar representations of values
// in declaration order while skipping compound containers and duplicates.
func formatNonEmptyEnumValues(values []any) []string {
	out := make([]string, 0, len(values))
	for _, val := range values {
		var formatted string
		switch v := val.(type) {
		case nil:
			formatted = "null"
		case string:
			formatted = v
		case map[string]any, []any:
			continue
		default:
			formatted = fmt.Sprintf("%v", v)
		}
		if formatted == "" || slices.Contains(out, formatted) {
			continue
		}
		out = append(out, formatted)
	}
	return out
}

// appendDescriptionToken appends token to m["description"] in place, separated
// by a single space when existing text is non-empty. It leaves m unchanged when
// the existing description already contains guard so repeated passes stay
// idempotent.
func appendDescriptionToken(m map[string]any, token, guard string) {
	desc, _ := m["description"].(string)
	if strings.Contains(desc, guard) {
		return
	}
	if desc != "" {
		desc += " "
	}
	m["description"] = desc + token
}

// appendConstraintHint formats hint as "[Constraint: <hint>]" and appends it to
// m["description"] in place. Empty hints and descriptions already containing
// that exact suffix leave m unchanged.
func appendConstraintHint(m map[string]any, hint string) {
	if hint == "" {
		return
	}
	token := fmt.Sprintf("[Constraint: %s]", hint)
	appendDescriptionToken(m, token, token)
}

// hasKey reports whether m contains key k, even when the stored value is nil.
func hasKey(m map[string]any, k string) bool {
	_, ok := m[k]
	return ok
}

// migrateConstraints mutates m in place to append non-nil validation keywords
// onto m["description"] in fixed key order as a "[Constraint: ...]" suffix.
// Existing string descriptions stay ahead of the suffix, and an identical
// suffix already present in description is not appended again.
func migrateConstraints(m map[string]any) {
	constraints := []struct {
		key   string // source JSON Schema validation keyword
		label string // short label emitted inside the description hint
	}{
		{"minLength", "minLen"},
		{"maxLength", "maxLen"},
		{"pattern", "pattern"},
		{"minimum", "min"},
		{"maximum", "max"},
		{"multipleOf", "multipleOf"},
		{"exclusiveMinimum", "exclMin"},
		{"exclusiveMaximum", "exclMax"},
		{"minItems", "minItems"},
		{"maxItems", "maxItems"},
		{"propertyNames", "propertyNames"},
		{"format", "format"},
	}

	var hints []string
	for _, c := range constraints {
		if val, ok := m[c.key]; ok && val != nil {
			hints = append(hints, fmt.Sprintf("%s: %v", c.label, val))
		}
	}

	// Skip appending when description already contains the exact generated
	// suffix so repeated CleanJSONSchema passes remain idempotent on shared maps.
	if len(hints) > 0 {
		appendConstraintHint(m, strings.Join(hints, ", "))
	}
}

// mergeAllOf deletes an array-valued "allOf" key from m and folds immediate
// map branches into m in place. Explicit parent keys take precedence over
// branch values, while later branches override earlier branch properties and
// newly contributed string required names sort deterministically.
func mergeAllOf(m map[string]any) {
	allOf, ok := m["allOf"].([]any)
	if !ok {
		return
	}
	delete(m, "allOf")

	mergedProps := make(map[string]any)
	var extraReqs []string
	seenReq := make(map[string]bool)
	otherFields := make(map[string]any)

	// Let later allOf branches override earlier branch properties while keeping
	// first-seen non-property fields and preserving explicit parent keys below.
	for _, sub := range allOf {
		subMap, isMap := sub.(map[string]any)
		if !isMap {
			continue
		}
		if props, hasProps := subMap["properties"].(map[string]any); hasProps {
			for pk, pv := range props {
				mergedProps[pk] = deepCopy(pv)
			}
		}
		if reqs, hasReqs := subMap["required"].([]any); hasReqs {
			for _, r := range reqs {
				if s, isStr := r.(string); isStr && !seenReq[s] {
					seenReq[s] = true
					extraReqs = append(extraReqs, s)
				}
			}
		}
		for k, v := range subMap {
			if k != "properties" && k != "required" && k != "allOf" {
				if _, exists := otherFields[k]; !exists {
					otherFields[k] = deepCopy(v)
				}
			}
		}
	}

	for k, v := range otherFields {
		if _, exists := m[k]; !exists {
			m[k] = v
		}
	}
	if len(mergedProps) > 0 {
		existProps, _ := m["properties"].(map[string]any)
		if existProps == nil {
			existProps = make(map[string]any, len(mergedProps))
			m["properties"] = existProps
		}
		for k, v := range mergedProps {
			if _, exists := existProps[k]; !exists {
				existProps[k] = v
			}
		}
	}
	if len(extraReqs) > 0 {
		var validReqs []any
		if existReq, isArr := m["required"].([]any); isArr {
			for _, r := range existReq {
				if s, isStr := r.(string); isStr && !containsAnyString(validReqs, s) {
					validReqs = append(validReqs, s)
				}
			}
		}
		slices.Sort(extraReqs)
		for _, s := range extraReqs {
			if !containsAnyString(validReqs, s) {
				validReqs = append(validReqs, s)
			}
		}
		m["required"] = validReqs
	}
}

// extractBestSchemaFromUnion selects the first element in unionArray with the
// highest scoreSchemaOption rank so equal-ranked branches preserve input order.
// Empty slices return nil, and a returned map shares storage with unionArray.
func extractBestSchemaFromUnion(unionArray []any) any {
	var bestOption any
	bestScore := -1

	// Require a strictly higher score before replacing bestOption so union
	// branches with identical ranks preserve their input declaration order.
	for _, item := range unionArray {
		score := scoreSchemaOption(item)
		if score > bestScore {
			bestScore = score
			bestOption = item
		}
	}
	return bestOption
}

// scoreSchemaOption ranks object schemas (3) above array schemas (2), non-null
// scalar types (1), and null or non-map candidates (0).
func scoreSchemaOption(val any) int {
	m, ok := val.(map[string]any)
	if !ok {
		return 0
	}
	typeStr, _ := m["type"].(string)

	if hasKey(m, "properties") || typeStr == "object" {
		return 3
	}
	if hasKey(m, "items") || typeStr == "array" {
		return 2
	}
	if typeStr != "" && typeStr != "null" {
		return 1
	}
	return 0
}

// containsAnyString reports whether items already contains a string equal to target.
func containsAnyString(items []any, target string) bool {
	for _, item := range items {
		if s, ok := item.(string); ok && s == target {
			return true
		}
	}
	return false
}
