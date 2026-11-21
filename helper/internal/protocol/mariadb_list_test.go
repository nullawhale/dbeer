package protocol

import (
	"encoding/json"
	"os"
	"testing"
)

func TestMariaDBListSharedContract(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/mariadb-list-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Legacy  json.RawMessage
		Valid   []json.RawMessage
		Invalid []string
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if c, err := ParseCommand(fixture.Legacy); err != nil || c.Structure.Physical.MariaDBList != nil {
		t.Fatal("ordinary inspect inherited a LIST option")
	}
	for _, frame := range fixture.Valid {
		if _, err := ParseCommand(frame); err != nil {
			t.Fatal("valid dedicated LIST frame refused")
		}
	}
	for _, frame := range fixture.Invalid {
		if _, err := ParseCommand([]byte(frame)); err == nil {
			t.Fatal("invalid LIST opt-in, bound or operation passed")
		}
	}
}
