package aquarius

// Archival is not removal (D-23), and a dust range is an observed zero.
//
// Both rules were found by the cross-engine continuation gates against the
// relay.rs reference fold on pubnet:
//   - ledger 62,367,676, stable pool CCWNKTTM…: the pool's RewardInvDataV2
//     entry is evicted in the same ledger as a live instance update and a
//     router-hop trade. Treating that eviction as a pool teardown dropped the
//     ledger's trade, update_reserves and pool snapshot.
//   - concentrated pools CBBMQBNH…, CCV2X5TH… and others: a bot rolls a
//     ~960-liquidity range one tick band at a time. Both principals round
//     to 0, so the position never surfaced until its close tombstone, and
//     every liquidity transition was lost.

import (
	"testing"
	"time"

	"github.com/lightgatehq/lidapters/bindings"
	"github.com/stellar/go-stellar-sdk/xdr"
)

func u32ScVal(t *testing.T, n uint32) xdr.ScVal {
	t.Helper()
	v, err := xdr.NewScVal(xdr.ScValTypeScvU32, xdr.Uint32(n))
	if err != nil {
		t.Fatalf("u32 scval: %v", err)
	}
	return v
}

func entryGone(t *testing.T, contractID string, key xdr.ScVal, changeType string) bindings.ContractDataChange {
	t.Helper()
	return bindings.ContractDataChange{ContractID: contractID, KeyXDR: b64ScVal(t, key), ValueXDR: nil, Durability: "persistent", ChangeType: changeType, Live: false}
}

func archivalFixture(t *testing.T) (*Adapter, *bindings.LedgerState, map[string]xdr.ScVal) {
	t.Helper()
	a, err := NewWithConfig(withTestBuild(Config{}))
	if err != nil {
		t.Fatal(err)
	}
	a.RegisterContracts("pool")
	owner := accountVal(t, 7)
	prior := &bindings.LedgerState{
		AMMPools: []bindings.AMMPoolState{{Protocol: "aquarius", ContractID: "pool", PoolType: "concentrated", SqrtPriceX96: "79228162514264337593543950336", Tokens: []bindings.AMMTokenReserve{{AssetID: "a"}, {AssetID: "b"}}}},
	}
	// Seed a live range position through a real write so its key matches
	// what DecodeState derives.
	posKey := vecVal(t, symVal(t, "Position"), owner, i32ScVal(t, -40), i32ScVal(t, 40))
	state, err := a.DecodeState(prior, []bindings.ContractDataChange{
		entryWrite(t, "pool", posKey, mapEntriesVal(t, [2]xdr.ScVal{symVal(t, "liquidity"), u128ScVal(t, 777)})),
	}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.AMMPools) != 1 || len(state.AMMPositions) != 1 || state.AMMPositions[0].LiquidityRaw != "777" {
		t.Fatalf("fixture: %#v", state)
	}
	keys := map[string]xdr.ScVal{
		"instance":        {Type: xdr.ScValTypeScvLedgerKeyContractInstance},
		"RewardInvDataV2": vecVal(t, symVal(t, "RewardInvDataV2"), u32ScVal(t, 3), u32ScVal(t, 0)),
		"TickChunk":       vecVal(t, symVal(t, "TickChunk"), u32ScVal(t, 1)),
		"Position":        posKey,
		"UserRewardData":  vecVal(t, symVal(t, "UserRewardData"), owner),
	}
	return a, state, keys
}

// TestEvictionIsArchivalNotTeardown: a network eviction of ANY entry —
// pool-global bookkeeping, the instance itself, or a holder's own entry —
// leaves the pool and every holding exactly as they were.
func TestEvictionIsArchivalNotTeardown(t *testing.T) {
	for _, name := range []string{"RewardInvDataV2", "TickChunk", "instance", "Position", "UserRewardData"} {
		t.Run(name, func(t *testing.T) {
			a, state, keys := archivalFixture(t)
			next, err := a.DecodeState(state, []bindings.ContractDataChange{entryGone(t, "pool", keys[name], "evicted")}, 101)
			if err != nil {
				t.Fatal(err)
			}
			if len(next.AMMPools) != 1 {
				t.Fatalf("eviction of %s tore the pool down: %#v", name, next.AMMPools)
			}
			if len(next.AMMPositions) != 1 || next.AMMPositions[0].LiquidityRaw != "777" {
				t.Fatalf("eviction of %s changed the holding: %#v", name, next.AMMPositions)
			}
		})
	}
}

// TestTTLLapseIsArchivalNotTeardown: a lapsed TTL (the last live change
// type, forced not-live by LiveUntilLedgerSeq) is archival too.
func TestTTLLapseIsArchivalNotTeardown(t *testing.T) {
	a, state, keys := archivalFixture(t)
	until := uint32(50)
	v := b64ScVal(t, u32ScVal(t, 1))
	lapsed := bindings.ContractDataChange{ContractID: "pool", KeyXDR: b64ScVal(t, keys["RewardInvDataV2"]), ValueXDR: &v, Durability: "persistent", ChangeType: "Updated", Live: true, LiveUntilLedgerSeq: &until}
	next, err := a.DecodeState(state, []bindings.ContractDataChange{lapsed}, 101)
	if err != nil {
		t.Fatal(err)
	}
	if len(next.AMMPools) != 1 || len(next.AMMPositions) != 1 {
		t.Fatalf("TTL lapse tore state down: %#v", next)
	}
}

// TestOnChainRemovalScopes: an explicit on-chain removal changes exactly
// what it names — a pool-global entry nothing, a holder's range its own
// liquidity, the instance the whole pool.
func TestOnChainRemovalScopes(t *testing.T) {
	t.Run("pool-global entry keeps the pool", func(t *testing.T) {
		a, state, keys := archivalFixture(t)
		next, err := a.DecodeState(state, []bindings.ContractDataChange{entryGone(t, "pool", keys["RewardInvDataV2"], "LedgerEntryChangeTypeLedgerEntryRemoved")}, 101)
		if err != nil {
			t.Fatal(err)
		}
		if len(next.AMMPools) != 1 || len(next.AMMPositions) != 1 || next.AMMPositions[0].LiquidityRaw != "777" {
			t.Fatalf("removed RewardInvDataV2 changed pool state: %#v", next)
		}
	})
	t.Run("range removal closes only that range", func(t *testing.T) {
		a, state, keys := archivalFixture(t)
		next, err := a.DecodeState(state, []bindings.ContractDataChange{entryGone(t, "pool", keys["Position"], "Removed")}, 101)
		if err != nil {
			t.Fatal(err)
		}
		if len(next.AMMPools) != 1 || len(next.AMMPositions) != 1 || next.AMMPositions[0].LiquidityRaw != "0" || !next.AMMPositions[0].HadShares {
			t.Fatalf("range removal: %#v", next)
		}
	})
	t.Run("instance removal deletes the pool", func(t *testing.T) {
		a, state, keys := archivalFixture(t)
		next, err := a.DecodeState(state, []bindings.ContractDataChange{entryGone(t, "pool", keys["instance"], "Removed")}, 101)
		if err != nil {
			t.Fatal(err)
		}
		if len(next.AMMPools) != 0 || len(next.AMMPositions) != 0 {
			t.Fatalf("instance removal left state: %#v", next)
		}
	})
}

// TestDustRangeIsAnObservedZero: a live range whose principals both round
// to 0 emits both legs at amount 0, carrying its liquidity as the share.
// Absent liquidity and uncomputable principals stay silent.
func TestDustRangeIsAnObservedZero(t *testing.T) {
	a, err := NewWithConfig(withTestBuild(Config{}))
	if err != nil {
		t.Fatal(err)
	}
	pool := bindings.AMMPoolState{Protocol: "aquarius", ContractID: "pool", PoolType: "concentrated", SqrtPriceX96: "79228162514264337593543950336", Tokens: []bindings.AMMTokenReserve{{AssetID: "a"}, {AssetID: "b"}}}
	run := func(p bindings.AMMPositionState) []bindings.AMMPositionComponent {
		t.Helper()
		out, err := a.Transform(bindings.TransformInput{LedgerSeq: 9, CloseTime: time.Unix(9, 0).UTC(), State: &bindings.LedgerState{
			AMMPools:     []bindings.AMMPoolState{pool},
			AMMPositions: []bindings.AMMPositionState{p},
		}})
		if err != nil {
			t.Fatal(err)
		}
		var principal []bindings.AMMPositionComponent
		for _, c := range out.AMMComponents {
			if c.ComponentKind == "range_principal" {
				principal = append(principal, c)
			}
		}
		return principal
	}
	base := bindings.AMMPositionState{Address: "u", PoolContractID: "pool", TickLower: 600, TickUpper: 620, HadShares: true}

	dust := base
	dust.LiquidityRaw, dust.Principal0Raw, dust.Principal1Raw = "970", "0", "0"
	got := run(dust)
	if len(got) != 2 {
		t.Fatalf("dust range must emit both legs, got %#v", got)
	}
	for _, c := range got {
		if c.AmountRaw != "0" || c.ShareAmountRaw != "970" || c.Metadata["closed"] == "true" || c.TickLower == nil || *c.TickLower != 600 {
			t.Fatalf("bad dust leg %#v", c)
		}
	}

	oneLeg := base
	oneLeg.LiquidityRaw, oneLeg.Principal0Raw, oneLeg.Principal1Raw = "5000", "0", "123"
	if got := run(oneLeg); len(got) != 1 || got[0].AmountRaw != "123" {
		t.Fatalf("an out-of-range position keeps its single non-zero leg (the host completes the zero leg): %#v", got)
	}

	uncomputable := base
	uncomputable.LiquidityRaw = "970"
	uncomputable.TickLower, uncomputable.TickUpper = 0, 0
	pool.SqrtPriceX96 = ""
	if got := run(uncomputable); len(got) != 0 {
		t.Fatalf("uncomputable principals must stay silent: %#v", got)
	}
}
