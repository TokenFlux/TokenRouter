package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	_ "github.com/TokenFlux/TokenRouter/ent/runtime"
	"github.com/TokenFlux/TokenRouter/internal/app/bootstrap"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/identity"
)

// main.go issues a maintenance JWT for an active administrator using the
// persisted application signing secret without writing config files, running
// SQL migrations, or creating secrets in the database.

// main executes token generation and reports failures through the logger.
// A failed run exits with status one after run has attempted database cleanup,
// allowing shell callers to detect lookup, bootstrap, or signing failures.
func main() {
	if err := run(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

// run prints an access token for the selected active administrator after
// read-only configuration and database initialization. A supplied email selects
// that user and verifies both IsAdmin and IsActive; otherwise it selects the
// first active administrator. It defers closing the Ent-owned SQL pool and logs
// close failures.
func run() error {
	email := flag.String("email", "", "Admin email to issue a JWT for (defaults to first active admin)")
	flag.Parse()

	cfg, err := config.LoadReadOnlyForBootstrap()
	if err != nil {
		return fmt.Errorf("failed to load config: %v", err)
	}

	// Open, secret read, user lookup, and token generation share one bounded timeout.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, sqlDB, err := bootstrap.OpenDatabaseReadOnlyInit(ctx, cfg)
	if err != nil {
		return fmt.Errorf("failed to init db: %v", err)
	}
	defer func() {
		if err := client.Close(); err != nil {
			// Closing occurs after token work has selected its result. Report cleanup
			// failure through logging because this defer cannot replace run's result.
			log.Printf("failed to close db: %v", err)
		}
	}()

	if err := bootstrap.LoadPersistedJWTSecret(ctx, client, cfg); err != nil {
		return fmt.Errorf("failed to load jwt secret: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validate config after loading jwt secret: %v", err)
	}

	access := bootstrap.NewJWTIdentity(client, sqlDB, cfg)

	var user *identity.User
	if *email != "" {
		user, err = access.Users.GetByEmail(ctx, *email)
	} else {
		user, err = access.Users.GetFirstAdmin(ctx)
	}
	if err != nil {
		return fmt.Errorf("failed to resolve admin user: %v", err)
	}
	if err := validateAdminUser(user); err != nil {
		return err
	}

	token, err := access.Tokens.GenerateToken(ctx, user)
	if err != nil {
		return fmt.Errorf("failed to generate token: %v", err)
	}

	fmt.Printf("ADMIN_EMAIL=%s\nADMIN_USER_ID=%d\nJWT=%s\n", user.Email, user.ID, token)
	return nil
}

// validateAdminUser ensures the selected account exists, is an administrator,
// and is active before signing an administrative maintenance JWT.
func validateAdminUser(user *identity.User) error {
	if user == nil {
		return fmt.Errorf("admin user not found")
	}
	if !user.IsAdmin() {
		return fmt.Errorf("user %q (id=%d) is not an administrator", user.Email, user.ID)
	}
	if !user.IsActive() {
		return fmt.Errorf("user %q (id=%d) is not active (status=%s)", user.Email, user.ID, user.Status)
	}
	return nil
}
