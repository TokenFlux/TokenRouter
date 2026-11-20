package ir

// essence.go defines protocol-independent semantic summary types for Requests
// and Responses. Law tests compare EssenceDoc values before and after applying
// encoder-reported Loss records so undocumented drops, mutations, or
// reorderings fail immediately without per-route hand-written wire snapshots.

// EssenceDoc captures the normalized, protocol-neutral semantic content of
// either an IR Request or an IR Response.
type EssenceDoc struct {
	System            []EssencePart           `json:"system,omitzero"`              // normalized leading system parts
	Messages          []EssenceMessage        `json:"messages,omitzero"`            // normalized conversation turns
	Tools             []EssenceTool           `json:"tools,omitzero"`               // normalized tool declarations
	ToolChoice        *EssenceToolChoice      `json:"tool_choice,omitzero"`         // normalized tool selection rule
	ParallelToolCalls *bool                   `json:"parallel_tool_calls,omitzero"` // parallel tool-call flag
	Sampling          Sampling                `json:"sampling,omitzero"`            // sampling and candidate parameters
	MaxOutputTokens   *int64                  `json:"max_output_tokens,omitzero"`   // output token cap
	Stop              []string                `json:"stop,omitzero"`                // custom stop sequences
	Reasoning         *EssenceReasoningConfig `json:"reasoning,omitzero"`           // reasoning request controls
	Output            *EssenceOutputFormat    `json:"output,omitzero"`              // structured output controls
	Parts             []EssencePart           `json:"parts,omitzero"`               // response output parts
	Finish            *Finish                 `json:"finish,omitzero"`              // response completion reason
	Usage             *Usage                  `json:"usage,omitzero"`               // response token usage buckets
	ServiceTier       string                  `json:"service_tier,omitzero"`        // requested or reported service tier
	HasExtra          bool                    `json:"has_extra,omitzero"`           // whether root Extra carried members
}

// EssenceMessage summarizes one conversation turn in an EssenceDoc.
type EssenceMessage struct {
	Role     Role          `json:"role"`               // message speaker role
	ID       string        `json:"id,omitzero"`        // wire message ID when tracked
	Parts    []EssencePart `json:"parts,omitzero"`     // ordered normalized parts
	HasExtra bool          `json:"has_extra,omitzero"` // whether Message.Extra carried members
}

// EssencePart summarizes one content, reasoning, tool, media, or opaque Part.
type EssencePart struct {
	Kind        PartKind            `json:"kind"`                 // part variant tag
	ID          string              `json:"id,omitzero"`          // wire item ID when tracked
	Text        string              `json:"text,omitzero"`        // text or refusal content
	Annotations []EssenceAnnotation `json:"annotations,omitzero"` // normalized text citations
	Reasoning   *EssenceReasoning   `json:"reasoning,omitzero"`   // normalized reasoning content
	Call        *EssenceToolCall    `json:"call,omitzero"`        // normalized tool invocation
	Result      *EssenceToolResult  `json:"result,omitzero"`      // normalized tool result
	Media       *EssenceMedia       `json:"media,omitzero"`       // normalized media descriptor
	OpaqueType  string              `json:"opaque_type,omitzero"` // origin:type tag for opaque parts
	CacheTTL    string              `json:"cache_ttl,omitzero"`   // cache breakpoint TTL or "ephemeral"
	HasExtra    bool                `json:"has_extra,omitzero"`   // whether Part.Extra carried members
}

// EssenceAnnotation summarizes a structured citation attached to text.
type EssenceAnnotation struct {
	Kind       string `json:"kind,omitzero"`        // citation kind label
	URL        string `json:"url,omitzero"`         // cited source URL
	Title      string `json:"title,omitzero"`       // cited source title
	StartIndex *int64 `json:"start_index,omitzero"` // start span offset
	EndIndex   *int64 `json:"end_index,omitzero"`   // end span offset
	HasExtra   bool   `json:"has_extra,omitzero"`   // whether Annotation.Extra carried members
}

// EssenceReasoning summarizes visible reasoning text, flags, and unpacked continuity token.
type EssenceReasoning struct {
	Segments []string      `json:"segments,omitzero"` // visible reasoning text segments
	Summary  bool          `json:"summary,omitzero"`  // summary reasoning flag
	Redacted bool          `json:"redacted,omitzero"` // redacted_thinking block flag
	Token    *EssenceToken `json:"token,omitzero"`    // unpacked scheme and raw issuer token
}

// EssenceToken summarizes a ReplayToken after gateway carrier envelope unpacking.
type EssenceToken struct {
	Scheme     string `json:"scheme,omitzero"`      // continuity scheme identifier
	ProviderID int64  `json:"provider_id,omitzero"` // optional account-bound provider ID
	Data       string `json:"data"`                 // underlying issuer token data
}

// EssenceToolCall summarizes an assistant tool call with canonicalized JSON arguments.
type EssenceToolCall struct {
	CallID    string        `json:"call_id"`        // call correlation identifier
	Tool      ToolRef       `json:"tool"`           // tool kind, namespace, and name
	Arguments string        `json:"arguments"`      // canonical JSON arguments or custom free text
	Token     *EssenceToken `json:"token,omitzero"` // call-bound continuity token
}

// EssenceToolResult summarizes a tool execution output part inside a tool turn.
type EssenceToolResult struct {
	CallID  string        `json:"call_id"`           // correlated call identifier
	Tool    ToolRef       `json:"tool,omitzero"`     // linked tool identity when resolved
	Content []EssencePart `json:"content,omitzero"`  // normalized text and media parts
	IsError bool          `json:"is_error,omitzero"` // error status flag
}

// EssenceMedia summarizes a media attachment by modality, MIME type, and payload hash.
type EssenceMedia struct {
	Type        MediaType `json:"type"`            // attachment media modality
	MIME        string    `json:"mime,omitzero"`   // normalized MIME type
	Source      string    `json:"source"`          // base64, url, or file_id
	ContentHash string    `json:"content_hash"`    // SHA-256 hex digest of Media.Data
	Name        string    `json:"name,omitzero"`   // optional attachment name
	Detail      string    `json:"detail,omitzero"` // optional image detail level
}

// EssenceTool summarizes a declared tool and canonical hashes of its schema or grammar.
type EssenceTool struct {
	Kind         ToolKind `json:"kind"`                   // declared tool category
	Namespace    string   `json:"namespace,omitzero"`     // namespace scope when present
	Name         string   `json:"name"`                   // declared tool name
	Description  string   `json:"description,omitzero"`   // human-readable tool description
	SchemaHash   string   `json:"schema_hash,omitzero"`   // SHA-256 hex digest of canonical InputSchema
	FormatHash   string   `json:"format_hash,omitzero"`   // SHA-256 hex digest of canonical Format
	Strict       *bool    `json:"strict,omitzero"`        // strict schema flag
	DeferLoading *bool    `json:"defer_loading,omitzero"` // deferred loading flag
	HostedType   string   `json:"hosted_type,omitzero"`   // origin:type tag for hosted tools
	CacheTTL     string   `json:"cache_ttl,omitzero"`     // cache breakpoint TTL or "ephemeral"
	HasExtra     bool     `json:"has_extra,omitzero"`     // whether Tool.Extra carried members
}

// EssenceToolChoice summarizes a Request's ToolChoice mode and allowed subset.
type EssenceToolChoice struct {
	Mode         ToolChoiceMode `json:"mode"`                   // tool choice mode
	Tool         ToolRef        `json:"tool,omitzero"`          // required tool reference
	AllowedTools []ToolRef      `json:"allowed_tools,omitzero"` // allowed tool subset
}

// EssenceReasoningConfig summarizes requested thinking mode, effort, and token budget.
type EssenceReasoningConfig struct {
	Mode             string `json:"mode,omitzero"`              // requested thinking mode
	Effort           string `json:"effort,omitzero"`            // reasoning effort tier
	BudgetTokens     *int64 `json:"budget_tokens,omitzero"`     // explicit token budget
	Summary          string `json:"summary,omitzero"`           // reasoning summary mode
	IncludeEncrypted bool   `json:"include_encrypted,omitzero"` // encrypted reasoning request flag
}

// EssenceOutputFormat summarizes structured response schema hashes and verbosity settings.
type EssenceOutputFormat struct {
	Kind       string `json:"kind,omitzero"`        // output format kind
	Name       string `json:"name,omitzero"`        // JSON schema name
	SchemaHash string `json:"schema_hash,omitzero"` // SHA-256 hex digest of canonical Schema
	Strict     *bool  `json:"strict,omitzero"`      // strict mode flag
	Verbosity  string `json:"verbosity,omitzero"`   // text verbosity level
}
