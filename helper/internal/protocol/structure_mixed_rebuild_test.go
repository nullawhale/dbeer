package protocol

import (
	"encoding/json"
	"os"
	"testing"
)

func TestMariaDBMixedRebuildSharedContract(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/mariadb-mixed-rebuild-v1.json")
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
	if command, err := ParseCommand(fixture.Legacy); err != nil || command.Structure.Draft.MariaDBMixedRebuild {
		t.Fatal("legacy numeric rebuild shape changed")
	}
	for _, request := range fixture.Valid {
		command, err := ParseCommand(request)
		if err != nil || command.Structure == nil ||
			!command.Structure.ObserveMariaDBMixedRebuild && (command.Structure.Draft == nil || !command.Structure.Draft.MariaDBMixedRebuild) {
			t.Fatal("valid dedicated mixed rebuild request rejected")
		}
	}
	for _, request := range fixture.Invalid {
		if _, err := ParseCommand([]byte(request)); err == nil {
			t.Fatal("invalid mixed rebuild marker, target or combined draft accepted")
		}
	}
}
