package anthropic

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// message_cache_test.go tests prompt-cache breakpoint detection, cleanup,
// explicit and top-level injection, four-breakpoint quota enforcement with
// top-level markers, mixed-TTL ordering protection, and 5m TTL stripping.

// TestHasAnyCacheControl checks top-level, block-level, and unmarked payloads.
// Detection must recognize markers in every supported section and return false
// when no cache_control field exists.
func TestHasAnyCacheControl(t *testing.T) {
	require.False(t, HasAnyCacheControl([]byte(`{"messages":[{"role":"user","content":"hi"}]}`)))
	require.True(t, HasAnyCacheControl([]byte(`{"cache_control":{"type":"ephemeral"},"messages":[]}`)))
	require.True(t, HasAnyCacheControl([]byte(`{"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],"messages":[]}`)))
	require.True(t, HasAnyCacheControl([]byte(`{"tools":[{"name":"t","input_schema":{},"cache_control":{"type":"ephemeral"}}],"messages":[]}`)))
	require.True(t, HasAnyCacheControl([]byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`)))
}

// TestStripMessageCacheControl supplies cache markers on message, system, and
// tool blocks. Only the message marker is removed while system and tool markers
// survive for their own preparation steps.
func TestStripMessageCacheControl(t *testing.T) {
	body := []byte(`{"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],"tools":[{"name":"t","input_schema":{},"cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`)
	out := StripMessageCacheControl(body)
	require.False(t, gjson.GetBytes(out, "messages.0.content.0.cache_control").Exists())
	require.True(t, gjson.GetBytes(out, "system.0.cache_control").Exists())
	require.True(t, gjson.GetBytes(out, "tools.0.cache_control").Exists())
}

// TestStripAllBlockCacheControl supplies markers across top-level, system,
// tool, and message sections. Block-level markers must be removed while the
// root cache_control object remains intact for top-level automatic caching.
func TestStripAllBlockCacheControl(t *testing.T) {
	body := []byte(`{"cache_control":{"type":"ephemeral"},"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],"tools":[{"name":"t","input_schema":{},"cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`)
	out := StripAllBlockCacheControl(body)
	require.True(t, gjson.GetBytes(out, "cache_control").Exists())
	require.False(t, gjson.GetBytes(out, "system.0.cache_control").Exists())
	require.False(t, gjson.GetBytes(out, "tools.0.cache_control").Exists())
	require.False(t, gjson.GetBytes(out, "messages.0.content.0.cache_control").Exists())
}

// TestApplyExplicitCacheBreakpoints_FullBudgetPlacesAllFourTiers supplies
// tools, system, and four messages with no existing markers. Injection places
// ephemeral markers without explicit ttl across tools, system, the final
// message, and the second-to-last user turn within the four-breakpoint limit.
func TestApplyExplicitCacheBreakpoints_FullBudgetPlacesAllFourTiers(t *testing.T) {
	body := []byte(`{"system":[{"type":"text","text":"sys"}],"tools":[{"name":"lookup","input_schema":{}},{"name":"deferred","defer_loading":true,"input_schema":{}}],"messages":[{"role":"user","content":[{"type":"text","text":"q1"}]},{"role":"assistant","content":[{"type":"text","text":"a1"}]},{"role":"user","content":[{"type":"text","text":"q2"}]},{"role":"assistant","content":[{"type":"text","text":"a2"}]}]}`)
	out := ApplyExplicitCacheBreakpoints(body, false, false)

	require.Equal(t, "ephemeral", gjson.GetBytes(out, "tools.0.cache_control.type").String())
	require.False(t, gjson.GetBytes(out, "tools.0.cache_control.ttl").Exists())
	require.False(t, gjson.GetBytes(out, "tools.1.cache_control").Exists())
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "system.0.cache_control.type").String())
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "messages.3.content.0.cache_control.type").String())
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "messages.0.content.0.cache_control.type").String())
	require.Equal(t, 4, strings.Count(string(out), `"cache_control"`))
}

// TestApplyExplicitCacheBreakpoints_SkipsThinkingAndPromotesStringContent
// supplies a quoted string system prompt and an assistant message ending in
// blank text and thinking blocks. System text must be promoted with valid JSON
// escaping, and the message marker must land on the preceding non-blank text
// block.
func TestApplyExplicitCacheBreakpoints_SkipsThinkingAndPromotesStringContent(t *testing.T) {
	body := []byte(`{"system":"be \"helpful\"","messages":[{"role":"assistant","content":[{"type":"text","text":"answer"},{"type":"text","text":"   "},{"type":"thinking","thinking":"step","signature":"sig"}]}]}`)
	out := ApplyExplicitCacheBreakpoints(body, false, false)

	require.True(t, gjson.GetBytes(out, "system").IsArray())
	require.Equal(t, `be "helpful"`, gjson.GetBytes(out, "system.0.text").String())
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "system.0.cache_control.type").String())
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "messages.0.content.0.cache_control.type").String())
	require.False(t, gjson.GetBytes(out, "messages.0.content.1.cache_control").Exists())
	require.False(t, gjson.GetBytes(out, "messages.0.content.2.cache_control").Exists())
}

// TestApplyExplicitCacheBreakpoints_RespectsExisting1hOrdering prevents
// inserting a five-minute marker in tools or system ahead of an existing 1h
// message marker when TTL is not uniformly rewritten. Setting uniformTTL true
// allows full injection because the subsequent TTL pass unifies every marker.
func TestApplyExplicitCacheBreakpoints_RespectsExisting1hOrdering(t *testing.T) {
	body := []byte(`{"system":[{"type":"text","text":"sys"}],"tools":[{"name":"t","input_schema":{}}],"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]}`)

	followOut := ApplyExplicitCacheBreakpoints(body, false, false)
	require.False(t, gjson.GetBytes(followOut, "system.0.cache_control").Exists())
	require.False(t, gjson.GetBytes(followOut, "tools.0.cache_control").Exists())
	require.Equal(t, "1h", gjson.GetBytes(followOut, "messages.0.content.0.cache_control.ttl").String())

	uniformOut := ApplyExplicitCacheBreakpoints(body, false, true)
	require.Equal(t, "ephemeral", gjson.GetBytes(uniformOut, "system.0.cache_control.type").String())
	require.Equal(t, "ephemeral", gjson.GetBytes(uniformOut, "tools.0.cache_control.type").String())
}

// TestEnforceCacheControlLimit_CountsTopLevelSlot supplies five combined
// markers consisting of one top-level cache_control and four block markers.
// Enforcement must count the root marker toward MaxCacheControlBlocks and trim
// excess block markers down to four total slots.
func TestEnforceCacheControlLimit_CountsTopLevelSlot(t *testing.T) {
	body := []byte(`{"cache_control":{"type":"ephemeral"},"system":[{"type":"text","text":"s1","cache_control":{"type":"ephemeral"}}],"tools":[{"name":"t","input_schema":{},"cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"text","text":"m1","cache_control":{"type":"ephemeral"}},{"type":"text","text":"m2","cache_control":{"type":"ephemeral"}}]}]}`)
	out := EnforceCacheControlLimit(body)
	require.Equal(t, 4, strings.Count(string(out), `"cache_control"`))
	require.True(t, gjson.GetBytes(out, "cache_control").Exists())
	require.False(t, gjson.GetBytes(out, "tools.0.cache_control").Exists())
}

// TestStripEphemeralCacheControlTTL supplies 1h and 5m ttl fields on ephemeral
// and persistent markers across top-level, system, tool, and message blocks.
// Every ephemeral marker must lose its ttl field while persistent controls
// remain unchanged.
func TestStripEphemeralCacheControlTTL(t *testing.T) {
	body := []byte(`{"cache_control":{"type":"ephemeral","ttl":"1h"},"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral","ttl":"1h"}}],"tools":[{"name":"t","input_schema":{},"cache_control":{"type":"ephemeral","ttl":"5m"}}],"messages":[{"role":"user","content":[{"type":"text","text":"a","cache_control":{"type":"ephemeral","ttl":"1h"}},{"type":"text","text":"b","cache_control":{"type":"persistent","ttl":"1h"}}]}]}`)
	out := StripEphemeralCacheControlTTL(body)
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "cache_control.type").String())
	require.False(t, gjson.GetBytes(out, "cache_control.ttl").Exists())
	require.False(t, gjson.GetBytes(out, "system.0.cache_control.ttl").Exists())
	require.False(t, gjson.GetBytes(out, "tools.0.cache_control.ttl").Exists())
	require.False(t, gjson.GetBytes(out, "messages.0.content.0.cache_control.ttl").Exists())
	require.Equal(t, "1h", gjson.GetBytes(out, "messages.0.content.1.cache_control.ttl").String())
}

// TestStripTopLevelCacheControl removes a root-level cache_control object while
// leaving block markers in system, tools, and messages untouched. Bodies without
// a root cache_control field must return unchanged bytes.
func TestStripTopLevelCacheControl(t *testing.T) {
	body := []byte(`{"cache_control":{"type":"ephemeral","ttl":"1h"},"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`)
	out := StripTopLevelCacheControl(body)
	require.False(t, gjson.GetBytes(out, "cache_control").Exists())
	require.True(t, gjson.GetBytes(out, "system.0.cache_control").Exists())
	require.True(t, gjson.GetBytes(out, "messages.0.content.0.cache_control").Exists())

	noTop := []byte(`{"messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, string(noTop), string(StripTopLevelCacheControl(noTop)))
}

// TestApplyExplicitCacheBreakpoints_TopLevelInteraction checks both rewrite and
// non-rewrite paths when the request carries a root 1h cache_control marker.
// Rewrite mode must clear the root marker before placing explicit breakpoints,
// whereas non-rewrite mode under follow_request must avoid placing five-minute
// markers ahead of the retained root 1h marker.
func TestApplyExplicitCacheBreakpoints_TopLevelInteraction(t *testing.T) {
	body := []byte(`{"cache_control":{"type":"ephemeral","ttl":"1h"},"system":[{"type":"text","text":"sys"}],"tools":[{"name":"t","input_schema":{}}],"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`)

	followOut := ApplyExplicitCacheBreakpoints(body, false, false)
	require.Equal(t, "1h", gjson.GetBytes(followOut, "cache_control.ttl").String())
	require.False(t, gjson.GetBytes(followOut, "messages.0.content.0.cache_control").Exists())
	require.False(t, gjson.GetBytes(followOut, "system.0.cache_control").Exists())
	require.False(t, gjson.GetBytes(followOut, "tools.0.cache_control").Exists())

	rewriteOut := ApplyExplicitCacheBreakpoints(body, true, false)
	require.False(t, gjson.GetBytes(rewriteOut, "cache_control").Exists())
	require.Equal(t, "ephemeral", gjson.GetBytes(rewriteOut, "messages.0.content.0.cache_control.type").String())
	require.Equal(t, "ephemeral", gjson.GetBytes(rewriteOut, "system.0.cache_control.type").String())
	require.Equal(t, "ephemeral", gjson.GetBytes(rewriteOut, "tools.0.cache_control.type").String())
}

// TestApplyExplicitCacheBreakpoints_ScansBackwardPastNonCacheableTurns supplies
// a four-turn conversation ending in a thinking-only assistant turn and a
// five-turn conversation whose second-to-last user turn is blank. Tail and
// earlier anchors must fall back backward to the nearest cacheable turns.
func TestApplyExplicitCacheBreakpoints_ScansBackwardPastNonCacheableTurns(t *testing.T) {
	thinkingTail := []byte(`{"messages":[` +
		`{"role":"user","content":[{"type":"text","text":"q1"}]},` +
		`{"role":"assistant","content":[{"type":"text","text":"a1"}]},` +
		`{"role":"user","content":[{"type":"text","text":"q2"}]},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"step","signature":"sig"}]}` +
		`]}`)
	outTail := ApplyExplicitCacheBreakpoints(thinkingTail, false, false)
	require.False(t, gjson.GetBytes(outTail, "messages.3.content.0.cache_control").Exists())
	require.Equal(t, "ephemeral", gjson.GetBytes(outTail, "messages.2.content.0.cache_control.type").String())
	require.Equal(t, "ephemeral", gjson.GetBytes(outTail, "messages.0.content.0.cache_control.type").String())

	blankEarlierUser := []byte(`{"messages":[` +
		`{"role":"user","content":[{"type":"text","text":"q1"}]},` +
		`{"role":"assistant","content":[{"type":"text","text":"a1"}]},` +
		`{"role":"user","content":[{"type":"text","text":"   "}]},` +
		`{"role":"assistant","content":[{"type":"text","text":"a2"}]},` +
		`{"role":"user","content":[{"type":"text","text":"q3"}]}` +
		`]}`)
	outBlank := ApplyExplicitCacheBreakpoints(blankEarlierUser, false, false)
	require.Equal(t, "ephemeral", gjson.GetBytes(outBlank, "messages.4.content.0.cache_control.type").String())
	require.False(t, gjson.GetBytes(outBlank, "messages.2.content.0.cache_control").Exists())
	require.Equal(t, "ephemeral", gjson.GetBytes(outBlank, "messages.0.content.0.cache_control.type").String())
}

// TestSetTopLevelCacheControl runs on an unmarked request body and on a body
// already declaring a root 1h marker. Unmarked bodies receive an untimed
// ephemeral root marker, while existing root markers stay unchanged.
func TestSetTopLevelCacheControl(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hi"}]}`)
	out := SetTopLevelCacheControl(body)
	require.Equal(t, "ephemeral", gjson.GetBytes(out, "cache_control.type").String())
	require.False(t, gjson.GetBytes(out, "cache_control.ttl").Exists())

	existing := []byte(`{"cache_control":{"type":"ephemeral","ttl":"1h"},"messages":[]}`)
	require.Equal(t, string(existing), string(SetTopLevelCacheControl(existing)))
}
