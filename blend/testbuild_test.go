package blend

import (
	"github.com/lightgatehq/lidapters/bindings"
	"github.com/lightgatehq/lidapters/blend/contracts"
)

// unlistedTestBuild is a build hash no fixture's pool instance carries.
const unlistedTestBuild = "test-build-not-used-by-any-fixture"

// withTestBuild gives a test config the non-empty build table New requires.
// A test that lists its own builds keeps them. A test that lists none gets a
// build no fixture runs, so it sees exactly what an empty table meant before
// the table became required: every pool whose build is unlisted (or unset)
// is quarantined, not valued.
func withTestBuild(c Config) Config {
	if len(c.V2WasmHashes) == 0 {
		c.V2WasmHashes = map[string]struct{}{unlistedTestBuild: {}}
	}
	return c
}

// mainnetPoolBuild is the pool build the real mainnet fixtures' pool
// instances carry (see state_mainnet_test.go).
const mainnetPoolBuild = "a41fc53d6753b6c04eb15b021c55052366a4c8e0e21bc72700f461264ec1350e"

// fixturePoolBuild is the build synthetic fixtures' pools are stamped with by
// stampFixtureBuild.
const fixturePoolBuild = "fixture-pool-build"

// withFixtureBuild approves the builds the fixtures run, for tests that value
// pools. (These tests once switched version checking off; there is no such
// switch now, so they approve the fixture builds instead.)
func withFixtureBuild(c Config) Config {
	c.V2WasmHashes = map[string]struct{}{mainnetPoolBuild: {}, fixturePoolBuild: {}}
	return c
}

// stampFixtureBuild returns a copy of state whose pools with no recorded
// build carry fixturePoolBuild: a synthetic fixture that writes pool storage
// without a contract instance, standing in for a pool whose instance named an
// approved build.
func stampFixtureBuild(state *bindings.LedgerState) *bindings.LedgerState {
	if state == nil {
		return nil
	}
	out := *state
	out.Pools = append([]contracts.PoolState(nil), state.Pools...)
	for i := range out.Pools {
		if out.Pools[i].WasmHash == "" {
			out.Pools[i].WasmHash = fixturePoolBuild
		}
	}
	return &out
}
