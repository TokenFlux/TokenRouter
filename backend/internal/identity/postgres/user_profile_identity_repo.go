package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	"entgo.io/ent/dialect"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	"github.com/TokenFlux/TokenRouter/ent/authidentity"
	"github.com/TokenFlux/TokenRouter/ent/authidentitychannel"
	"github.com/TokenFlux/TokenRouter/ent/identityadoptiondecision"
	identitycore "github.com/TokenFlux/TokenRouter/internal/identity"
	infraerrors "github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// user_profile_identity_repo.go persists account identity summaries, provider
// unbinding, activity timestamps, avatar metadata, and repository key locks.
// Account identity and profile writes join a supplied Ent transaction or own
// one through WithUserProfileIdentityTx. Sorted process key reservations and
// PostgreSQL advisory locks serialize callers sharing those exact keys;
// transaction completion owns database lock lifetime. Metadata copies replace
// the outer map while retaining nested values. Raw avatar SQL prefers the
// injected transaction driver when it supports the query interface, then uses
// configured fallbacks; driver extraction depends on the current generated Ent
// config layout.

// ErrAuthIdentityOwnershipConflict exposes canonical identity ownership
// conflict failures, while the shared key registry retains reservations across
// overlapping repository writes.
var (
	ErrAuthIdentityOwnershipConflict = infraerrors.Conflict(
		"AUTH_IDENTITY_OWNERSHIP_CONFLICT",
		"auth identity already belongs to another user",
	)

	IdentityRepositoryScopedKeyLocks = IdentityNewScopedKeyLockRegistry()
)

// IdentitySqlQueryExecutor supplies raw account-profile and identity query
// operations for selected storage.
type IdentitySqlQueryExecutor interface {
	// ExecContext executes raw account identity statements and returns their SQL
	// result. The selected driver or fallback executor supplies transaction
	// participation, and callers retain its required affected-row and failure
	// checks.
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	// QueryContext queries raw account identity rows for caller decoding and
	// cleanup. The selected driver or fallback executor supplies transaction
	// participation; successful callers close the result and inspect
	// scan/iteration failures.
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// IdentityScopedKeyLockRegistry retains one mutex entry per reserved
// normalized identity key.
type IdentityScopedKeyLockRegistry struct {
	// mu guards locks and every entry reservation count. Holders and waiters
	// reserve entries before blocking on key mutexes, so another release cannot
	// replace a key entry while it is queued.
	mu    sync.Mutex                             // registry entry lifetime mutex
	locks map[string]*IdentityScopedKeyLockEntry // reserved normalized key entries
}

// IdentityScopedKeyLockEntry tracks one key mutex and its holder plus waiter
// reservations.
type IdentityScopedKeyLockEntry struct {
	// mu serializes its key operation. refs counts holders and waiters under the
	// registry mutex, retaining that entry until the final reservation is
	// released.
	mu   sync.Mutex // per-key operation mutex
	refs int        // holder and waiter reservations
}

// IdentityNewScopedKeyLockRegistry creates an empty reservation registry for
// account identity key mutexes.
func IdentityNewScopedKeyLockRegistry() *IdentityScopedKeyLockRegistry {
	return &IdentityScopedKeyLockRegistry{
		locks: make(map[string]*IdentityScopedKeyLockEntry),
	}
}

// lock reserves normalized keys and acquires their mutexes in sorted order
// before returning a release callback. Empty key selection returns a callback
// with no effect.
//
// Reservations increase under the registry mutex before a caller blocks,
// keeping holders and waiters on the same key entry. Sorted acquisition
// prevents opposite-order overlapping sets from waiting on each other. Release
// unlocks in reverse order then removes only unreferenced entries. Invoke a
// nonempty release once; these mutex waits do not observe request
// cancellation.
func (r *IdentityScopedKeyLockRegistry) lock(keys ...string) func() {
	normalized := IdentityNormalizeLockKeys(keys...)
	if len(normalized) == 0 {
		return func() {}
	}

	entries := make([]*IdentityScopedKeyLockEntry, 0, len(normalized))
	// Reserve entries before waiting on their mutexes, counting both holders and
	// waiters. This prevents release from deleting a key entry while a queued
	// caller still references it.
	r.mu.Lock()
	for _, key := range normalized {
		entry := r.locks[key]
		if entry == nil {
			entry = &IdentityScopedKeyLockEntry{}
			r.locks[key] = entry
		}
		entry.refs++
		entries = append(entries, entry)
	}
	r.mu.Unlock()

	// The normalized order makes overlapping callers acquire their shared keys
	// in the same direction. This prevents a writer holding one key from reversing
	// another writer's acquisition order while both entries remain reserved.
	for _, entry := range entries {
		entry.mu.Lock()
	}

	// Unlock held entries before decrementing their registry reservations. A
	// remaining waiter keeps the same entry alive until the final callback
	// removes its zero-reference key.
	return func() {
		for _, entrie := range slices.Backward(entries) {
			entrie.mu.Unlock()
		}

		r.mu.Lock()
		defer r.mu.Unlock()
		for idx, key := range normalized {
			entry := entries[idx]
			entry.refs--
			if entry.refs == 0 {
				delete(r.locks, key)
			}
		}
	}
}

// IdentityNormalizeLockKeys returns sorted unique nonblank keys after trimming
// caller values. Empty or wholly blank selections return nil, so locking can
// skip them before reserving any entries.
func IdentityNormalizeLockKeys(keys ...string) []string {
	if len(keys) == 0 {
		return nil
	}

	deduped := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		trimmed := strings.TrimSpace(key)
		if trimmed == "" {
			continue
		}
		deduped[trimmed] = struct{}{}
	}
	if len(deduped) == 0 {
		return nil
	}

	normalized := make([]string, 0, len(deduped))
	for key := range deduped {
		normalized = append(normalized, key)
	}
	sort.Strings(normalized)
	return normalized
}

// IdentityAdvisoryLockHash returns signed FNV-1a key text hashing for
// PostgreSQL advisory lock selection.
func IdentityAdvisoryLockHash(key string) int64 {
	hasher := fnv.New64a()
	// FNV-1a accepts every input byte and its Write implementation returns no
	// error. The signed conversion retains digest bits for the PostgreSQL
	// transaction advisory-lock key.
	_, _ = hasher.Write([]byte(key))
	return int64(hasher.Sum64())
}

// IdentityLockRepositoryScopedKeys reserves process keys and optionally
// obtains matching PostgreSQL transaction advisory locks. The returned release
// callback handles process reservations, while caller transaction completion
// releases database locks.
//
// Missing keys, client, raw executor, or a non-PostgreSQL dialect skips
// database acquisition. Keys are queried in sorted order after local
// reservations. Query failure releases process locks before returning but
// leaves already obtained advisory locks with their transaction. Result rows
// are closed after the acquisition effect, with close errors discarded.
// Callers use the same transaction executor for their subsequent guarded
// writes.
func IdentityLockRepositoryScopedKeys(ctx context.Context, client *dbent.Client, exec IdentitySqlQueryExecutor, keys ...string) (func(), error) {
	release := IdentityRepositoryScopedKeyLocks.lock(keys...)
	normalized := IdentityNormalizeLockKeys(keys...)
	if len(normalized) == 0 || client == nil || exec == nil || client.Driver().Dialect() != dialect.Postgres {
		return release, nil
	}

	for _, key := range normalized {
		rows, err := exec.QueryContext(ctx, "SELECT pg_advisory_xact_lock($1)", IdentityAdvisoryLockHash(key))
		if err != nil {
			release()
			return nil, err
		}
		// Advisory-lock acquisition completed before this unused row result closes.
		// Discard its cleanup failure while the database lock remains owned by the
		// active transaction.
		_ = rows.Close()
	}
	return release, nil
}

// WithUserProfileIdentityTx invokes the supplied nonnil callback in the
// injected Ent transaction or a newly owned one. Existing transaction callers
// retain completion responsibility.
//
// When this method owns a transaction, the callback receives its injected
// context before any identity/profile stages run. A callback failure returns
// before commit and reaches deferred rollback; success commits its selected
// writes. Rollback cleanup errors are discarded, and callback effects outside
// that transaction retain their own failure and compensation rules.
func (r *UserStore) WithUserProfileIdentityTx(ctx context.Context, fn func(txCtx context.Context) error) error {
	if dbent.TxFromContext(ctx) != nil {
		return fn(ctx)
	}

	tx, err := r.client.Tx(ctx)
	if err != nil {
		return err
	}
	// Rollback earlier identity/profile callback writes when a later stage fails.
	// Cleanup errors remain secondary, and callback effects outside this
	// transaction keep their caller-owned recovery scope.
	defer func() { _ = tx.Rollback() }()

	txCtx := dbent.NewTxContext(ctx, tx)
	if err := fn(txCtx); err != nil {
		return err
	}
	// Commit the callback selected identity and profile writes after its
	// successful return, while an injected transaction path keeps database
	// completion with the external caller.
	return tx.Commit()
}

// ListUserAuthIdentities returns stored provider summaries for the selected
// account with trimmed tuple text. Metadata receives new outer maps, while
// issuer and verification pointers and nested metadata values remain shared.
func (r *UserStore) ListUserAuthIdentities(ctx context.Context, userID int64) ([]identitycore.UserAuthIdentityRecord, error) {
	identities, err := clientFromContext(ctx, r.client).AuthIdentity.Query().
		Where(authidentity.UserIDEQ(userID)).
		All(ctx)
	if err != nil {
		return nil, err
	}

	records := make([]identitycore.UserAuthIdentityRecord, 0, len(identities))
	for _, identity := range identities {
		if identity == nil {
			continue
		}
		records = append(records, identitycore.UserAuthIdentityRecord{
			ProviderType:    strings.TrimSpace(identity.ProviderType),
			ProviderKey:     strings.TrimSpace(identity.ProviderKey),
			ProviderSubject: strings.TrimSpace(identity.ProviderSubject),
			VerifiedAt:      identity.VerifiedAt,
			Issuer:          identity.Issuer,
			Metadata:        IdentityCopyMetadata(identity.Metadata),
			CreatedAt:       identity.CreatedAt,
			UpdatedAt:       identity.UpdatedAt,
		})
	}

	return records, nil
}

// UnbindUserAuthProvider removes all selected provider identities after
// trimming and case folding, rejecting blank or email providers. The caller
// service decides whether enough login identities remain before this storage
// operation.
//
// The selected transaction clears adoption references and deletes channel rows
// before deleting provider identities. A missing identity set succeeds, and
// any later failure relies on the owned or caller transaction rollback. This
// storage operation does not revoke sessions; HTTP and identity callers
// perform their configured post-removal effects separately.
func (r *UserStore) UnbindUserAuthProvider(ctx context.Context, userID int64, provider string) error {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" || provider == "email" {
		return identitycore.ErrIdentityProviderInvalid
	}

	return r.WithUserProfileIdentityTx(ctx, func(txCtx context.Context) error {
		client := clientFromContext(txCtx, r.client)
		identityIDs, err := client.AuthIdentity.Query().
			Where(
				authidentity.UserIDEQ(userID),
				authidentity.ProviderTypeEQ(provider),
			).
			IDs(txCtx)
		if err != nil {
			return err
		}
		if len(identityIDs) == 0 {
			return nil
		}

		// Clear adoption links and remove channel rows before their identities.
		// A later deletion failure needs transaction rollback to restore these
		// earlier relationship removals.
		if _, err := client.IdentityAdoptionDecision.Update().
			Where(identityadoptiondecision.IdentityIDIn(identityIDs...)).
			ClearIdentityID().
			Save(txCtx); err != nil {
			return err
		}
		if _, err := client.AuthIdentityChannel.Delete().
			Where(authidentitychannel.IdentityIDIn(identityIDs...)).
			Exec(txCtx); err != nil {
			return err
		}
		_, err = client.AuthIdentity.Delete().
			Where(
				authidentity.UserIDEQ(userID),
				authidentity.ProviderTypeEQ(provider),
			).
			Exec(txCtx)
		return err
	})
}

// UpdateUserLastActiveAt writes the supplied account activity observation
// through the selected Ent client. Stored time is passed directly, and account
// lookup or persistence failures remain errors for the identity caller.
func (r *UserStore) UpdateUserLastActiveAt(ctx context.Context, userID int64, activeAt time.Time) error {
	_, err := clientFromContext(ctx, r.client).User.UpdateOneID(userID).
		SetLastActiveAt(activeAt).
		Save(ctx)
	return err
}

// GetUserAvatar reads raw avatar storage metadata using the selected
// transaction driver or fallback executor. Missing rows return nil with no
// error, and row cleanup errors are discarded while scan/iteration errors
// remain errors.
func (r *UserStore) GetUserAvatar(ctx context.Context, userID int64) (*identitycore.UserAvatar, error) {
	exec, err := r.IdentityUserProfileIdentitySQL(ctx)
	if err != nil {
		return nil, err
	}

	rows, err := exec.QueryContext(ctx, `
SELECT storage_provider, storage_key, url, content_type, byte_size, sha256
FROM user_avatars
WHERE user_id = $1`, userID)
	if err != nil {
		return nil, err
	}
	// Close the avatar result on missing-row, scan-error, and successful exits.
	// Cleanup errors are discarded while row observation and iterator status
	// determine the reported profile result.
	defer func() { _ = rows.Close() }()

	if !rows.Next() {
		return nil, rows.Err()
	}

	var avatar identitycore.UserAvatar
	if err := rows.Scan(
		&avatar.StorageProvider,
		&avatar.StorageKey,
		&avatar.URL,
		&avatar.ContentType,
		&avatar.ByteSize,
		&avatar.SHA256,
	); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &avatar, nil
}

// UpsertUserAvatar stores trimmed avatar metadata by account ID using the
// selected raw executor. Conflict replaces those fields and update time; the
// returned value is constructed from normalized input rather than a row
// readback.
func (r *UserStore) UpsertUserAvatar(ctx context.Context, userID int64, input identitycore.UpsertUserAvatarInput) (*identitycore.UserAvatar, error) {
	exec, err := r.IdentityUserProfileIdentitySQL(ctx)
	if err != nil {
		return nil, err
	}

	_, err = exec.ExecContext(ctx, `
INSERT INTO user_avatars (user_id, storage_provider, storage_key, url, content_type, byte_size, sha256, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, NOW())
ON CONFLICT (user_id) DO UPDATE SET
	storage_provider = EXCLUDED.storage_provider,
	storage_key = EXCLUDED.storage_key,
	url = EXCLUDED.url,
	content_type = EXCLUDED.content_type,
	byte_size = EXCLUDED.byte_size,
	sha256 = EXCLUDED.sha256,
	updated_at = NOW()`,
		userID,
		strings.TrimSpace(input.StorageProvider),
		strings.TrimSpace(input.StorageKey),
		strings.TrimSpace(input.URL),
		strings.TrimSpace(input.ContentType),
		input.ByteSize,
		strings.TrimSpace(input.SHA256),
	)
	if err != nil {
		return nil, err
	}

	return &identitycore.UserAvatar{
		StorageProvider: strings.TrimSpace(input.StorageProvider),
		StorageKey:      strings.TrimSpace(input.StorageKey),
		URL:             strings.TrimSpace(input.URL),
		ContentType:     strings.TrimSpace(input.ContentType),
		ByteSize:        input.ByteSize,
		SHA256:          strings.TrimSpace(input.SHA256),
	}, nil
}

// DeleteUserAvatar removes avatar metadata by account ID through the selected
// raw executor. Missing rows succeed when SQL reports no error, while executor
// readiness and statement failures remain errors.
func (r *UserStore) DeleteUserAvatar(ctx context.Context, userID int64) error {
	exec, err := r.IdentityUserProfileIdentitySQL(ctx)
	if err != nil {
		return err
	}
	_, err = exec.ExecContext(ctx, `DELETE FROM user_avatars WHERE user_id = $1`, userID)
	return err
}

// IdentityCopyMetadata allocates an outer map and copies each supplied
// metadata entry. Nil and empty input yield allocated empty maps, while nested
// maps, slices, and pointers remain shared.
func IdentityCopyMetadata(in map[string]any) map[string]any {
	if len(in) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(in))
	maps.Copy(out, in)
	return out
}

// IdentityTxAwareSQLExecutor prefers an injected transaction driver supporting
// the raw query interface. Failed driver extraction selects a non-nil
// configured fallback, then attempts the default client driver; typed-nil
// fallbacks normalize to nil, and no available implementation returns nil.
func IdentityTxAwareSQLExecutor(ctx context.Context, fallback SQLExecutor, client *dbent.Client) IdentitySqlQueryExecutor {
	if tx := dbent.TxFromContext(ctx); tx != nil {
		if exec := IdentitySqlExecutorFromEntClient(tx.Client()); exec != nil {
			return exec
		}
	}
	// Unsupported transaction-driver extraction leaves raw work with the supplied
	// fallback, which can have a separate persistence scope. Callers relying on
	// rollback need that executor to participate in their transaction.
	if normalized := normalizeSQLExecutor(fallback); normalized != nil {
		return normalized
	}
	return IdentitySqlExecutorFromEntClient(client)
}

// normalizeSQLExecutor converts nil pointer or reference values boxed inside
// SQLExecutor into an untyped nil interface. Nil checks in fallback and guard
// paths then detect absent SQL pools instead of invoking methods on nil *sql.DB
// or *sql.Tx pointers.
func normalizeSQLExecutor(sqlq SQLExecutor) SQLExecutor {
	if sqlq == nil {
		return nil
	}
	rv := reflect.ValueOf(sqlq)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		if rv.IsNil() {
			return nil
		}
	}
	return sqlq
}

// IdentityUserProfileIdentitySQL returns the selected transaction-aware raw
// executor for avatar and identity operations. Missing implementations return
// a configuration error before the caller can query or mutate profile storage.
func (r *UserStore) IdentityUserProfileIdentitySQL(ctx context.Context) (IdentitySqlQueryExecutor, error) {
	exec := IdentityTxAwareSQLExecutor(ctx, r.sql, r.client)
	if exec == nil {
		return nil, fmt.Errorf("sql executor is not configured")
	}
	return exec, nil
}

// IdentitySqlExecutorFromEntClient reads the current generated Ent config
// driver and returns it when it implements raw SQL execution and querying. Nil
// clients, absent driver fields, or unsupported driver values return nil.
//
// Reflection and unsafe access expose the private driver value at its address
// before interface assertion. This depends on the generated config field
// layout being the one used by this repository; callers keep client
// configuration stable during extraction. It selects the driver value only,
// and subsequent transaction or query support failures still belong to that
// driver operation.
func IdentitySqlExecutorFromEntClient(client *dbent.Client) IdentitySqlQueryExecutor {
	if client == nil {
		return nil
	}

	clientValue := reflect.ValueOf(client).Elem()
	configValue := clientValue.FieldByName("config")
	driverValue := configValue.FieldByName("driver")
	if !driverValue.IsValid() {
		return nil
	}

	// The driver field is private in generated Ent config. Read its addressable
	// interface value before asserting raw SQL support; the accessor relies on
	// that concrete layout.
	driver := reflect.NewAt(driverValue.Type(), unsafe.Pointer(driverValue.UnsafeAddr())).Elem().Interface()
	exec, ok := driver.(IdentitySqlQueryExecutor)
	if !ok {
		return nil
	}
	return normalizeSQLExecutor(exec)
}
