package exchange

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/moderationflow"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
)

// cyber_test.go checks scope admission and session writes before deferred completion.

type recordingCyberBlockCall struct {
	scope string
	keys  []string
}

type recordingCyberBlocks struct {
	calls []recordingCyberBlockCall
	next  *cyberTestPorts
}

// newCyberTest binds one recording fixture across cyber policy and runtime operations.
func newCyberTest(p *cyberTestPorts) *gatewayhttp.CyberHandler {
	return gatewayhttp.NewCyberHandler(p, p, p, moderationflow.Runtime{Tasks: p, Blocks: p, Ops: p})
}

func (r *recordingCyberBlocks) MarkCyberSessionBlocked(ctx context.Context, scope string, keys []string) {
	r.calls = append(r.calls, recordingCyberBlockCall{scope: scope, keys: append([]string(nil), keys...)})
	if r.next != nil {
		r.next.MarkCyberSessionBlocked(ctx, scope, keys)
	}
}

// TestCyberPolicyScopeDedupAndBackgroundOrder records in-scope evidence twice
// before executing its captured task. Scope admission precedes session blocking,
// repeated calls deduplicate before scope/block/warning/dispatch, and a plan's
// ScopeKey is never passed as an exact BlockKey to Dispatch.
func TestCyberPolicyScopeDedupAndBackgroundOrder(t *testing.T) {
	p := &cyberTestPorts{scope: true, mark: moderationflow.Mark{Message: "warning", Body: "original", UpstreamStatus: 403}}
	blocks := &recordingCyberBlocks{next: p}
	h := gatewayhttp.NewCyberHandler(p, p, p, moderationflow.Runtime{Tasks: p, Blocks: blocks, Ops: p})
	c, _ := prefaceContext("body")
	call := gatewayhttp.CyberPolicyCall{Key: prefaceKey(), Model: "model", Plan: moderationflow.BlockPlan{ScopeKey: "scope", Keys: []string{"key"}}}
	require.True(t, h.RecordPolicy(c, call))
	require.Equal(t, []string{"scope", "block", "warning", "submit"}, p.events)
	require.True(t, c.GetBool(gatewayhttp.CyberPolicyRecordedKey))
	require.True(t, c.GetBool(gatewayhttp.CyberWarningRecordedKey))
	require.Equal(t, []recordingCyberBlockCall{{scope: "scope", keys: []string{"key"}}}, blocks.calls)
	p.mark.Body = "changed"
	call.Model = "changed"
	require.True(t, h.RecordPolicy(c, call))
	require.Equal(t, []string{"scope", "block", "warning", "submit"}, p.events)
	require.Len(t, blocks.calls, 1)
	p.task()
	require.Equal(t, "original", p.entry.ErrorBody)
	require.Equal(t, "model", p.entry.Model)
	require.Equal(t, []string{"submit", "ops"}, p.events[len(p.events)-2:])
	require.Len(t, blocks.calls, 1, "Dispatch must not write Plan.ScopeKey as an exact BlockKey")
}

// TestCyberPolicyExplicitSessionKey protects a standalone session identifier
// without a transcript scope. Empty plans must not write anything.
func TestCyberPolicyExplicitSessionKey(t *testing.T) {
	for _, explicit := range []string{"session-key", ""} {
		p := &cyberTestPorts{scope: true, mark: moderationflow.Mark{Message: "warning", UpstreamStatus: 403}}
		blocks := &recordingCyberBlocks{next: p}
		h := gatewayhttp.NewCyberHandler(p, p, p, moderationflow.Runtime{Tasks: p, Blocks: blocks, Ops: p})
		c, _ := prefaceContext("body")
		plan := moderationflow.BuildBlockPlan(explicit, nil, "unused")
		call := gatewayhttp.CyberPolicyCall{Key: prefaceKey(), Provider: &moderationflow.Provider{ID: 4}, Model: "model", Plan: plan}
		require.True(t, h.RecordPolicy(c, call))
		require.True(t, h.RecordPolicy(c, call))
		if explicit == "" {
			require.Empty(t, blocks.calls)
		} else {
			require.Equal(t, []recordingCyberBlockCall{{keys: []string{explicit}}}, blocks.calls)
		}
		before := len(blocks.calls)
		require.NotNil(t, p.task)
		p.task()
		require.Len(t, blocks.calls, before)
	}
}

// TestCyberPolicyOutOfScopeSkipsSessionWrite supplies absent scope or a
// scope-read error with a block plan. Both cases must skip MarkBeforeScope,
// leave the handled flag false, and submit no task.
func TestCyberPolicyOutOfScopeSkipsSessionWrite(t *testing.T) {
	for _, scopeErr := range []error{nil, errors.New("scope unavailable")} {
		p := &cyberTestPorts{scopeErr: scopeErr}
		h := newCyberTest(p)
		c, _ := prefaceContext("body")
		require.False(t, h.RecordPolicy(c, gatewayhttp.CyberPolicyCall{Key: prefaceKey(), Plan: moderationflow.BlockPlan{ScopeKey: "scope", Keys: []string{"key"}}}))
		require.Equal(t, []string{"scope"}, p.events)
		require.False(t, c.GetBool(gatewayhttp.CyberPolicyRecordedKey))
		require.Nil(t, p.task)
	}
}

// TestCyberMetaUsesResolvedActorIdentity verifies Meta resolves team-key actor
// identity via ResolveContentModerationIdentity rather than key.UserID.
func TestCyberMetaUsesResolvedActorIdentity(t *testing.T) {
	p := &cyberTestPorts{}
	h := newCyberTest(p)
	c, _ := prefaceContext("body")
	key := prefaceKey()
	key.UserID = 10
	key.ActorUser = &identity.User{ID: 77, Email: "actor@example.com"}
	meta := h.Meta(c, key, nil, "gpt-5", "openai", false, "blk")
	require.Equal(t, int64(77), meta.UserID)
}

// TestCyberSessionBlockPreservesScopeAndDedicatedOps finds a blocked session
// after enablement and group scope. The response must be forbidden with
// the stable block code and dedicated Ops marker; an out-of-scope case
// must stop its trace before lookup or Ops submission.
func TestCyberSessionBlockPreservesScopeAndDedicatedOps(t *testing.T) {
	p := &cyberTestPorts{enabled: true, scope: true, found: "blocked"}
	c, w := prefaceContext("body")
	require.True(t, newCyberTest(p).RejectSession(c, prefaceKey(), nil, "model", gatewayhttp.CyberBlockChat))
	require.Equal(t, 403, w.Code)
	require.Contains(t, w.Body.String(), "session_blocked_by_cyber_policy")
	require.Equal(t, []string{"enabled", "group", "find", "ops"}, p.events)
	require.True(t, gatewayhttp.IsOpsDedicatedErrorRecorded(c))
	p = &cyberTestPorts{enabled: true, scope: false}
	c, _ = prefaceContext("body")
	require.False(t, newCyberTest(p).RejectSession(c, prefaceKey(), nil, "model", gatewayhttp.CyberBlockResponses))
	require.Equal(t, []string{"enabled", "group"}, p.events)
}

// TestOrdinaryModerationFailureRemainsFailOpen supplies a moderation Check
// error through the fixture. The wrapper must return no decision and leave
// its callback trace empty for this request, allowing the caller to continue preparation.
func TestOrdinaryModerationFailureRemainsFailOpen(t *testing.T) {
	p := &cyberTestPorts{}
	c, _ := prefaceContext("body")
	require.Nil(t, gatewayhttp.RunContentModeration(p, c, nil, p, prefaceKey(), authctx.AuthSubject{UserID: 42}, "openai_responses", "m", []byte("body")))
	require.Empty(t, p.events)
}
