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
//     runs CheckLedger on the change set of every ledger BEFORE handing it to
//     the adapter's DecodeState, threading the verified builds it returns
//     (bindings.LedgerState.Builds) from one ledger to the next. A write to a
//     contract whose build was never verified — no instance write in that
//     ledger, none carried — refuses as a missing build, whatever the
//     contract's role. Builds restored from storage (a restart, a checkpoint,
//     a chunk seed) pass CheckBuilds before anything folds on them.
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
	// Contract restricts the allowance to one contract id. Required for a
	// Stellar Asset allowance: the built-in token code is the same for every
	// asset, so approving it means approving a named token, one per
	// allowance. Optional for a WASM hash (empty: any contract in the role).
	Contract string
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
	byExec   map[Executable]map[Role][]Allowance
	byRole   map[Role][]Allowance
}

// NewPolicy validates and indexes a protocol's allow-list. Any problem is a
// startup error: an empty list, an unknown role, a hash that is not 32 bytes
// of lowercase hex, an allowance with both or neither of Hash and
// StellarAsset, a Stellar Asset allowance without a name or a contract, an
// allowance without evidence, or the same (executable, role, contract) listed
// twice.
func NewPolicy(protocol string, allowances []Allowance) (*Policy, error) {
	protocol = strings.TrimSpace(protocol)
	if protocol == "" {
		return nil, fmt.Errorf("versions: policy needs a protocol name")
	}
	if len(allowances) == 0 {
		return nil, fmt.Errorf("versions: %s: allow-list is empty; every protocol needs explicit approved versions", protocol)
	}
	p := &Policy{protocol: protocol, byExec: map[Executable]map[Role][]Allowance{}, byRole: map[Role][]Allowance{}}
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
			if strings.TrimSpace(a.Contract) == "" {
				return nil, fmt.Errorf("%s (%s): a Stellar Asset Contract allowance must name the token contract it approves", where, a.Role)
			}
		default:
			if !validHash(a.Hash) {
				return nil, fmt.Errorf("%s (%s): hash %q is not 64 lowercase hex characters", where, a.Role, a.Hash)
			}
		}
		a.Contract = strings.TrimSpace(a.Contract)
		exec := a.executable()
		roles := p.byExec[exec]
		if roles == nil {
			roles = map[Role][]Allowance{}
			p.byExec[exec] = roles
		}
		for _, prev := range roles[a.Role] {
			if prev.Contract == a.Contract {
				return nil, fmt.Errorf("%s: %s is listed twice for role %s%s", where, exec, a.Role, forContract(a.Contract))
			}
		}
		roles[a.Role] = append(roles[a.Role], a)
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

func forContract(id string) string {
	if id == "" {
		return ""
	}
	return " (contract " + id + ")"
}

// Allowed returns the allowance approving exec for role at contract, if any:
// one scoped to that contract, or one for any contract in the role.
func (p *Policy) Allowed(role Role, exec Executable, contract string) (Allowance, bool) {
	for _, a := range p.byExec[exec][role] {
		if a.Contract == "" || a.Contract == contract {
			return a, true
		}
	}
	return Allowance{}, false
}

// RolesFor lists the roles exec is approved for at contract, sorted.
func (p *Policy) RolesFor(exec Executable, contract string) []Role {
	out := make([]Role, 0, len(p.byExec[exec]))
	for r := range p.byExec[exec] {
		if _, ok := p.Allowed(r, exec, contract); ok {
			out = append(out, r)
		}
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
	// ReasonMissing: no verified build for a contract the fold reads — its
	// storage was written in a ledger with no instance write and no build
	// was carried for it, or an instance (or restored build) carries no
	// executable the gate can read.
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

// Bound returns every contract bound to a role (not those only a resolver
// answers for), sorted by contract id. A host uses it to verify the build
// of each watched contract before it folds anything.
func (g *Gate) Bound() []string {
	g.mu.RLock()
	out := make([]string, 0, len(g.roles))
	for id := range g.roles {
		out = append(out, id)
	}
	g.mu.RUnlock()
	sort.Strings(out)
	return out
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
	if _, ok := g.policy.Allowed(role, exec, contract); ok {
		return nil
	}
	if roles := g.policy.RolesFor(exec, contract); len(roles) > 0 {
		return refuse(ReasonWrongRole, roles)
	}
	return refuse(ReasonUnknown, nil)
}

// Builds is the verified build of each contract, keyed by contract id. A
// host carries it in bindings.LedgerState.Builds.
type Builds = map[string]bindings.ContractBuild

// CheckLedger is the gate a host runs on one ledger's change set — every
// change the adapter is about to decode, plus changes to any other contract
// the host bound to a role — before the adapter sees it. known is the
// verified builds carried into the ledger (nil on a first ledger).
//
//   - Every contract-instance write (a creation, and every later instance
//     change, which is where an upgrade lands) must carry an executable
//     approved for the contract's role; it becomes the contract's verified
//     build.
//   - Every other write to a contract — any storage entry, created, updated,
//     restored or removed — needs a verified build: one from an instance
//     write in the same ledger, or a carried one, which is checked against
//     the policy again (an approval withdrawn since it was recorded refuses).
//     With neither, the write refuses as a missing build, whatever the
//     contract's role.
//   - The removal (archival) of an instance carries no executable and no
//     data; it needs no build.
//
// The first refusal is returned, deterministically: instance writes in input
// order, then other writes in input order. On success it returns the builds
// to carry into the next ledger: known itself when the ledger verified no new
// build, else a new map (known is never mutated).
func (g *Gate) CheckLedger(changes []bindings.ContractDataChange, ledger int64, known Builds) (Builds, error) {
	var seen Builds
	for _, c := range changes {
		if !IsInstanceWrite(c) {
			continue
		}
		exec := ExecutableOf(*c.ValueXDR)
		if err := g.Check(c.ContractID, exec, ledger); err != nil {
			return known, err
		}
		if seen == nil {
			seen = Builds{}
		}
		seen[c.ContractID] = bindings.ContractBuild{Executable: string(exec), Ledger: ledger}
	}
	checked := map[string]struct{}{}
	for _, c := range changes {
		if isInstanceKey(c.KeyXDR) {
			continue
		}
		if _, ok := seen[c.ContractID]; ok {
			continue
		}
		if _, ok := checked[c.ContractID]; ok {
			continue
		}
		checked[c.ContractID] = struct{}{}
		b, ok := known[c.ContractID]
		if !ok {
			return known, g.Check(c.ContractID, "", ledger)
		}
		if err := g.Check(c.ContractID, Executable(b.Executable), ledger); err != nil {
			return known, err
		}
	}
	if len(seen) == 0 {
		return known, nil
	}
	out := make(Builds, len(known)+len(seen))
	for id, b := range known {
		out[id] = b
	}
	for id, b := range seen {
		out[id] = b
	}
	return out, nil
}

// CheckBuilds verifies builds restored from storage — a hydrated restart, a
// fold checkpoint, a chunk seed — against the policy and the contracts'
// roles, in contract order. An empty executable is a missing build. Run it
// before folding anything on the restored state.
func (g *Gate) CheckBuilds(known Builds, ledger int64) error {
	ids := make([]string, 0, len(known))
	for id := range known {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		exec := Executable(strings.ToLower(strings.TrimSpace(known[id].Executable)))
		if err := g.Check(id, exec, ledger); err != nil {
			return err
		}
	}
	return nil
}

// ApplyBuilds stamps each verified WASM build onto the matching pool record
// of state (Pools and AMMPools), overriding what the record carried. A host
// calls it on hydrated state, whose pool records may not have kept the hash
// they were folded under: the verified build is the one an adapter
// classifies a pool by. Records with no verified build are left as they are.
func ApplyBuilds(state *bindings.LedgerState) {
	if state == nil || len(state.Builds) == 0 {
		return
	}
	hashOf := func(id string) (string, bool) {
		b, ok := state.Builds[id]
		if !ok || b.Executable == "" || b.Executable == string(StellarAsset) {
			return "", false
		}
		return b.Executable, true
	}
	for i := range state.Pools {
		if h, ok := hashOf(state.Pools[i].ContractID); ok {
			state.Pools[i].WasmHash = h
		}
	}
	for i := range state.AMMPools {
		if h, ok := hashOf(state.AMMPools[i].ContractID); ok {
			state.AMMPools[i].WasmHash = h
		}
	}
}

var instanceKeyXDR = func() string {
	b, err := xdr.ScVal{Type: xdr.ScValTypeScvLedgerKeyContractInstance}.MarshalBinary()
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}()

func isInstanceKey(keyXDR string) bool { return keyXDR == instanceKeyXDR }

// IsInstanceKey reports whether a base64 contract-data key is the contract
// instance key.
func IsInstanceKey(keyXDR string) bool { return isInstanceKey(keyXDR) }

// IsInstanceWrite reports whether a change writes a contract instance (a
// creation or an update, not a removal): the changes CheckLedger reads a
// build from.
func IsInstanceWrite(c bindings.ContractDataChange) bool {
	return isInstanceKey(c.KeyXDR) && c.ValueXDR != nil && c.ChangeType != "Removed"
}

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
