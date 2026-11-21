package protocol

import (
	"encoding/json"
	"os"
	"testing"
)

func TestMariaDBNumericRebuildSharedContract(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/mariadb-numeric-rebuild-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Valid   []json.RawMessage
		Invalid []string
	}
	if json.Unmarshal(raw, &fixture) != nil {
		t.Fatal("invalid fixture")
	}
	for _, request := range fixture.Valid {
		if _, err := ParseCommand(request); err != nil {
			t.Fatal("reviewed numeric rebuild load or preview was rejected")
		}
	}
	for _, request := range fixture.Invalid {
		if _, err := ParseCommand([]byte(request)); err == nil {
			t.Fatal("invalid rebuild observation authority was accepted")
		}
	}
}
