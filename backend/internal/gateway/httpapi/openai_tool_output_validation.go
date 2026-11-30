package httpapi

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/clientmeta"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// openai_tool_output_validation.go validates HTTP tool-output context before
// Responses execution. Tool results need an association with their originating
// calls, and the protocol helper reports which supporting input is present.
// Requests containing no function-call output pass through this check, leaving
// other request validation to the entry handler.
//
// A nonblank previous response ID or existing tool-call context admits the
// request before standalone-output checks. Remaining outputs require call IDs
// first, then item references covering every call ID. Missing IDs and missing
// references produce distinct diagnostic reasons, safe structural summary
// fields, and HTTP 400 messages so operators and callers can diagnose rejected
// payloads without logging user output text. Validation leaves the supplied
// body intact for subsequent execution.

// maxToolOutputValidationDiagItems caps diagnostic summary slices emitted on
// HTTP 400 tool-output rejections so malformed large inputs cannot bloat logs.
const maxToolOutputValidationDiagItems = 8

// toolOutputValidationDiagnostics holds content-free structural facts collected
// only when HTTP tool-output validation rejects a request.
type toolOutputValidationDiagnostics struct {
	inputItemCount          int      // total elements in top-level input array
	hasCompactionItem       bool     // input contains compaction or compaction_summary
	isCodexClient           bool     // client headers match an official Codex build
	missingCallIDTypes      []string // deduplicated output types lacking usable call_id
	missingCallIDLabels     []string // deduplicated namespace:name labels lacking call_id
	missingCallIDValueKinds []string // JSON value kinds seen for missing call_id fields
}

// ValidateOpenAIFunctionCallOutput reports whether HTTP tool outputs pass its
// call-context checks. Requests without function_call_output pass immediately.
// A nonblank previous_response_id or explicit tool-call context also passes;
// remaining outputs need call IDs and matching item_reference entries, with
// failures logged alongside safe structural diagnostics and written as HTTP 400.
func ValidateOpenAIFunctionCallOutput(c *gin.Context, body []byte, reqLog *zap.Logger) bool {
	if !gjson.GetBytes(body, `input.#(type=="function_call_output")`).Exists() {
		return true
	}

	validation := openai.ValidateFunctionCallOutputContextBytes(body)
	if !validation.HasFunctionCallOutput {
		return true
	}

	previousResponseID := gjson.GetBytes(body, "previous_response_id").String()
	// Continuation or inline tool-call context short-circuits standalone
	// output checks. Keep the supplied input intact for subsequent upstream
	// handling while skipping the later call-ID and item-reference guards.
	if strings.TrimSpace(previousResponseID) != "" || validation.HasToolCallContext {
		return true
	}

	if validation.HasFunctionCallOutputMissingCallID {
		diag := collectToolOutputValidationDiagnostics(c, body)
		reqLog.Warn("openai.request_validation_failed",
			zap.String("reason", "function_call_output_missing_call_id"),
			zap.Bool("is_codex_client", diag.isCodexClient),
			zap.Int("input_item_count", diag.inputItemCount),
			zap.Bool("has_compaction_item", diag.hasCompactionItem),
			zap.Strings("missing_call_id_types", diag.missingCallIDTypes),
			zap.Strings("missing_call_id_labels", diag.missingCallIDLabels),
			zap.Strings("missing_call_id_value_kinds", diag.missingCallIDValueKinds),
		)
		DefaultOpenAIErrorOutput().WriteError(c, http.StatusBadRequest, "invalid_request_error", "function_call_output requires call_id; include the matching tool call or item_reference in input, or pass an owned previous_response_id on a continuation-enabled provider")
		return false
	}
	if validation.HasItemReferenceForAllCallIDs {
		return true
	}

	diag := collectToolOutputValidationDiagnostics(c, body)
	reqLog.Warn("openai.request_validation_failed",
		zap.String("reason", "function_call_output_missing_item_reference"),
		zap.Bool("is_codex_client", diag.isCodexClient),
		zap.Int("input_item_count", diag.inputItemCount),
		zap.Bool("has_compaction_item", diag.hasCompactionItem),
	)
	DefaultOpenAIErrorOutput().WriteError(c, http.StatusBadRequest, "invalid_request_error", "function_call_output requires matching tool calls or item_reference ids in input when previous_response_id is omitted")
	return false
}

// collectToolOutputValidationDiagnostics inspects body only on the rejection
// slow path to summarize input item counts, compaction presence, and
// missing-call-ID metadata without reading or logging output text.
func collectToolOutputValidationDiagnostics(c *gin.Context, body []byte) toolOutputValidationDiagnostics {
	var diag toolOutputValidationDiagnostics
	if c != nil && c.Request != nil {
		diag.isCodexClient = clientmeta.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator"))
	}
	input := wirejson.ParseView(body).Get("input")
	if !input.IsArray() {
		return diag
	}
	var seenTypes, seenLabels, seenKinds map[string]struct{}
	input.ForEach(func(_, item gjson.Result) bool {
		diag.inputItemCount++
		if !item.IsObject() {
			return true
		}
		itemType := strings.TrimSpace(item.Get("type").String())
		if openai.IsCompactionItemType(itemType) {
			diag.hasCompactionItem = true
		}
		if !openai.IsCodexToolCallOutputItemType(itemType) {
			return true
		}
		callIDRes := item.Get("call_id")
		if callIDRes.Exists() && callIDRes.Type == gjson.String && strings.TrimSpace(callIDRes.Str) != "" {
			return true
		}
		appendBoundedUniqueDiag(&diag.missingCallIDTypes, &seenTypes, itemType)
		appendBoundedUniqueDiag(&diag.missingCallIDLabels, &seenLabels, requeststate.FormatCodexOutputItemLabel(item.Get("namespace").String(), item.Get("name").String()))
		appendBoundedUniqueDiag(&diag.missingCallIDValueKinds, &seenKinds, classifyToolOutputCallIDKind(callIDRes))
		return true
	})
	return diag
}

// classifyToolOutputCallIDKind categorizes a missing or invalid call_id JSON
// field without copying its raw value.
func classifyToolOutputCallIDKind(res gjson.Result) string {
	if !res.Exists() {
		return "absent"
	}
	switch res.Type {
	case gjson.Null:
		return "null"
	case gjson.String:
		return "empty"
	default:
		return "non_string"
	}
}

// appendBoundedUniqueDiag appends a cloned non-empty label to dst up to
// maxToolOutputValidationDiagItems unique entries so borrowed gjson slices are
// never retained past request scope.
func appendBoundedUniqueDiag(dst *[]string, seen *map[string]struct{}, value string) {
	if value == "" || len(*dst) >= maxToolOutputValidationDiagItems {
		return
	}
	if *seen == nil {
		*seen = make(map[string]struct{}, maxToolOutputValidationDiagItems)
	}
	if _, exists := (*seen)[value]; exists {
		return
	}
	cloned := strings.Clone(value)
	(*seen)[cloned] = struct{}{}
	*dst = append(*dst, cloned)
}
