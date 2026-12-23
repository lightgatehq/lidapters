package aquarius

import (
	"testing"

	"github.com/lightgatehq/lidapters/bindings"
	"github.com/stellar/go-stellar-sdk/xdr"
)

func poolInstanceChange(t *testing.T, contract string, exec xdr.ContractExecutable) bindings.ContractDataChange {
	t.Helper()
	key, err := xdr.MarshalBase64(xdr.ScVal{Type: xdr.ScValTypeScvLedgerKeyContractInstance})
	if err != nil {
		t.Fatal(err)
	}
	sym := xdr.ScSymbol("pool_type")
	typ := xdr.ScSymbol("stable")
	storage := xdr.ScMap{{Key: xdr.ScVal{Type: xdr.ScValTypeScvSymbol, Sym: &sym}, Val: xdr.ScVal{Type: xdr.ScValTypeScvSymbol, Sym: &typ}}}
	val, err := xdr.MarshalBase64(xdr.ScVal{Type: xdr.ScValTypeScvContractInstance, Instance: &xdr.ScContractInstance{Executable: exec, Storage: &storage}})
	if err != nil {
		t.Fatal(err)
	}
	return bindings.ContractDataChange{ContractID: contract, KeyXDR: key, ValueXDR: &val, Durability: "persistent", ChangeType: "Updated", Live: true}
}

func wasmExec(b byte) xdr.ContractExecutable {
	var h xdr.Hash
	for i := range h {
		h[i] = b
	}
	return xdr.ContractExecutable{Type: xdr.ContractExecutableTypeContractExecutableWasm, WasmHash: &h}
}

func TestEmptyPoolBuildTableIsAConstructionError(t *testing.T) {
	if _, err := NewWithConfig(Config{}); err == nil {
		t.Fatal("an empty pool build table was accepted; it must be an explicit list")
	}
}

func TestPoolInstanceBuildGate(t *testing.T) {
	known := "1111111111111111111111111111111111111111111111111111111111111111"
	a, err := NewWithConfig(Config{PoolWasmHashes: map[string]string{known: "stable"}})
	if err != nil {
		t.Fatal(err)
	}
	a.RegisterContracts("CKNOWN", "CUNKNOWN")
	s, err := a.DecodeState(nil, []bindings.ContractDataChange{
		poolInstanceChange(t, "CKNOWN", wasmExec(0x11)),
		poolInstanceChange(t, "CUNKNOWN", wasmExec(0x99)),
	}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.AMMPools) != 1 || s.AMMPools[0].ContractID != "CKNOWN" || s.AMMPools[0].WasmHash != known {
		t.Fatalf("want only the approved build decoded, got %+v", s.AMMPools)
	}
}
