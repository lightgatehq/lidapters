package soroswap

import (
	"reflect"
	"testing"

	"github.com/lightgatehq/lidapters/bindings"
)

// TestConfigRecordsHydrateRoundTrip: the pairs decoded at a ledger emit one
// soroswap.pair record each; a FRESH adapter hydrated from those records owns
// the pairs again and yields the same pool state a one-pass decode carried.
func TestConfigRecordsHydrateRoundTrip(t *testing.T) {
	a := mainnetAdapter(t)
	changes := []bindings.ContractDataChange{
		fixtureChange(t, cdlmPair, "pubnet-L063750862-soroswap-pair-instance-cdlm-layoutu32", "instance", "Updated"),
		fixtureChange(t, cam7Pair, "pubnet-L063751402-soroswap-pair-instance-cam7-layoutu32", "instance", "Updated"),
	}
	next, err := a.DecodeState(nil, changes, 63751402)
	if err != nil {
		t.Fatal(err)
	}
	records := a.ConfigRecords(next, changes, 63751402)
	if len(records) != 2 {
		t.Fatalf("want 2 pair records (touched pairs only), got %d", len(records))
	}
	for _, r := range records {
		if r.Kind != kindPair || r.Ledger != 63751402 || r.Removed || len(r.Payload) == 0 {
			t.Fatalf("bad record %#v", r)
		}
	}

	fresh, err := NewWithConfig(withFixtureBuild(Config{Factories: map[string]struct{}{factoryID: {}}}))
	if err != nil {
		t.Fatal(err)
	}
	if fresh.OwnsContract(cdlmPair) {
		t.Fatal("fresh adapter already owns the pair before hydration")
	}
	seed, err := fresh.HydrateConfig(records)
	if err != nil {
		t.Fatal(err)
	}
	if !fresh.OwnsContract(cdlmPair) || !fresh.OwnsContract(cam7Pair) {
		t.Fatal("hydration did not re-register the pairs")
	}
	if fresh.OwnsContract(cccdPair) {
		t.Fatal("hydration registered an untouched pair")
	}
	if !reflect.DeepEqual(seed.AMMPools, next.AMMPools) {
		t.Fatalf("hydrated pools differ:\n got %#v\nwant %#v", seed.AMMPools, next.AMMPools)
	}
}

// TestConfigRecordsUntouchedPairEmitsNothing: a pair carried in state but not
// changed this ledger produces no record.
func TestConfigRecordsUntouchedPairEmitsNothing(t *testing.T) {
	a := mainnetAdapter(t)
	next, err := a.DecodeState(nil, []bindings.ContractDataChange{
		fixtureChange(t, cdlmPair, "pubnet-L063750862-soroswap-pair-instance-cdlm-layoutu32", "instance", "Updated"),
	}, 63750862)
	if err != nil {
		t.Fatal(err)
	}
	if got := a.ConfigRecords(next, nil, 63750863); len(got) != 0 {
		t.Fatalf("untouched ledger emitted %d records", len(got))
	}
	if got := a.ConfigRecords(nil, nil, 63750863); got != nil {
		t.Fatalf("nil state emitted %#v", got)
	}
}

// TestHydrateConfigSkipsTombstonesAndOtherKinds.
func TestHydrateConfigSkipsTombstonesAndOtherKinds(t *testing.T) {
	a := mainnetAdapter(t)
	s, err := a.HydrateConfig([]bindings.ConfigRecord{
		{Kind: kindPair, EntityKey: "CX", Removed: true},
		{Kind: "aquarius.pool", EntityKey: "CY", Payload: []byte(`{"ContractID":"CY"}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.AMMPools) != 0 {
		t.Fatalf("hydrated %#v", s.AMMPools)
	}
	if _, err := a.HydrateConfig([]bindings.ConfigRecord{{Kind: kindPair, EntityKey: "CZ", Payload: []byte("{")}}); err == nil {
		t.Fatal("corrupt payload hydrated without error")
	}
}
