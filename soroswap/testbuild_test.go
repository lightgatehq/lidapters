package soroswap

// mainnetPairBuild is the pair build the real mainnet fixtures' pair
// instances carry (testdata/*-pair-instance-*).
const mainnetPairBuild = "18051456816b66f12e773a56f77c5794fac1b1fb7ab6e22d4fad5a412770f73e"

// withFixtureBuild approves the pair build the fixtures run. These tests ran
// with an empty pair table when empty meant "decode every build"; empty is now
// a construction error, so they approve the fixture build explicitly.
func withFixtureBuild(c Config) Config {
	if len(c.PairWasmHashes) == 0 {
		c.PairWasmHashes = map[string]struct{}{mainnetPairBuild: {}}
	}
	return c
}
