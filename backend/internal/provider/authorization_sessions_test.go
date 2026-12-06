package provider

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type testAuthorizationSession struct {
	State     string
	CreatedAt time.Time
}

// TestNewAuthorizationSessionStore constructs, starts, and stops session
// storage. The constructor must return a nonnil store with an initialized
// entry map for subsequent authorization session operations.
func TestNewAuthorizationSessionStore(t *testing.T) {
	store := NewAuthorizationSessionStore(time.Minute, func(s *testAuthorizationSession) time.Time { return s.CreatedAt })
	store.Start()
	defer store.Stop()

	if store == nil {
		t.Fatal("NewAuthorizationSessionStore returned nil")
	}
	if store.sessions == nil {
		t.Error("sessions map must not be nil")
	}
}

// TestAuthorizationSessionStore_SetGetDelete verifies insertion, lookup,
// missing-key lookup, multi-key isolation, expired lookup rejection, and
// idempotent deletion.
func TestAuthorizationSessionStore_SetGetDelete(t *testing.T) {
	const ttl = 30 * time.Minute
	store := NewAuthorizationSessionStore(ttl, func(s *testAuthorizationSession) time.Time { return s.CreatedAt })
	store.Start()
	defer store.Stop()

	if _, ok := store.Get("nonexistent"); ok {
		t.Error("absent session should return ok=false")
	}
	// Deleting a missing identifier must succeed without panicking.
	store.Delete("nonexistent")

	fresh := &testAuthorizationSession{State: "fresh-state", CreatedAt: time.Now()}
	store.Set("sid-1", fresh)
	got, ok := store.Get("sid-1")
	if !ok || got != fresh || got.State != "fresh-state" {
		t.Fatalf("fresh lookup: got (%v, %v), want (%v, true)", got, ok, fresh)
	}

	// Multiple distinct session IDs must remain independently retrievable.
	for i := range 10 {
		id := "multi-" + string(rune('0'+i))
		store.Set(id, &testAuthorizationSession{State: "state-" + string(rune('0'+i)), CreatedAt: time.Now()})
	}
	for i := range 10 {
		id := "multi-" + string(rune('0'+i))
		if _, ok := store.Get(id); !ok {
			t.Errorf("%s should be retrievable", id)
		}
	}

	expired := &testAuthorizationSession{State: "expired-state", CreatedAt: time.Now().Add(-ttl - time.Minute)}
	store.Set("expired", expired)
	if _, ok := store.Get("expired"); ok {
		t.Error("expired session should return ok=false")
	}

	store.Delete("sid-1")
	if _, ok := store.Get("sid-1"); ok {
		t.Error("deleted session should return ok=false")
	}
}

// TestAuthorizationSessionStore_Stop_Idempotent starts cleanup and stops it
// repeatedly. Every call must finish and leave the stop signal closed for
// lifecycle observers.
func TestAuthorizationSessionStore_Stop_Idempotent(t *testing.T) {
	store := NewAuthorizationSessionStore(time.Minute, func(s *time.Time) time.Time { return *s })
	store.Start()

	store.Stop()
	store.Stop()
	store.Stop()

	select {
	case <-store.stopCh:
	case <-time.After(time.Second):
		t.Fatal("stopCh was not closed")
	}
}

// TestAuthorizationSessionStore_Stop_Concurrent starts cleanup and runs fifty
// concurrent stoppers against one store. Every caller must return and leave
// the stop channel closed.
func TestAuthorizationSessionStore_Stop_Concurrent(t *testing.T) {
	store := NewAuthorizationSessionStore(time.Minute, func(s *time.Time) time.Time { return *s })
	store.Start()

	var wg sync.WaitGroup
	// Competing callers exercise the single close guard together; joining them
	// makes the final channel check observe completed Stop calls.
	for range 50 {
		wg.Go(func() {
			store.Stop()
		})
	}
	wg.Wait()

	select {
	case <-store.stopCh:
	case <-time.After(time.Second):
		t.Fatal("stopCh was not closed")
	}
}

// TestAuthorizationSessionStore_ConcurrentAccess races writers, readers, and
// deleters across overlapping identifiers. All workers must finish normally
// under concurrent replacement and removal.
func TestAuthorizationSessionStore_ConcurrentAccess(t *testing.T) {
	store := NewAuthorizationSessionStore(30*time.Minute, func(s *testAuthorizationSession) time.Time { return s.CreatedAt })
	store.Start()
	defer store.Stop()

	const goroutines = 50
	var wg sync.WaitGroup
	wg.Add(goroutines * 3)

	// Overlapping identifiers make map readers compete with replacement and
	// deletion while either read outcome remains valid during those races.
	for i := range goroutines {
		go func(idx int) {
			defer wg.Done()
			sid := "concurrent-" + string(rune('A'+idx%26))
			store.Set(sid, &testAuthorizationSession{State: sid, CreatedAt: time.Now()})
		}(i)
		go func(idx int) {
			defer wg.Done()
			sid := "concurrent-" + string(rune('A'+idx%26))
			store.Get(sid)
		}(i)
		go func(idx int) {
			defer wg.Done()
			sid := "concurrent-" + string(rune('A'+idx%26))
			store.Delete(sid)
		}(i)
	}
	wg.Wait()
}

// TestAuthorizationSessionStore_CreatedAtLifetime inserts a session at its
// exact creation-time limit. Lookup returns the same pointer, then rejects
// older proof while retaining its entry until deletion or periodic cleanup.
func TestAuthorizationSessionStore_CreatedAtLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ttl = 30 * time.Minute
		store := NewAuthorizationSessionStore(ttl, func(s *testAuthorizationSession) time.Time { return s.CreatedAt })
		defer store.Stop()

		session := &testAuthorizationSession{CreatedAt: time.Now().Add(-ttl)}
		store.Set("boundary", session)
		if got, ok := store.Get("boundary"); !ok || got != session {
			t.Fatalf("at TTL: got (%p, %v), want (%p, true)", got, ok, session)
		}

		// Move beyond the exact age limit while cleanup remains idle, separating
		// lookup expiry from physical eviction and from the recent insertion time.
		time.Sleep(time.Nanosecond)
		if got, ok := store.Get("boundary"); ok || got != nil {
			t.Fatalf("after TTL: got (%p, %v), want (nil, false)", got, ok)
		}
		if store.sessions["boundary"] != session {
			t.Fatal("expired lookup removed or replaced the stored pointer")
		}
		future := &testAuthorizationSession{CreatedAt: time.Now().Add(time.Hour)}
		store.Set("boundary", future)
		if got, ok := store.Get("boundary"); !ok || got != future {
			t.Fatalf("replacement: got (%p, %v), want (%p, true)", got, ok, future)
		}
		store.Delete("boundary")
		store.Delete("boundary")
		if got, ok := store.Get("boundary"); ok || got != nil {
			t.Fatalf("deleted: got (%p, %v), want (nil, false)", got, ok)
		}
	})
}

// TestAuthorizationSessionStore_CleanupLifetime starts a worker with proof
// that will reach its TTL at the first tick. Cleanup retains that exact-age
// entry and removes older proof, then removes the retained entry on the
// following tick.
func TestAuthorizationSessionStore_CleanupLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ttl = 30 * time.Minute
		store := NewAuthorizationSessionStore(ttl, func(s *testAuthorizationSession) time.Time { return s.CreatedAt })
		defer store.Stop()

		boundary := &testAuthorizationSession{CreatedAt: time.Now().Add(-ttl + 5*time.Minute)}
		expired := &testAuthorizationSession{CreatedAt: time.Now().Add(-ttl)}
		store.Set("boundary", boundary)
		store.Set("expired", expired)
		if store.runtimeStarted {
			t.Fatal("constructor started cleanup")
		}
		store.Start()
		store.Start()
		// Wait until the admitted worker owns its ticker, then advance exactly
		// one interval so the boundary entry's age equals the configured TTL.
		synctest.Wait()
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		store.mu.RLock()
		retained := store.sessions["boundary"]
		_, expiredRetained := store.sessions["expired"]
		store.mu.RUnlock()
		if retained != boundary || expiredRetained {
			t.Fatalf("first sweep: boundary=%p expired=%v", retained, expiredRetained)
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		store.mu.RLock()
		_, boundaryRetained := store.sessions["boundary"]
		store.mu.RUnlock()
		if boundaryRetained {
			t.Fatal("second sweep retained expired proof")
		}
	})
}

// TestAuthorizationSessionStore_StopBeforeStart stops an idle store before
// requesting cleanup. The terminal lifecycle keeps entries available to storage
// methods and prevents later starts from admitting a worker.
func TestAuthorizationSessionStore_StopBeforeStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ttl = 30 * time.Minute
		store := NewAuthorizationSessionStore(ttl, func(s *testAuthorizationSession) time.Time { return s.CreatedAt })
		store.Stop()
		store.Start()
		store.Stop()
		if store.runtimeStarted || !store.runtimeStopped {
			t.Fatal("stop-before-start did not retain terminal lifecycle state")
		}
		session := &testAuthorizationSession{CreatedAt: time.Now()}
		store.Set("stopped", session)
		if got, ok := store.Get("stopped"); !ok || got != session {
			t.Fatalf("stopped store: got (%p, %v), want (%p, true)", got, ok, session)
		}
		// Advance past both expiry and several scheduled sweep times. A store
		// stopped before startup keeps expired membership because no cleanup worker runs.
		time.Sleep(ttl + 5*time.Minute)
		if got, ok := store.Get("stopped"); ok || got != nil {
			t.Fatalf("stopped expired entry: got (%p, %v), want (nil, false)", got, ok)
		}
		if store.sessions["stopped"] != session {
			t.Fatal("stopped cleanup removed retained proof")
		}
		store.Delete("stopped")
		if len(store.sessions) != 0 {
			t.Fatal("Delete did not remove proof after Stop")
		}
	})
}

// TestAuthorizationSessionStore_ConcurrentLifecycleAndStorage overlaps lifecycle
// calls with session replacement and deletion. All callers finish, shutdown
// remains terminal, and storage still returns the pointer published afterward.
func TestAuthorizationSessionStore_ConcurrentLifecycleAndStorage(t *testing.T) {
	store := NewAuthorizationSessionStore(time.Minute, func(session *time.Time) time.Time { return *session })
	store.Start()
	defer store.Stop()
	var workers sync.WaitGroup
	// Exercise both locks concurrently with immutable session values. Joining all
	// callers makes the final assertions observe completed shutdown and map operations.
	for range 64 {
		workers.Go(func() {
			session := time.Now()
			store.Start()
			store.Set("shared", &session)
			store.Get("shared")
			store.Stop()
			store.Delete("shared")
		})
	}
	workers.Wait()
	store.Start()
	if !store.runtimeStopped {
		t.Fatal("concurrent shutdown did not retain its terminal state")
	}
	session := time.Now()
	store.Set("after-stop", &session)
	if got, ok := store.Get("after-stop"); !ok || got != &session {
		t.Fatalf("storage after shutdown: got (%p, %v), want (%p, true)", got, ok, &session)
	}
}

// TestAuthorizationSessionStore_StopAfterStart joins a running cleanup worker
// and then requests another start. A later expired insertion stays stored
// through a sweep interval because shutdown prevents another worker from starting.
func TestAuthorizationSessionStore_StopAfterStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewAuthorizationSessionStore(time.Minute, func(session *time.Time) time.Time { return *session })
		store.Start()
		synctest.Wait()
		store.Stop()
		session := time.Now().Add(-time.Hour)
		store.Set("expired", &session)
		store.Start()
		// Advance beyond the cleanup interval after the worker has joined. Retained
		// membership proves later startup cannot create an effective replacement worker.
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if store.sessions["expired"] != &session {
			t.Fatal("cleanup restarted after shutdown")
		}
		if got, ok := store.Get("expired"); ok || got != nil {
			t.Fatalf("expired lookup after shutdown: got (%p, %v), want (nil, false)", got, ok)
		}
		store.Stop()
	})
}

// TestPlatformAuthorizationSessionStores verifies that each platform
// authorization constructor initializes an idle AuthorizationSessionStore
// wired to its platform TTL and session CreatedAt timestamp.
func TestPlatformAuthorizationSessionStores(t *testing.T) {
	t.Run("claude", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			svc := NewClaudeAuthorization(nil, ClaudeAuthorizationOptions{})
			defer svc.Store.Stop()
			assertPlatformStoreBoundary(t, svc.Store, ClaudeAuthorizationSessionTTL, func(ts time.Time) *ClaudeAuthorizationSession {
				return &ClaudeAuthorizationSession{CreatedAt: ts}
			})
		})
	})
	t.Run("antigravity", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			svc := NewAntigravityAuthorization(AntigravityAuthorizationOptions{})
			defer svc.Store.Stop()
			assertPlatformStoreBoundary(t, svc.Store, AntigravitySessionTTL, func(ts time.Time) *AntigravityAuthorizationSession {
				return &AntigravityAuthorizationSession{CreatedAt: ts}
			})
		})
	})
	t.Run("gemini", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			svc := NewGeminiAuthorization(nil, nil, GeminiAuthorizationOptions{})
			defer svc.Store.Stop()
			assertPlatformStoreBoundary(t, svc.Store, GeminiAuthorizationSessionTTL, func(ts time.Time) *GeminiOAuthSession {
				return &GeminiOAuthSession{CreatedAt: ts}
			})
		})
	})
	t.Run("openai", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			svc := NewOpenAIAuthorization(OpenAIAuthOptions{})
			defer svc.Sessions.Stop()
			assertPlatformStoreBoundary(t, svc.Sessions, OpenAISessionTTL, func(ts time.Time) *OpenAIOAuthSession {
				return &OpenAIOAuthSession{CreatedAt: ts}
			})
		})
	})
}

// assertPlatformStoreBoundary verifies an idle platform store accepts a
// session at its exact TTL age and rejects it one nanosecond later.
func assertPlatformStoreBoundary[T any](t *testing.T, store *AuthorizationSessionStore[T], ttl time.Duration, makeSession func(time.Time) *T) {
	t.Helper()
	if store == nil {
		t.Fatal("platform authorization store is nil")
	}
	if store.runtimeStarted {
		t.Fatal("constructor started cleanup")
	}
	session := makeSession(time.Now().Add(-ttl))
	store.Set("boundary", session)
	if got, ok := store.Get("boundary"); !ok || got != session {
		t.Fatalf("at TTL: got (%p, %v), want (%p, true)", got, ok, session)
	}
	time.Sleep(time.Nanosecond)
	if got, ok := store.Get("boundary"); ok || got != nil {
		t.Fatalf("after TTL: got (%p, %v), want (nil, false)", got, ok)
	}
}
