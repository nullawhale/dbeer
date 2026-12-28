package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBSearchPredicateContract(t *testing.T) {
	body, err := os.ReadFile("../../../protocol/fixtures/duckdb-search-predicates-v1.json")
	var fixture struct {
		Version                                  int
		Capability                               string
		Search, Reopen, Browse, Interval, Prefix json.RawMessage
		Observation                              Response
		Samples                                  []struct{ Type, Input, Canonical, Rejected string }
	}
	if err != nil || json.Unmarshal(body, &fixture) != nil || fixture.Version != Version || fixture.Capability != DuckDBSearchPredicatesCapability {
		t.Fatal("invalid fixture")
	}
	source, err := ParseCommand(fixture.Search)
	if err != nil || !source.Connection.DuckDBSearchPredicates || !fixture.Observation.ValidDuckDBSearchObservation() {
		t.Fatal("missing bound search admission")
	}
	for _, denied := range [][]byte{
		bytes.Replace(fixture.Search, []byte(`"duckdbSearchPredicates": true`), []byte(`"duckdbSearchPredicates": false`), 1),
		bytes.Replace(fixture.Search, []byte(`"duckdbSearchScalarMatches": true,`), nil, 1),
		bytes.Replace(fixture.Reopen, []byte(`"duckdbSearchMatchOpen":`), []byte(`"duckdbSearchPredicates": true, "duckdbSearchMatchOpen":`), 1),
	} {
		if _, err := ParseCommand(denied); err == nil {
			t.Fatal("unpaired search flags")
		}
	}
	for _, input := range []json.RawMessage{fixture.Prefix, fixture.Interval} {
		c, err := ParseCommand(input)
		if err != nil || !c.ValidDuckDBSearchCommand(true) || c.ValidDuckDBValueSearchCommand() {
			t.Fatal("operator gate")
		}
		end := c.Catalog.FilterExpression.Children[1].Condition
		end.Column = "other"
		if c.ValidDuckDBSearchCommand(true) {
			t.Fatal("multiple projections admitted")
		}
		end.Column = "id"
		end.Operator = "lt"
		upper := "z"
		end.Value = &upper
		if c.ValidDuckDBSearchCommand(true) {
			t.Fatal("arbitrary prefix upper bound")
		}
	}
	for _, sample := range fixture.Samples {
		if got, ok := DuckDBSearchOperand(sample.Type, sample.Input); !ok || got != sample.Canonical {
			t.Fatal("canonical", sample.Type)
		}
		if _, ok := DuckDBSearchOperand(sample.Type, sample.Rejected); ok {
			t.Fatal("invalid", sample.Type)
		}
	}
}
