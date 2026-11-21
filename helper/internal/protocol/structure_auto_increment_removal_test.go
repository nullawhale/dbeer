package protocol

import (
	"encoding/json"
	"os"
	"testing"
)

func TestMariaDBAutoIncrementRemovalSharedLoadContract(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/mariadb-auto-increment-removal-v1.json")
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
		command, err := ParseCommand(request)
		if err != nil || command.Structure == nil || !command.Structure.ObserveMariaDBAutoIncrementRemoval {
			t.Fatal("opted-in ordinary structure load rejected")
		}
	}
	for _, request := range fixture.Invalid {
		if _, err := ParseCommand([]byte(request)); err == nil {
			t.Fatal("non-load, create target or unproven observation marker accepted")
		}
	}
}
