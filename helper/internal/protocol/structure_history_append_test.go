package protocol

import (
	"encoding/json"
	"os"
	"testing"
)

func TestMariaDBTimestampHistoryAppendSharedContract(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/mariadb-timestamp-history-append-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Valid   []json.RawMessage
		Invalid []string
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	for i, request := range fixture.Valid {
		c, err := ParseCommand(request)
		if err != nil || c.Structure == nil ||
			!c.Structure.ObserveMariaDBTimestampHistoryAppend && (c.Structure.Draft == nil || !c.Structure.Draft.MariaDBTimestampHistoryAppend) {
			t.Errorf("valid history append request %d rejected", i)
		}
	}
	for i, request := range fixture.Invalid {
		if _, err := ParseCommand([]byte(request)); err == nil {
			t.Errorf("invalid history append request %d admitted", i)
		}
	}
}
