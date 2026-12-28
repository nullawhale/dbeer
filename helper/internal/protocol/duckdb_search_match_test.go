package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBSearchMatchClosedWire(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-search-match-open-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version                int
		Capability             string
		Search, Reopen, Browse json.RawMessage
		Observation            json.RawMessage
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != Version || fixture.Capability != DuckDBSearchMatchOpenCapability {
		t.Fatal("invalid search-match fixture")
	}
	search, err := ParseCommand(fixture.Search)
	if err != nil || !search.Connection.DuckDBSearchMatches || search.Connection.SessionPurpose != DuckDBValueSearchPurpose {
		t.Fatal("invalid opted-in source")
	}
	reopen, err := ParseCommand(fixture.Reopen)
	if err != nil || !ValidDuckDBSearchMatchReceipt(reopen.Connection.DuckDBSearchMatchOpen) || reopen.Connection.SessionPurpose != "" {
		t.Fatal("invalid transient target")
	}
	browse, err := ParseCommand(fixture.Browse)
	if err != nil || !browse.ValidDuckDBValueSearchCommand() || browse.SessionID == "" {
		t.Fatal("invalid exact observation selector")
	}
	var result Response
	if json.Unmarshal(fixture.Observation, &result) != nil || result.DuckDBSearchMatch != reopen.Connection.DuckDBSearchMatchOpen {
		t.Fatal("invalid original observation")
	}
	if _, err := json.Marshal(result); err != nil {
		t.Fatal("captured same-row receipt cannot be emitted", err)
	}
	for _, denied := range [][]byte{
		bytes.Replace(fixture.Search, []byte(`"duckdbSearchMatches": true`), []byte(`"duckdbSearchMatches": false`), 1),
		bytes.Replace(fixture.Search, []byte(`"valueSearch"`), []byte(`"structure"`), 1),
		bytes.Replace(fixture.Reopen, []byte(`"connect"`), []byte(`"duckdb.create"`), 1),
		bytes.Replace(fixture.Reopen, []byte(`"readOnly": true`), []byte(`"readOnly": false`), 1),
		bytes.Replace(fixture.Reopen, []byte(`"duckdbSearchMatchOpen":`), []byte(`"duckdbSearchMatches": true, "duckdbSearchMatchOpen":`), 1),
	} {
		if _, err := ParseCommand(denied); err == nil {
			t.Fatal("match authority escaped the exact native local connect scope")
		}
	}
}

func TestDuckDBSearchMatchScalarWire(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-search-scalar-matches-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version                int
		Capability             string
		Search, Reopen, Browse json.RawMessage
		Observation            Response
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != Version || fixture.Capability != DuckDBSearchScalarMatchesCapability {
		t.Fatal("invalid scalar-search fixture")
	}
	source, err := ParseCommand(fixture.Search)
	if err != nil || !source.Connection.DuckDBSearchMatches || !source.Connection.DuckDBSearchScalarMatches {
		t.Fatal("scalar match opt-in was lost")
	}
	selector, err := ParseCommand(fixture.Browse)
	if err != nil || !selector.ValidDuckDBValueSearchCommand() {
		t.Fatal("invalid scalar observation selector")
	}
	target, err := ParseCommand(fixture.Reopen)
	if err != nil || target.Connection.DuckDBSearchScalarMatches || target.Connection.DuckDBSearchMatchOpen != fixture.Observation.DuckDBSearchMatch {
		t.Fatal("invalid ordinary scalar reopen")
	}
	for _, denied := range [][]byte{
		bytes.Replace(fixture.Search, []byte(`"duckdbSearchScalarMatches": true`), []byte(`"duckdbSearchScalarMatches": false`), 1),
		bytes.Replace(fixture.Search, []byte(`"duckdbSearchMatches": true,`), nil, 1),
		bytes.Replace(fixture.Search, []byte(`"valueSearch"`), []byte(`"structure"`), 1),
		bytes.Replace(fixture.Reopen, []byte(`"duckdbSearchMatchOpen":`), []byte(`"duckdbSearchScalarMatches": true, "duckdbSearchMatchOpen":`), 1),
	} {
		if _, err := ParseCommand(denied); err == nil {
			t.Fatal("unnegotiated scalar source was accepted")
		}
	}
	observation := fixture.Observation
	if _, err := json.Marshal(observation); err != nil {
		t.Fatal("exact scalar observation was refused", err)
	}
	observation.Truncated = true
	if _, err := json.Marshal(observation); err == nil {
		t.Fatal("truncated observation carried a receipt")
	}
	observation.Truncated = false
	observation.NativeValues[0][0].Kind = "text"
	if _, err := json.Marshal(observation); err == nil {
		t.Fatal("wrong native kind carried a receipt")
	}
}
