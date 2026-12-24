package blend

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"sort"
	"testing"

	"github.com/lightgatehq/lidapters/bindings"
	"github.com/lightgatehq/lidapters/blend/contracts"
	"github.com/stellar/go-stellar-sdk/xdr"
)

// backstopEvictionFixture is every backstop contract_data key the network
// evicted (CAP-0062) on the v1 and v2 Blend backstops between ledgers
// 65,934,119 and 66,151,049, with the entry's archived value as Soroban RPC
// getLedgerEntries returns it. An archived entry cannot change until it is
// restored, so that value is the value the entry held when it was evicted.
type backstopEvictionFixture struct {
	Source    string                `json:"source"`
	Evictions []backstopEvictionRow `json:"evictions"`
}

type backstopEvictionRow struct {
	Ledger   int64  `json:"ledger"`
	Contract string `json:"contract"`
	Kind     string `json:"kind"`
	Args     string `json:"args"`
	KeyXDR   string `json:"key_xdr"`
	EntryXDR string `json:"entry_xdr"`
}

const (
	mainnetBackstopV1 = "CAO3AGAMZVRMHITL36EJ2VZQWKYRPWMQAPDQD5YEOF3GIF7T44U4JAL3"
	mainnetBackstopV2 = "CAQQR5SWBXKIGZKPBZDH3KM5GQ5GUTPKB7JAFCINLZBC5WXPJKRG3IM7"
)

func loadBackstopEvictions(t *testing.T) map[int64][]backstopEvictionRow {
	t.Helper()
	raw, err := os.ReadFile("testdata/backstop_evictions_mainnet.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture backstopEvictionFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	byLedger := map[int64][]backstopEvictionRow{}
	for _, row := range fixture.Evictions {
		byLedger[row.Ledger] = append(byLedger[row.Ledger], row)
	}
	return byLedger
}

// archivedValue extracts the ScVal from an RPC LedgerEntryData blob.
func archivedValue(t *testing.T, row backstopEvictionRow) string {
	t.Helper()
	var data xdr.LedgerEntryData
	if err := xdr.SafeUnmarshalBase64(row.EntryXDR, &data); err != nil {
		t.Fatalf("decode entry %s@%d: %v", row.Args, row.Ledger, err)
	}
	cd, ok := data.GetContractData()
	if !ok {
		t.Fatalf("entry %s@%d is not contract data", row.Args, row.Ledger)
	}
	value, err := xdr.MarshalBase64(cd.Val)
	if err != nil {
		t.Fatalf("encode value: %v", err)
	}
	return value
}

// liveWrite is the entry as it stood before eviction.
func liveWrite(t *testing.T, row backstopEvictionRow) bindings.ContractDataChange {
	value := archivedValue(t, row)
	return bindings.ContractDataChange{
		ContractID: row.Contract,
		KeyXDR:     row.KeyXDR,
		ValueXDR:   &value,
		Durability: "ContractDataDurabilityPersistent",
		ChangeType: "LedgerEntryUpdated",
		Live:       true,
	}
}

// evictedChange is the change a host synthesizes from the close meta's
// evicted-key set: not live, no value, ChangeType "evicted".
func evictedChange(row backstopEvictionRow) bindings.ContractDataChange {
	return bindings.ContractDataChange{
		ContractID: row.Contract,
		KeyXDR:     row.KeyXDR,
		Durability: "ContractDataDurabilityPersistent",
		ChangeType: "evicted",
		Live:       false,
	}
}

func newBackstopAdapter(t *testing.T) *Adapter {
	adapter := newTestAdapter(t)
	adapter.RegisterContracts(mainnetBackstopV1, mainnetBackstopV2)
	return adapter
}

func sortedLedgers(byLedger map[int64][]backstopEvictionRow) []int64 {
	ledgers := make([]int64, 0, len(byLedger))
	for ledger := range byLedger {
		ledgers = append(ledgers, ledger)
	}
	sort.Slice(ledgers, func(i, j int) bool { return ledgers[i] < ledgers[j] })
	return ledgers
}

func backstopsByKey(positions []contracts.BackstopPosition) map[string]contracts.BackstopPosition {
	out := make(map[string]contracts.BackstopPosition, len(positions))
	for _, position := range positions {
		out[typedBackstopEntityKey(position.Address, position.PoolContractID)] = position
	}
	return out
}

func removals(dirty []bindings.DirtyBackstop) []bindings.DirtyBackstop {
	var out []bindings.DirtyBackstop
	for _, d := range dirty {
		if d.Kind == bindings.DirtyRemoval {
			out = append(out, d)
		}
	}
	return out
}

// TestMainnetBackstopEvictionsRemoveNoHolder replays every real backstop
// eviction ledger. The holders still own their shares on-chain (the entries are
// archived, restorable), so an eviction must neither report a Removal nor alter
// the carried balance — whether the adapter carries the holder (warm) or has
// never seen it (cold start).
func TestMainnetBackstopEvictionsRemoveNoHolder(t *testing.T) {
	t.Parallel()
	byLedger := loadBackstopEvictions(t)
	if len(byLedger) == 0 {
		t.Fatal("empty fixture")
	}
	for _, ledger := range sortedLedgers(byLedger) {
		rows := byLedger[ledger]
		t.Run(fmt.Sprintf("%d_warm", ledger), func(t *testing.T) {
			adapter := newBackstopAdapter(t)
			var writes, evictions []bindings.ContractDataChange
			for _, row := range rows {
				writes = append(writes, liveWrite(t, row))
				evictions = append(evictions, evictedChange(row))
			}
			prior, err := adapter.DecodeState(nil, writes, ledger-1)
			if err != nil {
				t.Fatalf("seed %d: %v", ledger, err)
			}
			if len(prior.Backstops) == 0 {
				t.Fatalf("seed %d decoded no backstop holder", ledger)
			}
			next, err := adapter.DecodeState(prior, evictions, ledger)
			if err != nil {
				t.Fatalf("decode %d: %v", ledger, err)
			}
			if got := removals(adapter.LastDirtyBackstops()); len(got) != 0 {
				t.Errorf("ledger %d: eviction reported %d backstop Removals (would close holders that still hold): %+v", ledger, len(got), got)
			}
			before, after := backstopsByKey(prior.Backstops), backstopsByKey(next.Backstops)
			for key, held := range before {
				kept, ok := after[key]
				if !ok {
					t.Errorf("ledger %d: holder %s dropped by eviction (shares %s)", ledger, key, held.UserSharesRaw)
					continue
				}
				if kept.UserSharesRaw != held.UserSharesRaw || !reflect.DeepEqual(kept.Q4W, held.Q4W) ||
					kept.EmisIndexRaw != held.EmisIndexRaw || kept.UnclaimedEmissionsRaw != held.UnclaimedEmissionsRaw {
					t.Errorf("ledger %d: holder %s changed by eviction: %+v -> %+v", ledger, key, held, kept)
				}
			}
		})
		t.Run(fmt.Sprintf("%d_cold", ledger), func(t *testing.T) {
			adapter := newBackstopAdapter(t)
			var evictions []bindings.ContractDataChange
			for _, row := range rows {
				evictions = append(evictions, evictedChange(row))
			}
			if _, err := adapter.DecodeState(nil, evictions, ledger); err != nil {
				t.Fatalf("decode %d: %v", ledger, err)
			}
			if got := removals(adapter.LastDirtyBackstops()); len(got) != 0 {
				t.Errorf("ledger %d cold: eviction reported %d backstop Removals: %+v", ledger, len(got), got)
			}
		})
		t.Run(fmt.Sprintf("%d_ttl_lapse", ledger), func(t *testing.T) {
			adapter := newBackstopAdapter(t)
			var writes, lapses []bindings.ContractDataChange
			lapsed := uint32(ledger - 1)
			for _, row := range rows {
				writes = append(writes, liveWrite(t, row))
				change := liveWrite(t, row)
				change.LiveUntilLedgerSeq = &lapsed
				lapses = append(lapses, change)
			}
			prior, err := adapter.DecodeState(nil, writes, ledger-1)
			if err != nil {
				t.Fatalf("seed %d: %v", ledger, err)
			}
			next, err := adapter.DecodeState(prior, lapses, ledger)
			if err != nil {
				t.Fatalf("decode %d: %v", ledger, err)
			}
			if got := removals(adapter.LastDirtyBackstops()); len(got) != 0 {
				t.Errorf("ledger %d: TTL lapse reported %d backstop Removals: %+v", ledger, len(got), got)
			}
			if len(next.Backstops) != len(prior.Backstops) {
				t.Errorf("ledger %d: TTL lapse changed holder count %d -> %d", ledger, len(prior.Backstops), len(next.Backstops))
			}
		})
	}
}

// TestMainnetBackstopRealDeleteStillRemoves keeps the genuine-delete path: the
// same real keys at the same real ledgers, flagged LedgerEntryRemoved (the
// contract cleared them), must still report every holder whose balance and
// accrual both went as a Removal. (No genuine removal of a backstop UserBalance
// occurs in this window; the ChangeType is the only difference from the
// eviction case above.)
func TestMainnetBackstopRealDeleteStillRemoves(t *testing.T) {
	t.Parallel()
	byLedger := loadBackstopEvictions(t)
	for _, ledger := range []int64{65934119, 66119695} {
		rows := byLedger[ledger]
		if len(rows) == 0 {
			t.Fatalf("fixture has no rows at %d", ledger)
		}
		adapter := newBackstopAdapter(t)
		var writes, deletes []bindings.ContractDataChange
		holders := map[string]bool{}
		for _, row := range rows {
			writes = append(writes, liveWrite(t, row))
			change := evictedChange(row)
			change.ChangeType = "LedgerEntryRemoved"
			deletes = append(deletes, change)
		}
		prior, err := adapter.DecodeState(nil, writes, ledger-1)
		if err != nil {
			t.Fatalf("seed %d: %v", ledger, err)
		}
		for key := range backstopsByKey(prior.Backstops) {
			holders[key] = true
		}
		next, err := adapter.DecodeState(prior, deletes, ledger)
		if err != nil {
			t.Fatalf("decode %d: %v", ledger, err)
		}
		got := removals(adapter.LastDirtyBackstops())
		if len(got) != len(holders) || len(got) == 0 {
			t.Fatalf("ledger %d: real delete reported %d Removals, want %d: %+v", ledger, len(got), len(holders), got)
		}
		for _, d := range got {
			if !holders[typedBackstopEntityKey(d.Address, d.PoolContractID)] {
				t.Errorf("ledger %d: unexpected Removal %+v", ledger, d)
			}
		}
		if len(next.Backstops) != 0 {
			t.Errorf("ledger %d: real delete left %d holders", ledger, len(next.Backstops))
		}
	}
}
