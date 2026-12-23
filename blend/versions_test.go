package blend

import "testing"

func TestEmptyPoolBuildTableIsAConstructionError(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("an empty V2 pool build table was accepted; it must be an explicit list")
	}
}
