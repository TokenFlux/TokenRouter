package bootstrap

import (
	"strings"
	"testing"
)

// Database creation requires a maintenance connection before the target
// exists. This fixture gives setup a distinct target name and checks the two
// DSNs, keeping maintenance access on postgres and the later verification
// connection on the requested database.

// TestBuildDatabaseConnectionDSNsUsesPostgresForBootstrap supplies a target
// database name with shared credentials. The maintenance DSN must name
// postgres, exclude the target name, and leave the target DSN pointing at the
// configured database.
func TestBuildDatabaseConnectionDSNsUsesPostgresForBootstrap(t *testing.T) {
	cfg := &SetupDatabaseConfig{
		Host:     "db",
		Port:     5432,
		User:     "tokenrouter",
		Password: "secret",
		DBName:   "tokenrouter",
		SSLMode:  "disable",
	}

	bootstrapDSN, targetDSN := BuildDatabaseConnectionDSNs(cfg)

	if !strings.Contains(bootstrapDSN, "dbname=postgres") {
		t.Fatalf("bootstrap DSN = %q, want default postgres database", bootstrapDSN)
	}
	if strings.Contains(bootstrapDSN, "dbname=tokenrouter") {
		t.Fatalf("bootstrap DSN = %q, should not connect to target database before checking/creating it", bootstrapDSN)
	}
	if !strings.Contains(targetDSN, "dbname=tokenrouter") {
		t.Fatalf("target DSN = %q, want configured database", targetDSN)
	}
}

// TestBuildPostgresDSNEscapesSpecialCharacters verifies libpq quoting for
// passwords and values with spaces, single quotes, and backslashes, and ensures
// an empty password omits the password parameter.
func TestBuildPostgresDSNEscapesSpecialCharacters(t *testing.T) {
	cfg := &SetupDatabaseConfig{
		Host:     "db.internal",
		Port:     5432,
		User:     "app",
		Password: `p@ss 'word\1`,
		DBName:   "tokenrouter",
		SSLMode:  "require",
	}
	got := BuildPostgresDSN(cfg, cfg.DBName)
	want := `host=db.internal port=5432 user=app password='p@ss \'word\\1' dbname=tokenrouter sslmode=require`
	if got != want {
		t.Fatalf("BuildPostgresDSN() = %q, want %q", got, want)
	}

	cfg.Password = ""
	gotEmpty := BuildPostgresDSN(cfg, cfg.DBName)
	if strings.Contains(gotEmpty, "password=") {
		t.Fatalf("BuildPostgresDSN() with empty password = %q, want password omitted", gotEmpty)
	}
}
