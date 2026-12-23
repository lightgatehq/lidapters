// Package versions is the contract-version gate shared by every adapter in
// this module.
//
// A protocol adapter decodes a contract's storage under the assumption that
// the contract runs code whose layout and semantics were reviewed. On Soroban
// that code is identified by the contract instance's executable: a WASM hash,
// or the built-in Stellar Asset Contract. A contract can be created with, or
// upgraded to, code nobody reviewed, and the storage it then writes may decode
// cleanly while meaning something else. The gate makes that a hard refusal
// instead of a silent fold.
//
// The package provides the mechanism only. It ships no hashes: which builds a
// host trusts is the host's decision, made on its own review evidence, and is
// supplied as a list of Allowance values. The pieces are:
//
//   - Policy: the explicit allow-list for ONE protocol, per role. Built once at
//     startup; an empty list, a malformed hash or an unnamed Stellar Asset
//     allowance is a startup error. There is no default-allow and no bypass.
//   - Gate: a Policy plus the role each watched contract is expected to play.
//     The host binds every contract it registers with an adapter to a role and
//     runs CheckChanges on the owned change set of every ledger BEFORE handing
//     it to the adapter's DecodeState, and CheckState on any state it hydrates
//     from storage after a restart.
//   - RefusedError: what the gate returns. It names the protocol, contract,
//     role, executable and ledger, and why the version was refused.
//
// A refusal means: decode nothing from this ledger for this protocol, write no
// output derived from it, and do not advance past it as if it were healthy.
// How a host isolates the refused protocol from the others it runs is the
// host's concern; the gate is pure and holds no per-ledger state.
package versions

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/lightgatehq/lidapters/bindings"
	"github.com/stellar/go-stellar-sdk/xdr"
)

// Role is the part a contract plays in its protocol. The gate checks a hash
// against the role the host expects the contract to play, so a reviewed pool
// build deployed as, say, a router is refused.
type Role string

const (
	RoleRoot       Role = "root"
	RoleFactory    Role = "factory"
	RoleRouter     Role = "router"
	RoleManager    Role = "manager"
	RolePool       Role = "pool"
	RoleStake      Role = "stake"
	RoleShareToken Role = "share_token"
	RoleVault      Role = "vault"
	RoleOracle     Role = "oracle"
	// RoleOracleFeed is a price feed an oracle reads from (a Reflector feed
	// behind a Blend oracle aggregator). It is separate from RoleOracle so a
	// feed build approved for feeds cannot pass for an aggregator.
	RoleOracleFeed Role = "oracle_feed"
	// RoleBackstop is Blend's backstop contract (pool insurance deposits).
	RoleBackstop Role = "backstop"
	// RoleComet is the Comet weighted pool whose LP token backs a Blend
	// backstop.
	RoleComet Role = "comet"
	// RoleAsset is a token contract whose own storage an adapter decodes for
	// metadata (a reserve asset, a reward token). Usually a Stellar Asset
	// Contract, which needs an explicit named allowance like any other build.
	RoleAsset Role = "asset"
)

var knownRoles = map[Role]struct{}{
	RoleRoot: {}, RoleFactory: {}, RoleRouter: {}, RoleManager: {}, RolePool: {},
	RoleStake: {}, RoleShareToken: {}, RoleVault: {}, RoleOracle: {},
	RoleOracleFeed: {}, RoleBackstop: {}, RoleComet: {}, RoleAsset: {},
}

// KnownRoles lists every role the gate accepts, sorted.
func KnownRoles() []Role {
	out := make([]Role, 0, len(knownRoles))
	for r := range knownRoles {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// StellarAsset is the executable label used for the built-in Stellar Asset
// Contract, which has no WASM hash.
const StellarAsset = "stellar_asset"

// Executable is a contract instance's code identity: a lowercase hex WASM
// hash, or StellarAsset. Empty means the instance carried no recognisable
// executable.
type Executable string

// Allowance approves one executable for one role of one protocol.
type Allowance struct {
	Role Role
	// Hash is the lowercase hex WASM hash. Exactly one of Hash and
	// StellarAsset must be set.
	Hash string
	// StellarAsset approves the built-in Stellar Asset Contract for Role. It
	// must carry a Name: the allowance is explicit and named, never implied.
	StellarAsset bool
	// Name labels the build (e.g. "pool v2.0.0"). Required for StellarAsset.
	Name string
	// Class is an optional adapter-specific classification carried with the
	// build, e.g. an AMM pool's curve type. The gate does not interpret it.
	Class string
	// Evidence cites the review that approved this build. Required: an
	// allowance without evidence is not an approval.
	Evidence string
}

func (a Allowance) executable() Executable {
	if a.StellarAsset {
		return StellarAsset
	}
	return Executable(a.Hash)
}

// Policy is the explicit allow-list for one protocol.
type Policy struct {
	protocol string
	byExec   map[Executable]map[Role]Allowance
	byRole   map[Role][]Allowance
}

// NewPolicy validates and indexes a protocol's allow-list. Any problem is a
// startup error: an empty list, an unknown role, a hash that is not 32 bytes
// of lowercase hex, an allowance with both or neither of Hash and
// StellarAsset, a Stellar Asset allowance without a name, an allowance
// without evidence, or the same (executable, role) listed twice.
func NewPolicy(protocol string, allowances []Allowance) (*Policy, error) {
	protocol = strings.TrimSpace(protocol)
	if protocol == "" {
		return nil, fmt.Errorf("versions: policy needs a protocol name")
	}
	if len(allowances) == 0 {
		return nil, fmt.Errorf("versions: %s: allow-list is empty; every protocol needs explicit approved versions", protocol)
	}
	p := &Policy{protocol: protocol, byExec: map[Executable]map[Role]Allowance{}, byRole: map[Role][]Allowance{}}
	for i, a := range allowances {
		where := fmt.Sprintf("versions: %s: allowance %d", protocol, i)
		if _, ok := knownRoles[a.Role]; !ok {
			return nil, fmt.Errorf("%s: unknown role %q", where, a.Role)
		}
		if strings.TrimSpace(a.Evidence) == "" {
			return nil, fmt.Errorf("%s (%s): no review evidence cited", where, a.Role)
		}
		switch {
		case a.StellarAsset && a.Hash != "":
			return nil, fmt.Errorf("%s (%s): sets both a hash and stellar_asset", where, a.Role)
		case a.StellarAsset:
			if strings.TrimSpace(a.Name) == "" {
				return nil, fmt.Errorf("%s (%s): a Stellar Asset Contract allowance must be named", where, a.Role)
			}
		default:
			if !validHash(a.Hash) {
				return nil, fmt.Errorf("%s (%s): hash %q is not 64 lowercase hex characters", where, a.Role, a.Hash)
			}
		}
		exec := a.executable()
		roles := p.byExec[exec]
		if roles == nil {
			roles = map[Role]Allowance{}
			p.byExec[exec] = roles
		}
		if _, dup := roles[a.Role]; dup {
			return nil, fmt.Errorf("%s: %s is listed twice for role %s", where, exec, a.Role)
		}
		roles[a.Role] = a
		p.byRole[a.Role] = append(p.byRole[a.Role], a)
	}
	return p, nil
}

func validHash(h string) bool {
	if len(h) != 64 || strings.ToLower(h) != h {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil
}

// Protocol is the protocol this policy covers.
func (p *Policy) Protocol() string { return p.protocol }

// Allowed returns the allowance approving exec for role, if any.
func (p *Policy) Allowed(role Role, exec Executable) (Allowance, bool) {
	a, ok := p.byExec[exec][role]
	return a, ok
}

// RolesFor lists the roles exec is approved for, sorted.
func (p *Policy) RolesFor(exec Executable) []Role {
	out := make([]Role, 0, len(p.byExec[exec]))
	for r := range p.byExec[exec] {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ForRole lists the allowances for one role, in list order. Adapters that
// classify by build (an AMM pool's curve type, Blend's pool scalar) derive
// their lookup tables from this, so the allow-list stays the one source.
func (p *Policy) ForRole(role Role) []Allowance {
	return append([]Allowance(nil), p.byRole[role]...)
}

// Reason says why a version was refused.
type Reason string

const (
	// ReasonUnknown: the executable is not approved for any role.
	ReasonUnknown Reason = "unknown_version"
	// ReasonWrongRole: the executable is approved, but not for the role this
	// contract is expected to play.
	ReasonWrongRole Reason = "wrong_role"
	// ReasonMissing: the instance (or hydrated state) carries no executable
	// the gate can read.
	ReasonMissing Reason = "missing_version"
	// ReasonUnbound: the contract is watched but the host never said which
	// role it plays, so no version can be approved for it.
	ReasonUnbound Reason = "no_role_bound"
)

// RefusedError is a refused contract version. It carries everything an
// operator needs to approve or reject the build.
type RefusedError struct {
	Protocol   string
	Contract   string
	Role       Role
	Executable Executable
	Ledger     int64
	Reason     Reason
	// ApprovedFor lists the roles this executable IS approved for (wrong-role
	// refusals only).
	ApprovedFor []Role
}

func (e *RefusedError) Error() string {
	exec := string(e.Executable)
	if exec == "" {
		exec = "<none>"
	}
	role := string(e.Role)
	if role == "" {
		role = "<unbound>"
	}
	msg := fmt.Sprintf("contract version refused: protocol=%s contract=%s role=%s hash=%s ledger=%d reason=%s",
		e.Protocol, e.Contract, role, exec, e.Ledger, e.Reason)
	if len(e.ApprovedFor) > 0 {
		names := make([]string, len(e.ApprovedFor))
		for i, r := range e.ApprovedFor {
			names[i] = string(r)
		}
		msg += " approved_for=" + strings.Join(names, ",")
	}
	return msg
}

// Gate is a Policy plus the expected role of every watched contract. Bind is
// safe to call while another goroutine checks (hosts bind discovered
// contracts mid-fold); the checks themselves are pure.
type Gate struct {
	policy   *Policy
	mu       sync.RWMutex
	roles    map[string]Role
	resolver func(contract string) (Role, bool)
}

// NewGate wraps a policy. A nil policy is an error: there is no gate without
// an allow-list.
func NewGate(policy *Policy) (*Gate, error) {
	if policy == nil {
		return nil, fmt.Errorf("versions: gate needs a policy")
	}
	return &Gate{policy: policy, roles: map[string]Role{}}, nil
}

// Policy returns the gate's allow-list.
func (g *Gate) Policy() *Policy { return g.policy }

// Protocol is the gated protocol.
func (g *Gate) Protocol() string { return g.policy.protocol }

// Bind records the role each contract is expected to play. Binding a
// contract to a second, different role is an error: one contract plays one
// part.
func (g *Gate) Bind(role Role, ids ...string) error {
	if _, ok := knownRoles[role]; !ok {
		return fmt.Errorf("versions: %s: unknown role %q", g.policy.protocol, role)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if prev, ok := g.roles[id]; ok && prev != role {
			return fmt.Errorf("versions: %s: contract %s is already bound as %s, cannot rebind as %s", g.policy.protocol, id, prev, role)
		}
		g.roles[id] = role
	}
	return nil
}

// SetResolver installs a fallback for contracts the host did not Bind
// because the adapter registers them itself while decoding (an AMM pair the
// factory's registry names, a share token a pool's instance names). The
// resolver must answer only for contracts whose role is certain from how the
// adapter came to own them; an unresolved contract stays unbound and refuses.
func (g *Gate) SetResolver(resolve func(contract string) (Role, bool)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.resolver = resolve
}

// RoleOf returns the role a contract is bound to (or resolved to).
func (g *Gate) RoleOf(contract string) (Role, bool) {
	g.mu.RLock()
	r, ok := g.roles[contract]
	resolve := g.resolver
	g.mu.RUnlock()
	if ok {
		return r, true
	}
	if resolve != nil {
		if r, ok := resolve(contract); ok {
			if _, known := knownRoles[r]; known {
				return r, true
			}
		}
	}
	return "", false
}

// Check approves or refuses one contract's executable at a ledger.
func (g *Gate) Check(contract string, exec Executable, ledger int64) error {
	role, bound := g.RoleOf(contract)
	refuse := func(reason Reason, approvedFor []Role) error {
		return &RefusedError{Protocol: g.policy.protocol, Contract: contract, Role: role, Executable: exec, Ledger: ledger, Reason: reason, ApprovedFor: approvedFor}
	}
	if !bound {
		return refuse(ReasonUnbound, nil)
	}
	if exec == "" {
		return refuse(ReasonMissing, nil)
	}
	if _, ok := g.policy.Allowed(role, exec); ok {
		return nil
	}
	if roles := g.policy.RolesFor(exec); len(roles) > 0 {
		return refuse(ReasonWrongRole, roles)
	}
	return refuse(ReasonUnknown, nil)
}

// CheckChanges inspects every contract-instance write in a ledger's change
// set — the creation of a contract and every later instance change, which is
// where an upgrade lands — and refuses the first one whose executable is not
// approved for the contract's role. Removed or archived instances carry no
// executable and are not version changes, so they pass. Pass the changes the
// adapter is about to decode (its owned set); the order of the result is the
// order of the input, so a refusal is deterministic.
func (g *Gate) CheckChanges(changes []bindings.ContractDataChange, ledger int64) error {
	for _, c := range changes {
		if !isInstanceKey(c.KeyXDR) {
			continue
		}
		if c.ValueXDR == nil || c.ChangeType == "Removed" {
			continue
		}
		if err := g.Check(c.ContractID, ExecutableOf(*c.ValueXDR), ledger); err != nil {
			return err
		}
	}
	return nil
}

// CheckState verifies the executables recorded in state an adapter hydrated
// from storage (after a restart, state does not come from instance writes,
// so the hashes it carries must pass the same gate). It covers every state
// slice that records a WASM hash: lending pools and AMM pools, for contracts
// in the pool role (or not bound at all, which refuses). An empty hash on a
// hydrated pool is a missing version and refuses.
func (g *Gate) CheckState(state *bindings.LedgerState, ledger int64) error {
	return g.CheckStateFor(state, ledger, nil)
}

// CheckStateFor is CheckState restricted to the given contracts (nil means
// every contract). A host runs it after each fold over the contracts the
// ledger wrote to, so a contract whose storage changes while its state holds
// no verified executable — its instance was never seen inside the folded
// window and nothing was hydrated for it — refuses as a missing version
// instead of folding writes from code nobody identified.
func (g *Gate) CheckStateFor(state *bindings.LedgerState, ledger int64, only map[string]struct{}) error {
	if state == nil {
		return nil
	}
	type item struct{ contract, hash string }
	var items []item
	for _, p := range state.Pools {
		items = append(items, item{p.ContractID, p.WasmHash})
	}
	for _, p := range state.AMMPools {
		items = append(items, item{p.ContractID, p.WasmHash})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].contract < items[j].contract })
	for _, it := range items {
		if it.contract == "" {
			continue
		}
		if only != nil {
			if _, ok := only[it.contract]; !ok {
				continue
			}
		}
		// These slices describe pools. An entry for a contract bound to
		// another role is not a pool record (an adapter may keep a
		// placeholder entry for a backstop or oracle whose storage it
		// reads); that contract's build is checked on its instance writes.
		if role, bound := g.RoleOf(it.contract); bound && role != RolePool {
			continue
		}
		if err := g.Check(it.contract, Executable(strings.ToLower(strings.TrimSpace(it.hash))), ledger); err != nil {
			return err
		}
	}
	return nil
}

var instanceKeyXDR = func() string {
	b, err := xdr.ScVal{Type: xdr.ScValTypeScvLedgerKeyContractInstance}.MarshalBinary()
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}()

func isInstanceKey(keyXDR string) bool { return keyXDR == instanceKeyXDR }

// ExecutableOf reads the executable out of a base64 contract-instance value.
// It returns "" when the value is not a readable instance.
func ExecutableOf(valueXDR string) Executable {
	raw, err := base64.StdEncoding.DecodeString(valueXDR)
	if err != nil {
		return ""
	}
	var v xdr.ScVal
	if err := v.UnmarshalBinary(raw); err != nil {
		return ""
	}
	inst, ok := v.GetInstance()
	if !ok {
		return ""
	}
	switch inst.Executable.Type {
	case xdr.ContractExecutableTypeContractExecutableWasm:
		if h, ok := inst.Executable.GetWasmHash(); ok {
			return Executable(xdr.Hash(h).HexString())
		}
	case xdr.ContractExecutableTypeContractExecutableStellarAsset:
		return StellarAsset
	}
	return ""
}
