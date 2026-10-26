package contract_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// contract.go must be a byte-identical copy of the frozen contracts/v3/adapter.go.
// Any change to the adapter interface needs a Decision Record and a v3 contract.
func TestContractCopyIsVerbatim(t *testing.T) {
	copyBytes, err := os.ReadFile("contract.go")
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "v3", "adapter.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(copyBytes, frozen) {
		t.Fatal("adapters/profile/contract/contract.go differs from contracts/v3/adapter.go; " +
			"restore it with: cp contracts/v3/adapter.go adapters/profile/contract/contract.go")
	}
}
