//go:build integration

package postgrescontainer

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/migrations"
)

// postgres.go starts a dedicated PostgreSQL test container and applies
// application migrations.
// PostgreSQL storage fixtures apply the application's embedded migrations
// before domain records are read or written. New starts a dedicated container,
// obtains a UTC connection, and registers cleanup so the SQL pool closes before
// container termination at test completion.

// DefaultImage selects the default PostgreSQL container image for integration tests.
const DefaultImage = "postgres:18.1-alpine3.23"

// New returns a pool for a dedicated migrated PostgreSQL fixture or fails the
// calling test. Container startup, connection-string discovery, and migrations
// share a two-minute context; TOKENROUTER_TEST_POSTGRES_IMAGE can replace the
// default image. Cleanup closes the pool before terminating any created
// container with a fresh thirty-second context, including after startup errors.
func New(t *testing.T) *sql.DB {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	image := strings.TrimSpace(os.Getenv("TOKENROUTER_TEST_POSTGRES_IMAGE"))
	if image == "" {
		image = DefaultImage
	}
	container, err := tcpostgres.Run(ctx, image,
		tcpostgres.WithDatabase("storage_contracts"),
		tcpostgres.WithUsername("postgres"),
		tcpostgres.WithPassword("postgres"),
		tcpostgres.BasicWaitStrategies())
	// Register any created container before startup errors can stop this test.
	// Later client cleanups run first because testing reverses registration order.
	if container != nil {
		t.Cleanup(func() {
			// Setup or test cancellation must not cancel Docker removal. Start the
			// bounded cleanup context when this callback runs.
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := container.Terminate(cleanupCtx); err != nil {
				t.Errorf("terminate PostgreSQL container: %v", err)
			}
		})
	}
	require.NoError(t, err)
	dsn, err := container.ConnectionString(ctx, "sslmode=disable", "TimeZone=UTC")
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, postgresinfra.ApplyMigrations(ctx, db, migrations.FS))
	return db
}

// CreateAdmin inserts an active site administrator in a migrated test database.
func CreateAdmin(t *testing.T, db *sql.DB, email string) int64 {
	t.Helper()
	var id int64
	require.NoError(t, db.QueryRowContext(t.Context(), `INSERT INTO users(email,password_hash) VALUES($1,'fixture') RETURNING id`, email).Scan(&id))
	_, err := db.ExecContext(t.Context(), "SELECT set_super_admin($1,true)", id)
	require.NoError(t, err)
	return id
}
