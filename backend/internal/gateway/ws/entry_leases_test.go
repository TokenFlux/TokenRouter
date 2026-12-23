package ws

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/pkg/requestcontext"
)

// entry_leases_test.go checks later-turn admission rollback and release ordering.

type recordedAdmission struct {
	EntryPorts
	failure string
	events  []string
}

func (r *recordedAdmission) add(event string) { r.events = append(r.events, event) }
func (r *recordedAdmission) AcquireUser(context.Context) (func(), bool, error) {
	r.add("user")
	if r.failure == "user" {
		return nil, false, nil
	}
	return func() { r.add("release-user") }, true, nil
}

func (r *recordedAdmission) AuthorizeTurn(context.Context) error {
	r.add("authorize")
	if r.failure == "authorize" {
		return errors.New("funding changed")
	}
	return nil
}

func (r *recordedAdmission) AcquireKey(ctx context.Context) (context.Context, func(), error) {
	r.add("key")
	if r.failure == "key" {
		return ctx, nil, NewClientCloseError(1013, "busy", nil)
	}
	return ctx, func() { r.add("release-key") }, nil
}

func (r *recordedAdmission) AcquireProvider(context.Context, int64, int) (func(), bool, error) {
	r.add("provider")
	if r.failure == "provider" {
		return nil, false, nil
	}
	return func() { r.add("release-provider") }, true, nil
}

func TestEntryAdmissionReleaseOrder(t *testing.T) {
	for _, tc := range []struct {
		fail   string
		status int
		events []string
	}{
		{"user", 1013, []string{"user"}},
		{"authorize", 1008, []string{"user", "authorize", "release-user"}},
		{"key", 1013, []string{"user", "authorize", "key", "release-user"}},
		{"provider", 1013, []string{"user", "authorize", "key", "provider", "release-user", "release-key"}},
		{"success", 0, []string{"user", "authorize", "key", "provider", "release-key", "release-provider", "release-user"}},
	} {
		t.Run(tc.fail, func(t *testing.T) {
			ctx, abort := requestcontext.WithAbort(t.Context())
			defer abort()
			slots := &recordedAdmission{failure: tc.fail}
			records := newEntryRequestRecords(ctx)
			defer records.close()
			s := &entrySession{ports: slots, leases: entryLeases{ports: slots, abort: abort}}
			a := entryAttempt{session: s, ctx: ctx, selection: &EntrySelection{Provider: &EntryProvider{}}, records: records.attempt()}
			err := a.beforeTurn(2)
			if tc.status == 0 {
				require.NoError(t, err)
			} else {
				var denied *ClientCloseError
				require.ErrorAs(t, err, &denied)
				require.Equal(t, tc.status, denied.Status)
			}
			// Normal completion and connection teardown can both request cleanup.
			for range 2 {
				s.leases.releaseKey()
				s.leases.releaseTurn()
			}
			require.Equal(t, tc.events, slots.events)
		})
	}
}
