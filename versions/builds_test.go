package versions

import (
	"testing"

	"github.com/lightgatehq/lidapters/bindings"
	"github.com/lightgatehq/lidapters/blend/contracts"
	"github.com/stellar/go-stellar-sdk/xdr"
)

// dataChange is a write to one of a contract's storage entries that is not
// its instance (a pool's reserve data, a pair's reserves, a token balance).
func dataChange(t *testing.T, contract, changeType string) bindings.ContractDataChange {
	t.Helper()
	key, err := xdr.MarshalBase64(xdr.ScVal{Type: xdr.ScValTypeScvU32, U32: new(xdr.Uint32)})
	if err != nil {
		t.Fatal(err)
	}
	v := key
	c := bindings.ContractDataChange{ContractID: contract, KeyXDR: key, ValueXDR: &v, Durability: "persistent", ChangeType: changeType, Live: true}
	if changeType == "Removed" {
		c.ValueXDR, c.Live = nil, false
	}
	return c
}

// sacPolicy approves the Stellar Asset Contract for the asset role, for one
// named token only.
func sacGate(t *testing.T) *Gate {
	t.Helper()
	p, err := NewPolicy("amm", []Allowance{
		{Role: RolePool, Hash: hashPool, Name: "pool v1", Evidence: "review A"},
		{Role: RoleRouter, Hash: hashRouter, Name: "router v1", Evidence: "review B"},
		{Role: RoleAsset, StellarAsset: true, Contract: tokenID, Name: "TOKEN SAC", Evidence: "instance read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	g, _ := NewGate(p)
	for role, ids := range map[Role][]string{RolePool: {poolID}, RoleRouter: {routerID}, RoleAsset: {tokenID, "COTHERTOKEN"}} {
		if err := g.Bind(role, ids...); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

// A write to any watched contract whose build was never verified — no
// instance write in the ledger, no carried build — is a missing build, for
// every role, and for removals as well as writes.
func TestWriteWithoutVerifiedBuildRefusesForEveryRole(t *testing.T) {
	for _, role := range KnownRoles() {
		p, err := NewPolicy("amm", []Allowance{{Role: role, Hash: hashPool, Name: "b", Evidence: "x"}})
		if err != nil {
			t.Fatal(err)
		}
		g, _ := NewGate(p)
		if err := g.Bind(role, "CWATCHED"); err != nil {
			t.Fatal(err)
		}
		for _, ct := range []string{"Created", "Updated", "Restored", "Removed"} {
			_, err := g.CheckLedger([]bindings.ContractDataChange{dataChange(t, "CWATCHED", ct)}, 40, nil)
			requireRefusal(t, err, ReasonMissing, "CWATCHED", role, "", 40)
		}
	}
}

// The deploy ledger writes a contract's data and its instance together, in
// any order: the instance write in the same ledger verifies the build.
func TestInstanceInSameLedgerVerifiesData(t *testing.T) {
	g := testGate(t)
	changes := []bindings.ContractDataChange{
		dataChange(t, poolID, "Created"),
		instanceChange(poolID, instanceWasm(t, hashPool), "Created"),
	}
	builds, err := g.CheckLedger(changes, 41, nil)
	if err != nil {
		t.Fatalf("deploy ledger refused: %v", err)
	}
	if b := builds[poolID]; b.Executable != hashPool || b.Ledger != 41 {
		t.Fatalf("builds[%s] = %+v, want %s@41", poolID, b, hashPool)
	}
}

// A carried build verifies later writes, and is re-checked against the
// policy on every use: an approval withdrawn since it was recorded refuses.
func TestCarriedBuildVerifiesAndIsRechecked(t *testing.T) {
	g := testGate(t)
	known := Builds{poolID: {Executable: hashPool, Ledger: 10}}
	out, err := g.CheckLedger([]bindings.ContractDataChange{dataChange(t, poolID, "Updated")}, 42, known)
	if err != nil {
		t.Fatalf("write under a carried approved build refused: %v", err)
	}
	if out[poolID] != known[poolID] {
		t.Fatalf("carried build changed: %+v", out[poolID])
	}
	stale := Builds{poolID: {Executable: hashOther, Ledger: 10}}
	_, err = g.CheckLedger([]bindings.ContractDataChange{dataChange(t, poolID, "Updated")}, 43, stale)
	requireRefusal(t, err, ReasonUnknown, poolID, RolePool, Executable(hashOther), 43)
}

// An upgrade lands as an instance write; from then on the new build is the
// carried one, and the caller's map is never mutated.
func TestUpgradeReplacesBuildWithoutMutatingPrior(t *testing.T) {
	g := testGate(t)
	p, err := NewPolicy("amm", []Allowance{
		{Role: RolePool, Hash: hashPool, Name: "v1", Evidence: "x"},
		{Role: RolePool, Hash: hashOther, Name: "v2", Evidence: "y"},
	})
	if err != nil {
		t.Fatal(err)
	}
	g, _ = NewGate(p)
	_ = g.Bind(RolePool, poolID)
	prior := Builds{poolID: {Executable: hashPool, Ledger: 10}}
	out, err := g.CheckLedger([]bindings.ContractDataChange{instanceChange(poolID, instanceWasm(t, hashOther), "Updated")}, 44, prior)
	if err != nil {
		t.Fatal(err)
	}
	if out[poolID].Executable != hashOther || out[poolID].Ledger != 44 {
		t.Fatalf("upgrade not recorded: %+v", out[poolID])
	}
	if prior[poolID].Executable != hashPool {
		t.Fatal("CheckLedger mutated the prior builds")
	}
}

// A build hydrated after a restart (or carried in a checkpoint or chunk
// seed) passes the same gate before anything folds on it.
func TestHydratedBuildsAreChecked(t *testing.T) {
	g := testGate(t)
	if err := g.CheckBuilds(Builds{poolID: {Executable: hashPool}, routerID: {Executable: hashRouter}}, 50); err != nil {
		t.Fatalf("approved hydrated builds refused: %v", err)
	}
	requireRefusal(t, g.CheckBuilds(Builds{poolID: {Executable: hashOther}}, 51), ReasonUnknown, poolID, RolePool, Executable(hashOther), 51)
	requireRefusal(t, g.CheckBuilds(Builds{routerID: {Executable: hashPool}}, 52), ReasonWrongRole, routerID, RoleRouter, Executable(hashPool), 52)
	requireRefusal(t, g.CheckBuilds(Builds{poolID: {}}, 53), ReasonMissing, poolID, RolePool, "", 53)
	requireRefusal(t, g.CheckBuilds(Builds{"CSTRAY": {Executable: hashPool}}, 54), ReasonUnbound, "CSTRAY", "", Executable(hashPool), 54)
}

// A Stellar Asset Contract allowance names the one token it approves.
func TestStellarAssetAllowanceIsPerToken(t *testing.T) {
	g := sacGate(t)
	if _, err := g.CheckLedger([]bindings.ContractDataChange{instanceChange(tokenID, instanceSAC(t), "Updated")}, 60, nil); err != nil {
		t.Fatalf("named token refused: %v", err)
	}
	_, err := g.CheckLedger([]bindings.ContractDataChange{instanceChange("COTHERTOKEN", instanceSAC(t), "Updated")}, 61, nil)
	requireRefusal(t, err, ReasonUnknown, "COTHERTOKEN", RoleAsset, StellarAsset, 61)
	if _, err := NewPolicy("amm", []Allowance{{Role: RoleAsset, StellarAsset: true, Name: "any SAC", Evidence: "x"}}); err == nil {
		t.Fatal("a Stellar Asset allowance without a contract was accepted")
	}
	if _, err := NewPolicy("amm", []Allowance{
		{Role: RoleAsset, StellarAsset: true, Contract: tokenID, Name: "a", Evidence: "x"},
		{Role: RoleAsset, StellarAsset: true, Contract: tokenID, Name: "b", Evidence: "y"},
	}); err == nil {
		t.Fatal("the same token listed twice was accepted")
	}
}

// ApplyBuilds stamps verified builds onto the pool records of a hydrated
// state, overriding whatever the state carried: the verified build is the
// one the adapter classifies by.
func TestApplyBuildsStampsPools(t *testing.T) {
	st := &bindings.LedgerState{
		Pools:    []contracts.PoolState{{ContractID: poolID}, {ContractID: "CUNSEEN"}},
		AMMPools: []bindings.AMMPoolState{{ContractID: "CPAIR", WasmHash: hashOther}},
		Builds:   Builds{poolID: {Executable: hashPool}, "CPAIR": {Executable: hashPool}},
	}
	ApplyBuilds(st)
	if st.Pools[0].WasmHash != hashPool || st.Pools[1].WasmHash != "" || st.AMMPools[0].WasmHash != hashPool {
		t.Fatalf("ApplyBuilds = %+v / %+v", st.Pools, st.AMMPools)
	}
}
