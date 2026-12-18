package requeststate

import (
	"context"
	"strings"
)

// guardian_affinity.go carries Guardian parent-session hashes and identifies
// bindings that child selection should protect.
// Guardian review requests can reuse their parent session's provider affinity.
// guardianParentAffinityKey separates parent-session affinity from other
// request context values.
type guardianParentAffinityKey struct{}

// GuardianParentAffinity identifies the validated review parent.
type GuardianParentAffinity struct{ CurrentSessionHash string }

// WithGuardianParentAffinity stores the supplied parent-session hashes in a
// derived context. Callers provide a nonnil parent and validated lineage;
// storing affinity does not perform authorization or trim the supplied hashes.
func WithGuardianParentAffinity(ctx context.Context, value GuardianParentAffinity) context.Context {
	return context.WithValue(ctx, guardianParentAffinityKey{}, value)
}

// GuardianParentAffinityFromContext returns stored hashes and reports presence
// when CurrentSessionHash is nonempty. Nil contexts and wrong value types
// report absent.
func GuardianParentAffinityFromContext(ctx context.Context) (GuardianParentAffinity, bool) {
	if ctx == nil {
		return GuardianParentAffinity{}, false
	}
	value, ok := ctx.Value(guardianParentAffinityKey{}).(GuardianParentAffinity)
	return value, ok && value.CurrentSessionHash != ""
}

// PreserveGuardianParentBinding reports whether the trimmed candidate hash
// equals the stored parent hash. The selector uses true to protect that
// sticky binding from child rebinding, and absent parent affinity yields false.
func PreserveGuardianParentBinding(ctx context.Context, hash string) bool {
	value, ok := GuardianParentAffinityFromContext(ctx)
	if !ok {
		return false
	}
	hash = strings.TrimSpace(hash)
	return hash != "" && hash == value.CurrentSessionHash
}
