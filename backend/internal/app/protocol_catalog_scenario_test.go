package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	routinghttpapi "github.com/TokenFlux/TokenRouter/internal/routing/httpapi"
)

// protocol_catalog_scenario_test.go verifies synchronization between the
// administrative protocol catalog, checked-in frontend fixture JSON, and the
// TypeScript ProtocolID union. The scenario checks catalog counts and auxiliary
// references, optionally exports the fixture, and compares both frontend JSON
// data and TypeScript names to the assembled backend catalog.

// TestProtocolCatalogFixture validates unique backend protocol IDs, public and
// auxiliary counts, and frontend synchronization. It checks saved catalog
// JSON and the TypeScript union, optionally exporting admin JSON to the
// configured fixture path for review.
func TestProtocolCatalogFixture(t *testing.T) {
	catalog := capability.ProtocolCatalog()
	require.Len(t, catalog, 27)
	ids := map[protocol.ProtocolID]bool{}
	public := 0
	for _, p := range catalog {
		require.False(t, ids[p.ID])
		ids[p.ID] = true
		if !p.UpstreamOnly {
			public++
		}
	}
	require.Equal(t, 26, public)
	require.Len(t, routinghttpapi.AuxiliaryOperations(), 10)
	for _, operation := range routinghttpapi.AuxiliaryOperations() {
		if operation.Protocol != "" {
			require.True(t, ids[operation.Protocol])
		}
	}
	// Fixture export is an opt-in side effect for catalogue review. The
	// configured path receives the current administrative JSON before the
	// checked-in frontend fixture is compared.
	if path := os.Getenv("PROTOCOL_CATALOG_TEST_FIXTURE"); path != "" {
		data, err := json.MarshalIndent(routinghttpapi.AdminProtocolCatalog(testEndpoints()), "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Catalogue changes require exporting the frontend fixture and reviewing field differences.
	frontend := filepath.Join("..", "..", "..", "frontend", "src")
	fixture, err := os.ReadFile(filepath.Join(frontend, "__tests__", "fixtures", "protocol-catalog.json"))
	require.NoError(t, err)
	actual, err := json.Marshal(routinghttpapi.AdminProtocolCatalog(testEndpoints()))
	require.NoError(t, err)
	require.JSONEq(t, string(fixture), string(actual))

	// Read the protocol API's type owner so catalogue additions and removals
	// remain synchronized with the frontend's accepted identifiers.
	types, err := os.ReadFile(filepath.Join(frontend, "api", "protocols.types.ts"))
	require.NoError(t, err)
	block := regexp.MustCompile(`(?s)export type ProtocolID =\s*((?:\s*\|\s*'[^']+')+)`).FindSubmatch(types)
	require.Len(t, block, 2)
	frontendIDs := regexp.MustCompile(`'([^']+)'`).FindAllSubmatch(block[1], -1)
	require.Len(t, frontendIDs, len(ids))
	for _, match := range frontendIDs {
		id := protocol.ProtocolID(match[1])
		require.True(t, ids[id], "unknown or duplicated frontend protocol %s", id)
		delete(ids, id)
	}
	require.Empty(t, ids)
}
