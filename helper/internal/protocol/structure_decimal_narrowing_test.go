package protocol

import (
	"encoding/json"
	"os"
	"testing"
)

func TestMariaDBDecimalNarrowingSharedContract(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/mariadb-decimal-narrowing-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Legacy  json.RawMessage
		Valid   []json.RawMessage
		Invalid []string
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if command, err := ParseCommand(fixture.Legacy); err != nil || command.Structure.ObserveMariaDBDecimalNarrowing {
		t.Fatal("legacy load changed")
	}
	for _, request := range fixture.Valid {
		command, err := ParseCommand(request)
		if err != nil || command.Structure == nil ||
			!command.Structure.ObserveMariaDBDecimalNarrowing && (command.Structure.Draft == nil || !command.Structure.Draft.MariaDBDecimalNarrowing) {
			t.Fatal("valid dedicated load or preview was rejected")
		}
	}
	for _, request := range fixture.Invalid {
		if _, err := ParseCommand([]byte(request)); err == nil {
			t.Fatal("invalid DECIMAL marker, target, or combined draft was accepted")
		}
	}
}
