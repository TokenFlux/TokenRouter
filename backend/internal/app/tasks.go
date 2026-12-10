package app

import (
	"context"

	"github.com/redis/go-redis/v9"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keypostgres "github.com/TokenFlux/TokenRouter/internal/apikey/postgres"
	"github.com/TokenFlux/TokenRouter/internal/app/lifecycle"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	creativehttp "github.com/TokenFlux/TokenRouter/internal/creative/httpapi"
	creativeredis "github.com/TokenFlux/TokenRouter/internal/creative/rediscache"
)

// tasks.go assembles creative managed-key access, Redis task queues and
// transient storage, and task HTTP activity draining.
// Creative managed keys receive generated identifiers and timestamps through
// the object passed to KeyStore.CreateManagedKey. The adapter copies that
// object before creation and copies it back afterward, including when the store
// returns an error. CopyAPIKey copies selected user and group views while
// leaving other reference fields shared.
//
// Task HTTP handlers bind lifecycle activity admission so shutdown can reject
// new calls and wait for active responses before creative workers and Redis
// storage stop.

// creativeManagedKeys adapts the application's KeyStore for creative managed keys.
type creativeManagedKeys struct {
	// store supplies managed-key lookup and creation; application lifecycle owns
	// its database connection and this adapter does not close it.
	store *keypostgres.KeyStore
}

// taskRequestActivity tracks task HTTP calls until their handlers finish responding.
type taskRequestActivity struct {
	// Operations admits calls through bound handlers; the manager stops admission
	// and waits for their releases before later task and storage hooks.
	*lifecycle.Operations
}

// GetManagedKeyByUserAndGroup looks up the user's key for groupID and managedBy.
// It returns a CopyAPIKey view and the store's error, including a nil view for
// missing keys; reference fields outside CopyAPIKey's selected copies remain shared.
func (keys creativeManagedKeys) GetManagedKeyByUserAndGroup(ctx context.Context, userID, groupID int64, managedBy string) (*apikey.APIKey, error) {
	key, err := keys.store.GetManagedKeyByUserAndGroup(ctx, userID, groupID, managedBy)
	return apikey.CopyAPIKey(key), err
}

// CreateManagedKey persists a copied key and returns the store's creation error.
// Callers supply ManagedBy and the other creation fields, and keep key stable
// for the duration of this call. After the store returns, the adapter replaces
// the caller's key with another CopyAPIKey view, carrying back generated IDs and
// timestamps on success. Copy-back also occurs on errors; copied user and group
// views can change identity while other reference fields remain shared. Nil key
// returns the store's required-key error.
func (keys creativeManagedKeys) CreateManagedKey(ctx context.Context, key *apikey.APIKey) error {
	view := apikey.CopyAPIKey(key)
	err := keys.store.CreateManagedKey(ctx, view)
	// Copy the creation view back even on errors, so the caller receives
	// the resulting object state together with the creation error.
	if key != nil && view != nil {
		*key = *apikey.CopyAPIKey(view)
	}
	return err
}

// provideCreativeQueue binds creative queue names and reservation/lock
// lifetimes to Redis. Nil cfg passes nil options for constructor defaults;
// supplied configuration forwards key prefixes and seconds values to the
// creative queue adapter.
func provideCreativeQueue(client *redis.Client, cfg *config.Config) creative.CreativeRunQueue {
	if cfg == nil {
		return creativeredis.NewCreativeQueue(client, nil)
	}
	return creativeredis.NewCreativeQueue(client, &creativeredis.QueueOptions{
		InflightKeyPrefix:  cfg.Creative.Queue.InflightKeyPrefix,
		InflightTTLSeconds: cfg.Creative.Queue.InflightTTLSeconds,
		JobLockTTLSeconds:  cfg.Creative.Queue.JobLockTTLSeconds,
		LockKeyPrefix:      cfg.Creative.Queue.LockKeyPrefix,
		QueueActiveKey:     cfg.Creative.Queue.ActiveKey,
		QueueDelayedKey:    cfg.Creative.Queue.DelayedKey,
		QueueReadyKey:      cfg.Creative.Queue.ReadyKey,
	})
}

// provideCreativeTransientStore constructs Redis transient payload/output
// storage with its configured lifetime. Nil cfg passes constructor defaults,
// while supplied TransientTTLSeconds remains the retention input used by the
// creative adapter.
func provideCreativeTransientStore(client *redis.Client, cfg *config.Config) creative.CreativeTransientStore {
	if cfg == nil {
		return creativeredis.NewCreativeTransientStore(client, nil)
	}
	return creativeredis.NewCreativeTransientStore(client, &creativeredis.TransientOptions{
		TransientTTLSeconds: cfg.Creative.TransientTTLSeconds,
	})
}

// provideCreativeHTTP constructs the creative handler and binds task admission.
// activity must be nonnil, and construction finishes before serving requests;
// the handler releases admitted activity after its response handling returns.
func provideCreativeHTTP(s *creative.Public, activity *taskRequestActivity) *creativehttp.CreativeHandler {
	h := creativehttp.NewCreativeHandler(s)
	h.BindActivity(activity.Enter)
	return h
}

// provideTaskActivity registers task HTTP admission and response draining with
// manager. It returns the activity shared by creative handlers; StopOrder 16
// places its bounded wait before task worker hooks.
func provideTaskActivity(manager *lifecycle.Manager) *taskRequestActivity {
	activity := &taskRequestActivity{lifecycle.NewOperations("TaskRequestsAndDownloads")}
	manager.Register(lifecycle.Hook{Name: "TaskRequestsAndDownloads", StopOrder: 16, Stop: activity.StopContext})
	return activity
}
