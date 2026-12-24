package aquarius

// unlistedTestBuild is a build hash no fixture's pool instance carries.
const unlistedTestBuild = "test-build-not-used-by-any-fixture"

// withTestBuild gives a test config the non-empty build table NewWithConfig
// requires. A test that lists its own builds keeps them. A test that lists
// none gets a build no fixture runs, so it sees exactly what an empty table
// meant before the table became required: an instance naming any build is
// not decoded.
func withTestBuild(c Config) Config {
	if len(c.PoolWasmHashes) == 0 {
		c.PoolWasmHashes = map[string]string{unlistedTestBuild: "volatile"}
	}
	return c
}
