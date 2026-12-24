package aquarius

import (
	"testing"

	"github.com/lightgatehq/lidapters/bindings"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/xdr"
)

func rsContract(t *testing.T, b byte) (string, xdr.ScVal) {
	t.Helper()
	var id xdr.ContractId
	for i := range id {
		id[i] = b
	}
	return strkey.MustEncode(strkey.VersionByteContract, id[:]),
		xdr.ScVal{Type: xdr.ScValTypeScvAddress, Address: &xdr.ScAddress{Type: xdr.ScAddressTypeScAddressTypeContract, ContractId: &id}}
}

func rsB64(t *testing.T, v xdr.ScVal) string {
	t.Helper()
	s, err := xdr.MarshalBase64(v)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func rsSym(s string) xdr.ScVal {
	sym := xdr.ScSymbol(s)
	return xdr.ScVal{Type: xdr.ScValTypeScvSymbol, Sym: &sym}
}

func rsVec(xs ...xdr.ScVal) xdr.ScVal {
	v := xdr.ScVec(xs)
	pv := &v
	return xdr.ScVal{Type: xdr.ScValTypeScvVec, Vec: &pv}
}

func rsU128(lo uint64) xdr.ScVal {
	return xdr.ScVal{Type: xdr.ScValTypeScvU128, U128: &xdr.UInt128Parts{Lo: xdr.Uint64(lo)}}
}

func rsI128(lo uint64) xdr.ScVal {
	return xdr.ScVal{Type: xdr.ScValTypeScvI128, I128: &xdr.Int128Parts{Lo: xdr.Uint64(lo)}}
}

func rsChange(t *testing.T, contract string, key, val xdr.ScVal) bindings.ContractDataChange {
	t.Helper()
	v := rsB64(t, val)
	return bindings.ContractDataChange{ContractID: contract, KeyXDR: rsB64(t, key), ValueXDR: &v, Durability: "persistent", ChangeType: "Updated", Live: true}
}

// A resumed instance (pools config-hydrated, no pool instance write seen yet)
// attributes share-token Balance writes to the pool only when the curated
// token->pool map was registered; without it the balance lands on the token
// contract as an unknown "pool" (the aquarius continuation gate #4 divergence).
func TestRegisterShareTokensAttributesBalanceOnResume(t *testing.T) {
	pool, _ := rsContract(t, 1)
	token, _ := rsContract(t, 2)
	holder, holderVal := rsContract(t, 3)
	bal := rsChange(t, token, rsVec(rsSym("Balance"), holderVal), rsI128(135267123588))

	unseeded, err := NewWithConfig(withTestBuild(Config{AdapterID: "aquarius-v1", Protocol: "aquarius"}))
	if err != nil {
		t.Fatal(err)
	}
	unseeded.RegisterContracts(pool, token)
	s, err := unseeded.DecodeState(&bindings.LedgerState{AMMPools: []bindings.AMMPoolState{{Protocol: "aquarius", ContractID: pool}}}, []bindings.ContractDataChange{bal}, 53795631)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.AMMPositions) != 1 || s.AMMPositions[0].PoolContractID != token {
		t.Fatalf("control: unseeded resume should misattribute to the token, got %#v", s.AMMPositions)
	}

	seeded, err := NewWithConfig(withTestBuild(Config{AdapterID: "aquarius-v1", Protocol: "aquarius"}))
	if err != nil {
		t.Fatal(err)
	}
	seeded.RegisterContracts(pool)
	seeded.RegisterShareTokens(map[string]string{token: pool, " ": pool, token + "x": ""})
	if !seeded.OwnsContract(token) {
		t.Fatal("registered share token is not owned")
	}
	s, err = seeded.DecodeState(&bindings.LedgerState{AMMPools: []bindings.AMMPoolState{{Protocol: "aquarius", ContractID: pool}}}, []bindings.ContractDataChange{bal}, 53795631)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.AMMPositions) != 1 {
		t.Fatalf("positions %#v", s.AMMPositions)
	}
	p := s.AMMPositions[0]
	if p.PoolContractID != pool || p.Address != holder || p.SharesRaw != "135267123588" || !p.HadShares {
		t.Fatalf("seeded resume position %#v", p)
	}
}

// UserRewardData(Address) keys a reward checkpoint by ANY address: a contract
// holder (aggregator / vault) accrues AQUA like an account does.
func TestUserRewardDataContractHolder(t *testing.T) {
	pool, _ := rsContract(t, 1)
	holder, holderVal := rsContract(t, 4)
	toClaim := rsSym("to_claim")
	acc := rsSym("pool_accumulated")
	m := xdr.ScMap{{Key: acc, Val: rsU128(7)}, {Key: toClaim, Val: rsU128(891992765)}}
	pm := &m
	val := xdr.ScVal{Type: xdr.ScValTypeScvMap, Map: &pm}

	a, err := NewWithConfig(withTestBuild(Config{AdapterID: "aquarius-v1", Protocol: "aquarius"}))
	if err != nil {
		t.Fatal(err)
	}
	a.RegisterContracts(pool)
	s, err := a.DecodeState(nil, []bindings.ContractDataChange{rsChange(t, pool, rsVec(rsSym("UserRewardData"), holderVal), val)}, 53826527)
	if err != nil {
		t.Fatal(err)
	}
	var got *bindings.AMMPositionState
	for i := range s.AMMPositions {
		if s.AMMPositions[i].Address == holder {
			got = &s.AMMPositions[i]
		}
	}
	if got == nil || got.PoolContractID != pool || got.PendingRewardRaw != "891992765" {
		t.Fatalf("contract-holder reward position missing: %#v", s.AMMPositions)
	}
}
