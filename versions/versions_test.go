package versions

import (
	"errors"
	"strings"
	"testing"

	"github.com/lightgatehq/lidapters/bindings"
	"github.com/lightgatehq/lidapters/blend/contracts"
	"github.com/stellar/go-stellar-sdk/xdr"
)

const (
	hashPool   = "1111111111111111111111111111111111111111111111111111111111111111"
	hashRouter = "2222222222222222222222222222222222222222222222222222222222222222"
	hashOther  = "9999999999999999999999999999999999999999999999999999999999999999"
	poolID     = "CPOOL"
	routerID   = "CROUTER"
	tokenID    = "CTOKEN"
)

func testPolicy(t *testing.T) *Policy {
	t.Helper()
	p, err := NewPolicy("amm", []Allowance{
		{Role: RolePool, Hash: hashPool, Name: "pool v1", Class: "constant_product", Evidence: "review A"},
		{Role: RoleRouter, Hash: hashRouter, Name: "router v1", Evidence: "review B"},
		{Role: RoleAsset, StellarAsset: true, Name: "stellar asset contract", Evidence: "built-in"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func testGate(t *testing.T) *Gate {
	t.Helper()
	g, err := NewGate(testPolicy(t))
	if err != nil {
		t.Fatal(err)
	}
	for role, ids := range map[Role][]string{RolePool: {poolID}, RoleRouter: {routerID}, RoleAsset: {tokenID}} {
		if err := g.Bind(role, ids...); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

func instanceWasm(t *testing.T, hash string) string {
	t.Helper()
	var h xdr.Hash
	raw := mustHex(t, hash)
	copy(h[:], raw)
	return instanceValue(t, xdr.ContractExecutable{Type: xdr.ContractExecutableTypeContractExecutableWasm, WasmHash: &h})
}

func instanceSAC(t *testing.T) string {
	return instanceValue(t, xdr.ContractExecutable{Type: xdr.ContractExecutableTypeContractExecutableStellarAsset})
}

func instanceValue(t *testing.T, exec xdr.ContractExecutable) string {
	t.Helper()
	v := xdr.ScVal{Type: xdr.ScValTypeScvContractInstance, Instance: &xdr.ScContractInstance{Executable: exec}}
	s, err := xdr.MarshalBase64(v)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	out := make([]byte, len(s)/2)
	for i := range out {
		var b byte
		for _, c := range s[2*i : 2*i+2] {
			b <<= 4
			switch {
			case c >= '0' && c <= '9':
				b |= byte(c - '0')
			case c >= 'a' && c <= 'f':
				b |= byte(c-'a') + 10
			default:
				t.Fatalf("bad hex %q", s)
			}
		}
		out[i] = b
	}
	return out
}

func instanceChange(contract, value, changeType string) bindings.ContractDataChange {
	v := value
	return bindings.ContractDataChange{ContractID: contract, KeyXDR: instanceKeyXDR, ValueXDR: &v, Durability: "persistent", ChangeType: changeType, Live: true}
}

func requireRefusal(t *testing.T, err error, reason Reason, contract string, role Role, exec Executable, ledger int64) {
	t.Helper()
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("want a RefusedError (%s), got %v", reason, err)
	}
	if refused.Reason != reason || refused.Contract != contract || refused.Role != role || refused.Executable != exec || refused.Ledger != ledger || refused.Protocol != "amm" {
		t.Fatalf("refusal = %+v, want reason=%s contract=%s role=%s exec=%s ledger=%d", refused, reason, contract, role, exec, ledger)
	}
	msg := err.Error()
	for _, part := range []string{"protocol=amm", "contract=" + contract, "ledger=", "reason=" + string(reason)} {
		if !strings.Contains(msg, part) {
			t.Fatalf("error %q does not name %q", msg, part)
		}
	}
}

func TestNewPolicyStartupErrors(t *testing.T) {
	cases := map[string][]Allowance{
		"empty":              nil,
		"unknown role":       {{Role: "teapot", Hash: hashPool, Evidence: "x"}},
		"short hash":         {{Role: RolePool, Hash: "abcd", Evidence: "x"}},
		"upper hash":         {{Role: RolePool, Hash: strings.Repeat("A", 64), Evidence: "x"}},
		"no executable":      {{Role: RolePool, Evidence: "x"}},
		"both executables":   {{Role: RolePool, Hash: hashPool, StellarAsset: true, Name: "n", Evidence: "x"}},
		"unnamed sac":        {{Role: RoleAsset, StellarAsset: true, Evidence: "x"}},
		"no evidence":        {{Role: RolePool, Hash: hashPool}},
		"duplicate approval": {{Role: RolePool, Hash: hashPool, Evidence: "x"}, {Role: RolePool, Hash: hashPool, Evidence: "y"}},
	}
	for name, allowances := range cases {
		if _, err := NewPolicy("amm", allowances); err == nil {
			t.Errorf("%s: NewPolicy accepted an invalid allow-list", name)
		}
	}
	if _, err := NewGate(nil); err == nil {
		t.Error("NewGate accepted a nil policy")
	}
}

func TestKnownVersionPasses(t *testing.T) {
	g := testGate(t)
	changes := []bindings.ContractDataChange{
		instanceChange(poolID, instanceWasm(t, hashPool), "Created"),
		instanceChange(routerID, instanceWasm(t, hashRouter), "Updated"),
		instanceChange(tokenID, instanceSAC(t), "Restored"),
	}
	if err := g.CheckChanges(changes, 100); err != nil {
		t.Fatalf("approved versions refused: %v", err)
	}
}

func TestUnknownAtCreationRefuses(t *testing.T) {
	g := testGate(t)
	err := g.CheckChanges([]bindings.ContractDataChange{instanceChange(poolID, instanceWasm(t, hashOther), "Created")}, 100)
	requireRefusal(t, err, ReasonUnknown, poolID, RolePool, Executable(hashOther), 100)
}

func TestUpgradeToUnknownRefuses(t *testing.T) {
	g := testGate(t)
	if err := g.CheckChanges([]bindings.ContractDataChange{instanceChange(poolID, instanceWasm(t, hashPool), "Created")}, 100); err != nil {
		t.Fatal(err)
	}
	err := g.CheckChanges([]bindings.ContractDataChange{instanceChange(poolID, instanceWasm(t, hashOther), "Updated")}, 250)
	requireRefusal(t, err, ReasonUnknown, poolID, RolePool, Executable(hashOther), 250)
}

func TestWrongRoleRefuses(t *testing.T) {
	g := testGate(t)
	// A reviewed router build running at a contract watched as a pool.
	err := g.CheckChanges([]bindings.ContractDataChange{instanceChange(poolID, instanceWasm(t, hashRouter), "Updated")}, 7)
	requireRefusal(t, err, ReasonWrongRole, poolID, RolePool, Executable(hashRouter), 7)
	var refused *RefusedError
	errors.As(err, &refused)
	if len(refused.ApprovedFor) != 1 || refused.ApprovedFor[0] != RoleRouter {
		t.Fatalf("approved_for = %v, want [router]", refused.ApprovedFor)
	}
	// A Stellar Asset Contract where a Wasm pool is expected.
	err = g.CheckChanges([]bindings.ContractDataChange{instanceChange(poolID, instanceSAC(t), "Updated")}, 8)
	requireRefusal(t, err, ReasonWrongRole, poolID, RolePool, StellarAsset, 8)
}

func TestStellarAssetNeedsNamedAllowance(t *testing.T) {
	p, err := NewPolicy("amm", []Allowance{{Role: RolePool, Hash: hashPool, Evidence: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	g, _ := NewGate(p)
	if err := g.Bind(RoleAsset, tokenID); err != nil {
		t.Fatal(err)
	}
	err = g.CheckChanges([]bindings.ContractDataChange{instanceChange(tokenID, instanceSAC(t), "Created")}, 3)
	requireRefusal(t, err, ReasonUnknown, tokenID, RoleAsset, StellarAsset, 3)
}

func TestMissingAndUnboundRefuse(t *testing.T) {
	g := testGate(t)
	notInstance, _ := xdr.MarshalBase64(xdr.ScVal{Type: xdr.ScValTypeScvU32, U32: new(xdr.Uint32)})
	err := g.CheckChanges([]bindings.ContractDataChange{instanceChange(poolID, notInstance, "Updated")}, 9)
	requireRefusal(t, err, ReasonMissing, poolID, RolePool, "", 9)

	err = g.CheckChanges([]bindings.ContractDataChange{instanceChange("CSTRANGER", instanceWasm(t, hashPool), "Created")}, 10)
	requireRefusal(t, err, ReasonUnbound, "CSTRANGER", "", Executable(hashPool), 10)
}

func TestNonInstanceAndRemovedChangesPass(t *testing.T) {
	g := testGate(t)
	other, _ := xdr.MarshalBase64(xdr.ScVal{Type: xdr.ScValTypeScvU32, U32: new(xdr.Uint32)})
	v := instanceWasm(t, hashOther)
	changes := []bindings.ContractDataChange{
		{ContractID: poolID, KeyXDR: other, ValueXDR: &v, ChangeType: "Updated"},
		{ContractID: poolID, KeyXDR: instanceKeyXDR, ValueXDR: nil, ChangeType: "Removed"},
	}
	if err := g.CheckChanges(changes, 11); err != nil {
		t.Fatalf("non-version change refused: %v", err)
	}
}

func TestHydratedStateIsChecked(t *testing.T) {
	g := testGate(t)
	good := &bindings.LedgerState{AMMPools: []bindings.AMMPoolState{{ContractID: poolID, WasmHash: hashPool}}}
	if err := g.CheckState(good, 50); err != nil {
		t.Fatalf("hydrated approved hash refused: %v", err)
	}
	bad := &bindings.LedgerState{Pools: []contracts.PoolState{{ContractID: poolID, WasmHash: hashOther}}}
	requireRefusal(t, g.CheckState(bad, 51), ReasonUnknown, poolID, RolePool, Executable(hashOther), 51)
	missing := &bindings.LedgerState{AMMPools: []bindings.AMMPoolState{{ContractID: poolID}}}
	requireRefusal(t, g.CheckState(missing, 52), ReasonMissing, poolID, RolePool, "", 52)
	unbound := &bindings.LedgerState{Pools: []contracts.PoolState{{ContractID: "CSTRAY", WasmHash: hashPool}}}
	requireRefusal(t, g.CheckState(unbound, 53), ReasonUnbound, "CSTRAY", "", Executable(hashPool), 53)
}

// A pool-slice entry for a contract bound to another role (an adapter's
// placeholder for a backstop or oracle whose storage it reads) is not a pool
// record: it is not checked against the pool role. Its build is checked on
// its instance writes.
func TestStateEntryForNonPoolRoleIsNotAPool(t *testing.T) {
	g := testGate(t)
	placeholder := &bindings.LedgerState{Pools: []contracts.PoolState{{ContractID: routerID}}}
	if err := g.CheckState(placeholder, 60); err != nil {
		t.Fatalf("placeholder entry for a router refused as a pool: %v", err)
	}
	if err := g.CheckChanges([]bindings.ContractDataChange{instanceChange(routerID, instanceWasm(t, hashPool), "Updated")}, 61); err == nil {
		t.Fatal("the router's own instance write to a pool build was accepted")
	}
}

func TestRebindToDifferentRoleFails(t *testing.T) {
	g := testGate(t)
	if err := g.Bind(RolePool, poolID); err != nil {
		t.Fatalf("idempotent rebind failed: %v", err)
	}
	if err := g.Bind(RoleRouter, poolID); err == nil {
		t.Fatal("rebinding a pool as a router was accepted")
	}
}

func TestForRoleDerivesTables(t *testing.T) {
	p := testPolicy(t)
	pools := p.ForRole(RolePool)
	if len(pools) != 1 || pools[0].Hash != hashPool || pools[0].Class != "constant_product" {
		t.Fatalf("ForRole(pool) = %+v", pools)
	}
}

func TestResolverCoversSelfRegisteredContracts(t *testing.T) {
	g := testGate(t)
	g.SetResolver(func(id string) (Role, bool) {
		if id == "CPAIR" {
			return RolePool, true
		}
		return "", false
	})
	if err := g.CheckChanges([]bindings.ContractDataChange{instanceChange("CPAIR", instanceWasm(t, hashPool), "Created")}, 5); err != nil {
		t.Fatalf("resolved pair refused: %v", err)
	}
	err := g.CheckChanges([]bindings.ContractDataChange{instanceChange("CPAIR", instanceWasm(t, hashOther), "Updated")}, 6)
	requireRefusal(t, err, ReasonUnknown, "CPAIR", RolePool, Executable(hashOther), 6)
	err = g.CheckChanges([]bindings.ContractDataChange{instanceChange("CELSE", instanceWasm(t, hashPool), "Created")}, 7)
	requireRefusal(t, err, ReasonUnbound, "CELSE", "", Executable(hashPool), 7)
}
