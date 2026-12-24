package aquarius

import (
	"fmt"
	"sort"
	"strings"

	"github.com/lightgatehq/lidapters/bindings"
)

type Config struct {
	AdapterID string
	Protocol  string
	Routers   map[string]struct{}
	// PoolWasmHashes maps each approved pool build (lowercase hex WASM hash)
	// to its pool type. Required: a pool instance naming any other build is
	// not decoded. There is no allow-unknown switch. Hosts derive it from
	// their contract-version allow-list (see package versions).
	PoolWasmHashes map[string]string
	PoolSeeds      []PoolSeed
}

// PoolSeedPosition is one wallet's known position at the seed ledger.
type PoolSeedPosition struct {
	Address          string
	SharesRaw        string
	PendingRewardRaw string
}

// PoolSeed is a curated, operator-supplied snapshot of one pool's state at a
// known ledger (e.g. a frozen state snapshot taken for verification).
// Decoding raw ledger meta can only reconstruct pool state for entries WRITTEN
// inside the decoded ledger range; a pool whose instance entry predates the
// range would otherwise decode to nothing. The seed acts as a gap-fill floor in
// DecodeState: it only fills fields the decode has not observed, and never
// overrides values decoded from the chain. Seeds are config (fingerprinted), so
// changing them invalidates decode checkpoints by construction.
type PoolSeed struct {
	ContractID             string
	RouterContract         string
	PoolHash               string
	PoolType               string
	Tokens                 []string // asset IDs, token-index order
	ReservesRaw            []string // same order as Tokens
	TotalSharesRaw         string
	FeeFractionRaw         string
	ProtocolFeeFractionRaw string
	Positions              []PoolSeedPosition
}

func DefaultConfig() Config { return Config{AdapterID: "aquarius", Protocol: "aquarius"} }

type Adapter struct {
	cfg       Config
	contracts map[string]struct{}
	assets    map[string]struct{}
	// shareTokens maps a pool's LP share-token contract to its pool. The
	// mapping is discovered from the pool instance's TokenShare entry; LP
	// position state rides Balance writes on the share token, so those
	// contracts are owned and their balances decode as positions of the pool.
	shareTokens map[string]string
	// diagnostics records entries the decode refused to guess about (e.g. a
	// concentrated Position key without decodable tick bounds), overwritten
	// by each DecodeState call. See bindings.DecodeDiagnosticsProvider.
	diagnostics []bindings.DecodeDiagnostic
}

var _ bindings.ProtocolAdapter = (*Adapter)(nil)
var _ bindings.StateReporter = (*Adapter)(nil)
var _ bindings.AssetRegistrar = (*Adapter)(nil)
var _ bindings.DecodeDiagnosticsProvider = (*Adapter)(nil)

// LastDecodeDiagnostics reports the entries the most recent DecodeState call
// refused to decode rather than guess about. Same one-decode-at-a-time
// contract as the interface documents: read immediately after decoding.
func (a *Adapter) LastDecodeDiagnostics() []bindings.DecodeDiagnostic { return a.diagnostics }

func NewWithConfig(config Config) (*Adapter, error) {
	cfg := DefaultConfig()
	{
		c := config
		if c.AdapterID != "" {
			cfg.AdapterID = c.AdapterID
		}
		if c.Protocol != "" {
			cfg.Protocol = c.Protocol
		}
		cfg.Routers = copySet(c.Routers)
		cfg.PoolWasmHashes = map[string]string{}
		for k, v := range c.PoolWasmHashes {
			cfg.PoolWasmHashes[strings.ToLower(k)] = v
		}
		cfg.PoolSeeds = append(cfg.PoolSeeds, c.PoolSeeds...)
	}
	if cfg.AdapterID == "" || cfg.Protocol == "" {
		return nil, fmt.Errorf("aquarius: adapter id and protocol are required")
	}
	if len(cfg.PoolWasmHashes) == 0 {
		return nil, fmt.Errorf("aquarius: PoolWasmHashes is empty; list the approved pool builds explicitly")
	}
	a := &Adapter{cfg: cfg, contracts: map[string]struct{}{}, assets: map[string]struct{}{}, shareTokens: map[string]string{}}
	for id := range cfg.Routers {
		a.contracts[id] = struct{}{}
	}
	return a, nil
}

func copySet(in map[string]struct{}) map[string]struct{} {
	out := map[string]struct{}{}
	for k := range in {
		if strings.TrimSpace(k) != "" {
			out[k] = struct{}{}
		}
	}
	return out
}
func (a *Adapter) ID() string       { return a.cfg.AdapterID }
func (a *Adapter) Protocol() string { return a.cfg.Protocol }
func (a *Adapter) OwnsContract(id string) bool {
	if _, ok := a.contracts[id]; ok {
		return true
	}
	if _, ok := a.shareTokens[id]; ok {
		return true
	}
	_, ok := a.assets[id]
	return ok
}
func (a *Adapter) RegisterContracts(ids ...string) {
	for _, id := range ids {
		if strings.TrimSpace(id) != "" {
			a.contracts[id] = struct{}{}
		}
	}
}

// RegisterShareTokens seeds the LP share-token -> pool map. The decode
// otherwise learns it only from a pool instance's TokenShare key, which a
// resumed instance (config-hydrated pools) never re-reads until the pool's
// instance is written again — leaving in-window Balance writes attributed to
// the token contract as an unknown pool. Registered tokens are owned.
func (a *Adapter) RegisterShareTokens(tokenToPool map[string]string) {
	for token, pool := range tokenToPool {
		token, pool = strings.TrimSpace(token), strings.TrimSpace(pool)
		if token != "" && pool != "" {
			a.shareTokens[token] = pool
		}
	}
}
func (a *Adapter) RegisterAssetContracts(ids ...string) {
	for _, id := range ids {
		if strings.TrimSpace(id) != "" {
			a.assets[id] = struct{}{}
		}
	}
}
func (a *Adapter) StateAssetContracts(s *bindings.LedgerState) []string {
	set := map[string]struct{}{}
	if s != nil {
		for _, p := range s.AMMPools {
			if p.Protocol == a.cfg.Protocol {
				for _, t := range p.Tokens {
					if t.AssetID != "" {
						set[t.AssetID] = struct{}{}
					}
				}
			}
		}
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}
func (a *Adapter) StateStats(s *bindings.LedgerState) bindings.StateStats {
	var x bindings.StateStats
	if s == nil {
		return x
	}
	for _, p := range s.AMMPools {
		if p.Protocol == a.cfg.Protocol {
			x.Pools++
		}
	}
	seen := map[string]struct{}{}
	for _, p := range s.AMMPositions {
		seen[p.Address] = struct{}{}
	}
	x.Users = len(seen)
	return x
}
