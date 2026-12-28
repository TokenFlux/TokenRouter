package plugin

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/plugin-sdk/go/manifest"
)

// directoryFixture returns supplied package declarations without filesystem access.
type directoryFixture map[string]DirectoryPackage

// ReadDirectory returns the declaration selected by the configured fixture directory.
func (f directoryFixture) ReadDirectory(_ context.Context, directory string) (DirectoryPackage, error) {
	return f[directory], nil
}

// TestDevSourceRequiresBothSwitches checks that directories remain inactive unless both switches permit them.
// Disabled source loading never attempts filesystem inspection or publishes development records.
func TestDevSourceRequiresBothSwitches(t *testing.T) {
	for _, options := range []DevOptions{{Enabled: false, DevMode: true}, {Enabled: true, DevMode: false}} {
		source := NewDevSource(options, nil, newMemoryInstallations(), NewConfiguration(nil, false), slog.New(slog.NewTextHandler(io.Discard, nil)))
		require.NoError(t, source.Load(t.Context()))
		items, err := source.List(t.Context())
		require.NoError(t, err)
		require.Empty(t, items)
	}
}

// TestDevSourceOverlayPreservesDurableIdentity loads a static and native development declaration beside a colliding durable record.
// It verifies ordered ordinary installation records, isolated reads, and no durable shadowing.
func TestDevSourceOverlayPreservesDurableIdentity(t *testing.T) {
	store := newMemoryInstallations()
	require.NoError(t, store.Save(t.Context(), &Installation{PluginID: "test.alpha", VersionSnapshot: VersionSnapshot{Version: "2.0.0", Source: SourceUpload}}))
	reader := directoryFixture{
		"z": {Manifest: &manifest.Manifest{ID: "test.zulu", Version: "1.0.0", APIVersion: 1, Backend: &manifest.Backend{}, Permissions: []string{"wallet.credit"}, UnlimitedCreditByDefault: true}},
		"a": {Manifest: &manifest.Manifest{ID: "test.alpha", Version: "1.0.0", APIVersion: 1}},
		"s": {Manifest: &manifest.Manifest{ID: "test.static", Version: "1.0.0", APIVersion: 1}},
	}
	source := NewDevSource(DevOptions{Enabled: true, DevMode: true, Directories: []string{"z", "a", "s"}}, reader, store, NewConfiguration(nil, false), slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, source.Load(t.Context()))
	items, err := source.List(t.Context())
	require.NoError(t, err)
	require.Len(t, items, 3)
	require.Equal(t, "2.0.0", items[0].Version)
	require.Equal(t, "test.static", items[1].PluginID)
	require.Equal(t, SourceDev, items[1].Source)
	require.True(t, items[1].Enabled)
	require.Equal(t, []string{"wallet.credit"}, items[2].GrantedPermissions)
	limits, err := ParseLimits(items[2].Limits)
	require.NoError(t, err)
	require.True(t, limits.Wallet.UnlimitedCreditPerOp)
	require.True(t, limits.Wallet.UnlimitedCreditPerUserPerDay)
	require.True(t, limits.Wallet.UnlimitedCreditPerDay)
	items[2].GrantedPermissions[0] = "wallet.debit"
	reread, err := source.Get(t.Context(), "test.zulu")
	require.NoError(t, err)
	require.Equal(t, []string{"wallet.credit"}, reread.GrantedPermissions)
	require.NoError(t, source.Delete(t.Context(), "test.zulu", true))
	_, err = source.Get(t.Context(), "test.zulu")
	require.ErrorIs(t, err, ErrPluginNotFound)
	require.Equal(t, []bool{true}, store.purge)
}

// TestDevStorageSurvivesHostRestart sets a quota on a development directory,
// then loads a fresh overlay over the same durable namespace. No installation
// row or ordinary configuration should be copied into the database.
func TestDevStorageSurvivesHostRestart(t *testing.T) {
	ctx := t.Context()
	store := newMemoryInstallations()
	id := "test.storage"
	reader := directoryFixture{"local": {Manifest: managerInstallation(t, id, true).Manifest}}
	load := func() *Service {
		t.Helper()
		config := NewConfiguration(nil, false)
		source := NewDevSource(DevOptions{Enabled: true, DevMode: true, Directories: []string{"local"}}, reader, store, config, nil)
		require.NoError(t, source.Load(ctx))
		return NewService(NewManager(ManagerOptions{Enabled: true}, source, nil, nil, config, nil), nil, nil, nil)
	}
	service := load()
	q := KVQuota{MaxBytes: 10 << 30, MaxKeys: 6_000_000}
	saved, err := service.SetStorage(ctx, id, q, 7)
	require.NoError(t, err)
	require.Equal(t, q, saved.KVQuota)
	read, err := load().Storage(ctx, id)
	require.NoError(t, err)
	require.Equal(t, saved, read)
	require.Empty(t, store.rows)
	_, err = service.SetStorage(ctx, "missing.plugin", q, 7)
	require.ErrorIs(t, err, ErrPluginNotFound)
	for _, bad := range []KVQuota{{MaxKeys: -1}, {MaxBytes: -1}, {MaxKeys: 1 << 31}, {MaxBytes: 1 << 53}} {
		_, err = service.SetStorage(ctx, id, bad, 7)
		require.ErrorIs(t, err, ErrLimitsInvalid)
	}
	read, err = service.Storage(ctx, id)
	require.NoError(t, err)
	require.Equal(t, saved, read)
}
