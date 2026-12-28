package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBLogicalLinkAdmission(t *testing.T) {
	body, err := os.ReadFile("../../../protocol/fixtures/duckdb-logical-link-v1.json")
	var fixture struct {
		Capability string
		Connect    json.RawMessage
	}
	if err != nil || json.Unmarshal(body, &fixture) != nil || fixture.Capability != DuckDBLogicalLinkCapability {
		t.Fatal("invalid fixture")
	}
	c, err := ParseCommand(fixture.Connect)
	if err != nil || c.Connection.DuckDBLinkOwner != "connected-target" {
		t.Fatal("missing bound target")
	}
	for _, denied := range [][]byte{
		bytes.Replace(fixture.Connect, []byte(`"connected-target"`), []byte(`null`), 1),
		bytes.Replace(fixture.Connect, []byte(`"connected-target"`), []byte(`""`), 1),
		bytes.Replace(fixture.Connect, []byte(`"readOnly": true`), []byte(`"readOnly": false`), 1),
		bytes.Replace(fixture.Connect, []byte(`"duckdbLinkOwner":`), []byte(`"sessionPurpose":"valueSearch","duckdbLinkOwner":`), 1),
		bytes.Replace(fixture.Connect, []byte(`"duckdbLinkOwner":`), []byte(`"duckdbLinkInstance":1,"duckdbLinkOwner":`), 1),
	} {
		if _, err := ParseCommand(denied); err == nil {
			t.Fatal("unsafe link owner accepted")
		}
	}
}
