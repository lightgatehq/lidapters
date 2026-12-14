package soroswap

import (
	"encoding/json"
	"fmt"

	"github.com/lightgatehq/lidapters/bindings"
)

// kindPair is the config kind for one Soroswap pair's carried AMMPoolState
// (tokens, reserves, total shares, wasm hash, discovery authority). It mirrors
// aquarius.pool: the host persists it to soroswap_pair_config so a restarted
// relay resumes with every pair's state in place instead of an empty pool set.
const kindPair = "soroswap.pair"

var _ bindings.ConfigStateful = (*Adapter)(nil)

func (a *Adapter) ConfigSchema() []bindings.ConfigTableSchema {
	return []bindings.ConfigTableSchema{{Kind: kindPair, Table: "soroswap_pair_config", Generated: []bindings.ConfigGeneratedColumn{{Name: "pool_type", SQLType: "text", Expr: "payload->>'PoolType'"}, {Name: "wasm_hash", SQLType: "text", Expr: "payload->>'WasmHash'"}}}}
}

// ConfigRecords emits one record per pair whose contract data changed this
// ledger, carrying the pair's freshly decoded state. Emit-on-change: an
// untouched pair produces nothing.
func (a *Adapter) ConfigRecords(next *bindings.LedgerState, changes []bindings.ContractDataChange, ledgerSeq int64) []bindings.ConfigRecord {
	if next == nil {
		return nil
	}
	touched := map[string]struct{}{}
	for _, c := range changes {
		touched[c.ContractID] = struct{}{}
	}
	var out []bindings.ConfigRecord
	for _, p := range next.AMMPools {
		if p.Protocol != a.cfg.Protocol {
			continue
		}
		if _, ok := touched[p.ContractID]; !ok {
			continue
		}
		b, _ := json.Marshal(p)
		out = append(out, bindings.ConfigRecord{Kind: kindPair, EntityKey: p.ContractID, Ledger: uint32(ledgerSeq), Payload: b})
	}
	return out
}

// HydrateConfig rebuilds the pair set from persisted records and re-registers
// each pair for decoding (pairs discovered before the restart never re-emit
// their factory PairAddressesNIndexed write).
func (a *Adapter) HydrateConfig(records []bindings.ConfigRecord) (*bindings.LedgerState, error) {
	s := &bindings.LedgerState{}
	for _, r := range records {
		if r.Kind != kindPair || r.Removed {
			continue
		}
		var p bindings.AMMPoolState
		if err := json.Unmarshal(r.Payload, &p); err != nil {
			return nil, fmt.Errorf("soroswap: hydrate pair %s: %w", r.EntityKey, err)
		}
		s.AMMPools = append(s.AMMPools, p)
		a.RegisterPairContracts(p.ContractID)
	}
	return s, nil
}
