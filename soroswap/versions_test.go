package soroswap

import (
	"testing"

	"github.com/lightgatehq/lidapters/bindings"
)

func TestEmptyPairBuildTableIsAConstructionError(t *testing.T) {
	if _, err := NewWithConfig(Config{}); err == nil {
		t.Fatal("an empty pair build table was accepted; it used to mean decode every build")
	}
}

func TestUnlistedPairBuildIsNotDecoded(t *testing.T) {
	a, err := NewWithConfig(Config{PairWasmHashes: map[string]struct{}{"0000000000000000000000000000000000000000000000000000000000000000": {}}})
	if err != nil {
		t.Fatal(err)
	}
	a.RegisterPairContracts(cdlmPair)
	s, err := a.DecodeState(nil, []bindings.ContractDataChange{
		fixtureChange(t, cdlmPair, "pubnet-L063750862-soroswap-pair-instance-cdlm-layoutu32", "instance", "Updated"),
	}, 63750862)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.AMMPools) != 0 {
		t.Fatalf("a pair running an unlisted build was decoded: %+v", s.AMMPools)
	}
}
