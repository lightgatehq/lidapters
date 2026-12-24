package soroswap

import (
	"errors"
	"testing"

	"github.com/lightgatehq/lidapters/bindings"
	"github.com/lightgatehq/lidapters/versions"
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

// fixturePairGate binds the mainnet fixture pair to the pool role under a
// policy that approves the build its instance carries.
func fixturePairGate(t *testing.T) *versions.Gate {
	t.Helper()
	p, err := versions.NewPolicy("soroswap", []versions.Allowance{{Role: versions.RolePool, Hash: mainnetPairBuild, Name: "pair", Evidence: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	g, err := versions.NewGate(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Bind(versions.RolePool, cdlmPair); err != nil {
		t.Fatal(err)
	}
	return g
}

// A real pair storage write (an LP balance) whose pair instance was never
// seen decodes into a position on its own; the gate must refuse it as a
// missing build before the adapter sees it. Once the instance is seen, the
// carried build lets the same write through.
func TestPairWriteWithoutSeenInstanceRefusesThenFoldsUnderCarriedBuild(t *testing.T) {
	a := mainnetAdapter(t)
	balance := fixtureChange(t, cdlmPair, "pubnet-L063415332-soroswap-pair-balance-cdlm-gb77", "persistent", "Updated")
	ungated, err := a.DecodeState(nil, []bindings.ContractDataChange{balance}, 63415332)
	if err != nil {
		t.Fatal(err)
	}
	if len(ungated.AMMPositions) == 0 {
		t.Fatal("fixture precondition: the balance write should decode into a position when ungated")
	}

	g := fixturePairGate(t)
	_, err = g.CheckLedger([]bindings.ContractDataChange{balance}, 63415332, nil)
	var refused *versions.RefusedError
	if !errors.As(err, &refused) || refused.Reason != versions.ReasonMissing || refused.Contract != cdlmPair || refused.Role != versions.RolePool {
		t.Fatalf("balance write with no verified pair build: got %v, want missing_version for the pair", err)
	}

	instance := fixtureChange(t, cdlmPair, "pubnet-L063750862-soroswap-pair-instance-cdlm-layoutu32", "persistent", "Updated")
	builds, err := g.CheckLedger([]bindings.ContractDataChange{instance}, 63750862, nil)
	if err != nil {
		t.Fatalf("approved pair instance refused: %v", err)
	}
	if _, err := g.CheckLedger([]bindings.ContractDataChange{balance}, 63750863, builds); err != nil {
		t.Fatalf("balance write under the carried pair build refused: %v", err)
	}
}
