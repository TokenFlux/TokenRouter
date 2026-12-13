package openai

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// responses_features.go recognizes reasoning controls, continuation item roles,
// and media that depend on the Responses protocol. Codex can keep the original
// effort at the root for prefix caching while later configuration items select
// the active mode. Each request is read in order so switching back to a fixed
// effort also changes policy, routing and usage attribution.
//
// Client clock functions and hosted clock calls use different wire formats, and
// paired clock or video calls retain upstream-issued identifiers rather than
// local Codex prefix rewrites. Recognition keeps the caller's format intact.
// Only compact selection facts survive admission, so a scheduler or completion
// task need not retain inline recordings or tool output frames.

// PersistentEffort labels usage and deadlines without adding a ranked effort
// or a new wire value to the Responses protocol.
const PersistentEffort = "persistent"

// ResponsesFeatures records protocol requirements and client context for one
// validated Responses turn.
type ResponsesFeatures struct {
	// Reasoning holds the pre-policy selection parsed during admission. Its strings
	// are detached from the request buffer so later body rewrites cannot mutate it.
	Reasoning     ResponseReasoning
	Persistent    bool // active persistent mode
	TimingHistory bool // replayed Responses timing items
	HostedClock   bool // hosted clock declaration
	Audio         bool // inline audio input
	Video         bool // client video read protocol
	Lite          bool // Codex Lite transport
	Codex         bool // recognized official Codex client identity
	// InheritedEffort reports that a WebSocket continuation inherited an earlier
	// turn's configuration update rather than selecting its pinned root effort.
	InheritedEffort bool
}

// ResponseReasoning identifies the last explicit effort and its wire location.
type ResponseReasoning struct {
	Effort     string // selected client value
	Path       string // path to the selected fixed effort
	UpdatePath string // selected configuration item, empty for root controls
	Hosted     bool   // explicit experimental deadline
}

// responsesItemTraits classifies one Responses input or output item label across
// continuation pairing, local Codex normalization, and native feature gates.
type responsesItemTraits struct {
	call        bool // item establishes call_id context for a paired output
	output      bool // item supplies output requiring a matching call_id
	codexLocal  bool // item participates in local Codex call_id and name repair
	timing      bool // item carries hosted clock or persistent deadline history
	video       bool // item carries client video metadata or frame reads
	partsOutput bool // item output field may contain structured content parts
}

// Persistent reports whether the effective selection came from a recognized
// activation. Literal client effort strings alone cannot select this mode.
func (r ResponseReasoning) Persistent() bool {
	return r.Effort == PersistentEffort && r.Path == ""
}

// Native reports whether a conversion would lose required Responses semantics.
func (f ResponsesFeatures) Native() bool {
	return f.Persistent || f.HostedClock || f.TimingHistory || f.Audio || f.Video
}

// HasKeywordOrASCIIEscape reports whether raw contains keyword literally or an
// ASCII JSON Unicode escape (\u00xx) that could spell an ASCII identifier.
// Non-ASCII escapes such as \u4e2d cannot decode to protocol keywords and
// therefore keep the caller's fast path intact.
func HasKeywordOrASCIIEscape(raw []byte, keyword string) bool {
	return bytes.Contains(raw, []byte(keyword)) || bytes.Contains(raw, []byte(`\u00`))
}

// hasKeywordOrASCIIEscapeString checks a borrowed JSON string view for keyword
// or an ASCII Unicode escape prefix.
func hasKeywordOrASCIIEscapeString(raw, keyword string) bool {
	return strings.Contains(raw, keyword) || strings.Contains(raw, `\u00`)
}

// lookupResponsesItem returns the classification traits for an exact Responses
// item type label. Callers trim surrounding whitespace when their wire boundary
// permits padded type strings.
func lookupResponsesItem(kind string) (responsesItemTraits, bool) {
	switch kind {
	case "function_call", "tool_call", "local_shell_call", "tool_search_call", "custom_tool_call", "mcp_tool_call":
		return responsesItemTraits{call: true, codexLocal: true}, true
	case "function_call_output", "custom_tool_call_output":
		return responsesItemTraits{output: true, codexLocal: true, partsOutput: true}, true
	case "tool_search_output", "mcp_tool_call_output":
		return responsesItemTraits{output: true, codexLocal: true}, true
	case "clock_call":
		return responsesItemTraits{call: true, timing: true}, true
	case "clock_call_output":
		return responsesItemTraits{output: true, timing: true}, true
	case "reasoning_deadline", "current_time_reminder":
		return responsesItemTraits{timing: true}, true
	case "video_metadata_call", "video_read_call":
		return responsesItemTraits{call: true, video: true}, true
	case "video_metadata_call_output", "video_read_call_output":
		return responsesItemTraits{output: true, video: true}, true
	default:
		return responsesItemTraits{}, false
	}
}

// IsResponsesCallContextItemType reports whether typ (after trimming
// whitespace) establishes call_id context for Responses continuations,
// including standard Codex tool calls, hosted clock calls, and client video calls.
func IsResponsesCallContextItemType(typ string) bool {
	traits, ok := lookupResponsesItem(strings.TrimSpace(typ))
	return ok && traits.call
}

// IsResponsesCallOutputItemType reports whether typ (after trimming whitespace)
// is a paired Responses call output requiring matching call_id context or an
// active previous_response_id continuation.
func IsResponsesCallOutputItemType(typ string) bool {
	traits, ok := lookupResponsesItem(strings.TrimSpace(typ))
	return ok && traits.output
}

// IsResponsesTimingOrVideoItem identifies opaque replay items with
// upstream-owned identities. They never participate in local function-name or
// ID normalization.
func IsResponsesTimingOrVideoItem(kind string) bool {
	traits, ok := lookupResponsesItem(strings.TrimSpace(kind))
	return ok && (traits.timing || traits.video)
}

// IsResponsesStructuredToolOutputItem reports whether kind can carry a
// structured array of content parts (such as text, images, or inline audio) in
// its output field.
func IsResponsesStructuredToolOutputItem(kind string) bool {
	traits, ok := lookupResponsesItem(strings.TrimSpace(kind))
	return ok && traits.partsOutput
}

// ResponsesInput returns the effective item array or scalar input and its
// wire key. OAuth promotes prompt only for an absent or null input. Limit
// alias inspection to arrays so a public prompt template remains opaque.
// The returned view borrows the original request bytes.
func ResponsesInput(root gjson.Result) (gjson.Result, string) {
	input := root.Get("input")
	if input.Type == gjson.Null {
		if prompt := root.Get("prompt"); prompt.IsArray() {
			return prompt, "prompt"
		}
	}
	return input, "input"
}

// SelectedReasoning reads the effective control without modifying a request.
// The client flag must refer to the original client identity. An ordinary
// disabled effort has no persistent meaning without Codex identity or its
// clock namespace. The caller retains responsibility for validating conflicts.
//
// A sequence of configuration updates is a replay log. Only entries that
// select reasoning change the current value. An unrelated update leaves the
// prior selection intact, including its original path for policy rewriting.
func SelectedReasoning(body []byte, codex bool) ResponseReasoning {
	root := wirejson.ParseView(body)
	input, key := ResponsesInput(root)
	return selectedReasoningFromRoot(root, input, key, codex)
}

// selectedReasoningFromRoot resolves the active reasoning selection from an
// already parsed root object and effective input view, detaching retained
// strings from the underlying request buffer.
func selectedReasoningFromRoot(root, input gjson.Result, key string, codex bool) ResponseReasoning {
	choice := reasoningAt(root.Get("reasoning"), "reasoning.effort")
	if !choice.Hosted && choice.Effort == "" {
		choice.Effort = strings.Clone(strings.TrimSpace(root.Get("reasoning_effort").String()))
		choice.Path = "reasoning_effort"
	}
	// Escaped ASCII type names (\u00xx) must still be inspected. Avoid scanning
	// large histories when neither configuration_update nor an ASCII escape exists.
	if hasKeywordOrASCIIEscapeString(root.Raw, "configuration_update") && input.IsArray() {
		input.ForEach(func(index, item gjson.Result) bool {
			if item.Get("type").String() == "configuration_update" {
				path := fmt.Sprintf("%s.%d", key, index.Int())
				update := reasoningAt(item.Get("reasoning"), path+".reasoning.effort")
				if update.Hosted || update.Effort != "" {
					update.UpdatePath = path
					choice = update
				}
			}
			return true
		})
	}
	if choice.Hosted || (choice.Effort == "disabled" && (codex || hasCodexClock(root, input))) {
		choice.Effort = PersistentEffort
		choice.Path = ""
	}
	return choice
}

// reasoningAt extracts a detached selection from one reasoning control object.
func reasoningAt(node gjson.Result, path string) ResponseReasoning {
	effort := strings.Clone(strings.TrimSpace(node.Get("effort").String()))
	return ResponseReasoning{Effort: effort, Path: path, Hosted: node.Get("experimental.persistent").Exists()}
}

// hasCodexClock checks structured declarations in ordinary and Lite tool lists.
func hasCodexClock(root, input gjson.Result) bool {
	if hasClockNamespace(root.Get("tools")) {
		return true
	}
	found := false
	input.ForEach(func(_, item gjson.Result) bool {
		found = item.Get("type").String() == "additional_tools" && hasClockNamespace(item.Get("tools"))
		return !found
	})
	return found
}

// hasClockNamespace recognizes Codex time functions inside a named clock namespace.
func hasClockNamespace(tools gjson.Result) bool {
	found := false
	tools.ForEach(func(_, tool gjson.Result) bool {
		if tool.Get("type").String() == "namespace" && tool.Get("name").String() == "clock" {
			found = tool.Get(`tools.#(name=="curr_time")`).Exists() || tool.Get(`tools.#(name=="sleep")`).Exists()
		}
		return !found
	})
	return found
}

// InspectResponses validates request-local controls before candidate selection.
// Callers supply a validated JSON object and original client identity. Each
// input item contributes its own transport requirements even after a later
// update changes the reasoning mode. A malformed combination returns a local
// error before credentials or capacity are consumed.
//
// Video tool results can be sent without repeating the reference when the
// server owns the previous response. The client still declares the tool.
// Neither file ownership nor background job completion can be resolved from
// a request to the synchronous gateway.
// @project-doc docs/interfaces/openai_upstream.md#responses_native_features
func InspectResponses(body []byte, codex bool) (ResponsesFeatures, error) {
	root := wirejson.ParseView(body)
	input, key := ResponsesInput(root)
	selected := selectedReasoningFromRoot(root, input, key, codex)
	features := ResponsesFeatures{
		Reasoning:  selected,
		Persistent: selected.Persistent(),
		Codex:      codex,
	}
	var err error
	root.Get("tools").ForEach(func(_, tool gjson.Result) bool {
		switch tool.Get("type").String() {
		case "clock":
			features.HostedClock = true
		case "video_read":
			features.Video = true
			err = validateVideoExecution(tool)
		}
		return err == nil
	})
	if err != nil {
		return features, err
	}
	if err = validatePersistent(root.Get("reasoning"), features.HostedClock); err != nil {
		return features, err
	}
	if root.Get("reasoning.experimental.persistent").Exists() && root.Get("reasoning_effort").Type != gjson.Null {
		return features, errors.New("persistent reasoning cannot include reasoning_effort")
	}
	input.ForEach(func(_, item gjson.Result) bool {
		kind := item.Get("type").String()
		if kind == "configuration_update" {
			err = validatePersistent(item.Get("reasoning"), features.HostedClock)
			return err == nil
		}
		traits, ok := lookupResponsesItem(kind)
		switch {
		case ok && traits.video:
			err = features.validateVideoItem(item)
			if err == nil && strings.TrimSpace(item.Get("call_id").String()) == "" {
				err = errors.New("video calls and results require call_id")
			}
			if err == nil && item.Get("output.audio").IsObject() {
				_, err = ParseInlineAudio(item.Get("output.audio"))
			}
		case ok && traits.timing:
			features.TimingHistory = true
		case ok && traits.partsOutput:
			err = features.inspectParts(item.Get("output"))
		default:
			err = features.inspectParts(item.Get("content"))
		}
		return err == nil
	})
	if err == nil && features.Native() && root.Get("background").Bool() {
		err = errors.New("background mode is unavailable for persistent reasoning, audio and video requests")
	}
	return features, err
}

// validatePersistent checks hosted controls on a root or configuration update.
func validatePersistent(reasoning gjson.Result, clock bool) error {
	p := reasoning.Get("experimental.persistent")
	if !p.Exists() {
		return nil
	}
	if p.Get("deadline").String() != "24h" {
		return errors.New("reasoning.experimental.persistent.deadline must be 24h")
	}
	if reasoning.Get("effort").Type != gjson.Null {
		return errors.New("persistent reasoning cannot include reasoning.effort")
	}
	if !clock {
		return errors.New("persistent reasoning requires the hosted clock tool")
	}
	return nil
}

// inspectParts validates media only at content positions, leaving arbitrary
// function arguments, text strings and JSON schemas untouched. The receiver
// accumulates requirements across all messages in one request.
func (f *ResponsesFeatures) inspectParts(parts gjson.Result) error {
	if !parts.IsArray() {
		return nil
	}
	var err error
	parts.ForEach(func(_, part gjson.Result) bool {
		switch part.Get("type").String() {
		case "input_audio":
			if part.Get("input_audio").Exists() && !part.Get("audio_url").Exists() && !part.Get("file_id").Exists() {
				return true
			}
			f.Audio = true
			_, err = ParseInlineAudio(part)
		case "input_video_reference":
			err = f.validateVideoItem(part)
			if err == nil && strings.TrimSpace(part.Get("video_id").String()) == "" {
				err = errors.New("client video requires video_id")
			}
		}
		return err == nil
	})
	return err
}

// validateVideoItem requires the client tool for references and their history.
func (f ResponsesFeatures) validateVideoItem(item gjson.Result) error {
	if !f.Video {
		return errors.New("video input requires a video_read tool with execution client")
	}
	return validateVideoExecution(item)
}

// validateVideoExecution excludes files whose ownership cannot be established.
func validateVideoExecution(item gjson.Result) error {
	execution := item.Get("execution")
	// Metadata results may omit execution on a client-declared tool. Explicit
	// server execution and every non-null file reference remain unsupported.
	client := execution.String() == "client" || (!execution.Exists() && item.Get("type").String() == "video_metadata_call_output")
	if !client || item.Get("file_id").Type != gjson.Null {
		return errors.New("video files are unsupported, use video_read with execution client and video_id")
	}
	return nil
}
