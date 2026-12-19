package identity_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	identitytestkit "github.com/TokenFlux/TokenRouter/internal/identity/testkit"
	settingscore "github.com/TokenFlux/TokenRouter/internal/settings"
)

// TestAuthService_CreateRegisteredUser_RechecksDomainQuotaSwitch permits an
// out-of-whitelist domain during preflight, then disables the quota switch.
// Creation must recheck that setting, return the suffix rejection and avoid
// user creation or domain-guard calls.
func TestAuthService_CreateRegisteredUser_RechecksDomainQuotaSwitch(t *testing.T) {
	ctx := context.Background()
	settings := map[string]string{
		settingscore.SettingKeyRegistrationEnabled:                 "true",
		identity.SettingKeyRegistrationEmailSuffixWhitelist:        `["@example.com"]`,
		settingscore.SettingKeyRegistrationEmailDomainQuotaEnabled: "true",
	}
	repo := &userRepoStub{nextID: 9, domainCounts: map[string]int{"custom.example": 0}}
	cfg := &config.Config{UserDefaults: config.UserDefaultsConfig{Concurrency: 1}}
	settingService := newAuthSettingsFixture(&settingRepoStub{values: settings}, cfg)
	service := identitytestkit.Auth(
		nil, &identity.AuthDependencies{Users: repo, Options: identitytestkit.AuthOptions(cfg), Settings: authSettingsPort(settingService)},
	)

	require.NoError(t, service.AuthValidateRegistrationEmailQuota(ctx, "first@custom.example"))
	settings[settingscore.SettingKeyRegistrationEmailDomainQuotaEnabled] = "false"

	err := service.Storage.AuthCreateRegisteredUser(ctx, &identity.User{Email: "first@custom.example"}, &identity.AuthRegistrationArtifacts{
		EnforceEmailDomainQuota: true,
	})
	require.ErrorIs(t, err, identity.ErrEmailSuffixNotAllowed)
	require.Empty(t, repo.created)
	require.Empty(t, repo.domainGuardCalls)
}

// TestAuthService_BackfillEmailIdentityOnSuccessfulLogin_SkipsNilIdentity runs
// post-login email backfill against database-free storage where backfill yields
// a nil identity. Eligibility evaluation must return false without dereferencing
// nil metadata or panicking during login completion.
func TestAuthService_BackfillEmailIdentityOnSuccessfulLogin_SkipsNilIdentity(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{UserDefaults: config.UserDefaultsConfig{Concurrency: 1}}
	service := identitytestkit.Auth(
		nil,
		&identity.AuthDependencies{Options: identitytestkit.AuthOptions(cfg)},
	)

	require.False(t, service.Storage.AuthShouldApplyEmailFirstBindDefaults(ctx, 1, nil, false))
	require.False(t, service.Storage.AuthShouldApplyEmailFirstBindDefaults(ctx, 1, nil, true))
	require.NotPanics(t, func() {
		service.AuthBackfillEmailIdentityOnSuccessfulLogin(ctx, &identity.User{
			ID:    1,
			Email: "backfill@example.com",
		})
	})
}
