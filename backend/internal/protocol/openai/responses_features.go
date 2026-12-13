package openai

import (
	"errors"
	"fmt"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// responses_features.go recognizes reasoning controls and media that depend
// on the Responses protocol. Codex can keep the original effort at the root
// for prefix caching while later configuration items select the active mode.
// Each request is read in order so switching back to a fixed effort also
// changes policy, routing and usage attribution.
//
// Client clock functions and hosted clock calls use different wire formats.
// Recognition keeps the caller's format intact. Only compact selection facts
// survive admission, so a scheduler or a completion task need not retain
// inline recordings or tool output frames.

// PersistentEffort labels usage and deadlines without adding a ranked effort
// or a new wire value to the Responses protocol.
const PersistentEffort = "persistent"

// ResponsesFeatures records protocol requirements for one validated Responses turn.
type ResponsesFeatures struct {
	Persistent    bool // active persistent mode
	TimingHistory bool // replayed Responses timing items
	HostedClock   bool // hosted clock declaration
	Audio         bool // inline audio input
	Video         bool // client video read protocol
	Lite          bool // Codex Lite transport
}

// ResponseReasoning identifies the last explicit effort and its wire location.
type ResponseReasoning struct {
	Effort     string // selected client value
	Path       string // path to the selected fixed effort
	UpdatePath string // selected configuration item, empty for root controls
	Hosted     bool   // explicit experimental deadline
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
	choice := reasoningAt(root.Get("reasoning"), "reasoning.effort")
	if !choice.Hosted && choice.Effort == "" {
		choice.Effort = root.Get("reasoning_effort").String()
		choice.Path = "reasoning_effort"
	}
	// Escaped type names must still be inspected. Avoid scanning large histories
	// for configuration items when no matching spelling can be present.
	if strings.Contains(root.Raw, "configuration_update") || strings.Contains(root.Raw, `\u`) {
		input, key := ResponsesInput(root)
		if input.IsArray() {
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
	}
	if choice.Hosted || (choice.Effort == "disabled" && (codex || hasCodexClock(root))) {
		choice.Effort = PersistentEffort
		choice.Path = ""
	}
	return choice
}

// reasoningAt extracts a selection from one reasoning control object.
func reasoningAt(node gjson.Result, path string) ResponseReasoning {
	effort := strings.TrimSpace(node.Get("effort").String())
	return ResponseReasoning{Effort: effort, Path: path, Hosted: node.Get("experimental.persistent").Exists()}
}

// hasCodexClock checks structured declarations in ordinary and Lite tool lists.
func hasCodexClock(root gjson.Result) bool {
	if hasClockNamespace(root.Get("tools")) {
		return true
	}
	found := false
	input, _ := ResponsesInput(root)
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
	selected := SelectedReasoning(body, codex)
	features := ResponsesFeatures{Persistent: selected.Persistent()}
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
	input, _ := ResponsesInput(root)
	input.ForEach(func(_, item gjson.Result) bool {
		switch item.Get("type").String() {
		case "configuration_update":
			err = validatePersistent(item.Get("reasoning"), features.HostedClock)
		case "video_metadata_call", "video_metadata_call_output", "video_read_call", "video_read_call_output":
			err = features.validateVideoItem(item)
			if err == nil && strings.TrimSpace(item.Get("call_id").String()) == "" {
				err = errors.New("video calls and results require call_id")
			}
			if err == nil && item.Get("output.audio").IsObject() {
				_, err = ParseInlineAudio(item.Get("output.audio"))
			}
		case "clock_call", "clock_call_output", "reasoning_deadline", "current_time_reminder":
			features.TimingHistory = true
		case "function_call_output", "custom_tool_call_output":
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

// IsResponsesTimingOrVideoItem identifies opaque replay items with upstream-owned
// identities. They never participate in local function-name or ID normalization.
func IsResponsesTimingOrVideoItem(kind string) bool {
	switch kind {
	case "clock_call", "clock_call_output", "reasoning_deadline", "current_time_reminder",
		"video_metadata_call", "video_metadata_call_output", "video_read_call", "video_read_call_output":
		return true
	}
	return false
}
