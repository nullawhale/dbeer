package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestDuckDBWorkingCopyExplainSharedScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-working-copy-explain-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Assessment json.RawMessage
		Run        json.RawMessage
		Preview    ExplainPreview
		Result     json.RawMessage
	}
	var result ExplainResult
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != 1 ||
		fixture.Capability != DuckDBWorkingCopyExplainCapability ||
		json.Unmarshal(fixture.Result, &result) != nil || !result.Valid() {
		t.Fatal("invalid working-copy Explain fixture")
	}
	run, err := ParseCommand(fixture.Run)
	if err != nil || run.Explain == nil || !run.Explain.DuckDBWorkingCopy || run.Explain.WriteIntent != nil ||
		run.Authorization == "" || fixture.Preview.SQL != "EXPLAIN (ANALYZE, FORMAT JSON)\n"+run.Explain.SQL ||
		fixture.Preview.DuckDBWorkingCopy != "update" || result.DuckDBWorkingCopy != "update" || result.DML != nil {
		t.Fatal("working copy was confused with a current-session write intent")
	}
	review, err := ParseCommand(fixture.Assessment)
	if err != nil || len(review.Operations) != 1 || !reflect.DeepEqual(run.Explain, review.Operations[0].Explain) {
		t.Fatal("working-copy authorization lost its exact request")
	}
	for _, replacement := range []string{
		"false", "null", "\"true\"", `true,"parameters":[]`, `true,"planKind":"custom"`,
		`true,"writeIntent":{"disposition":"currentSession","expectedTransactionStatus":"idle"}`,
	} {
		if _, err := ParseCommand(bytes.Replace(fixture.Run, []byte(`"duckDBWorkingCopy": true`),
			[]byte(`"duckDBWorkingCopy": `+replacement), 1)); err == nil {
			t.Fatal("unsupported working-copy option was accepted", replacement)
		}
	}
	if _, err := ParseCommand(bytes.Replace(fixture.Run, []byte(`"transactionStatus": "idle"`),
		[]byte(`"transactionStatus": "transaction"`), 1)); err == nil {
		t.Fatal("working copy acquired existing-transaction authority")
	}
	for _, replacement := range []string{"null", "true", `""`, `"select"`} {
		raw := bytes.Replace(fixture.Result, []byte(`"duckDBWorkingCopy": "update"`), []byte(`"duckDBWorkingCopy": `+replacement), 1)
		if json.Unmarshal(raw, &result) == nil {
			t.Fatal("result accepted an unreviewed working-copy operation", replacement)
		}
	}
}

func TestDuckDBWorkingCopyInsertCTEWireSharesExactAuthorizationShape(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-working-copy-explain-cte-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Assessment json.RawMessage
		Run        json.RawMessage
		Preview    ExplainPreview
		Result     ExplainResult
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != 1 ||
		fixture.Capability != DuckDBWorkingCopyExplainCTECapability || !fixture.Result.Valid() {
		t.Fatal("invalid working-copy CTE fixture")
	}
	run, err := ParseCommand(fixture.Run)
	if err != nil || run.Explain == nil || !run.Explain.DuckDBWorkingCopy ||
		run.Explain.WriteIntent != nil || run.Explain.Parameters != nil ||
		fixture.Preview.SQL != "EXPLAIN (ANALYZE, FORMAT JSON)\n"+run.Explain.SQL ||
		fixture.Preview.DuckDBWorkingCopy != "insertCTE" || fixture.Result.DuckDBWorkingCopy != "insertCTE" || fixture.Result.DML != nil {
		t.Fatal("the scoped CTE does not retain its explicit reviewed copy disposition")
	}
	review, err := ParseCommand(fixture.Assessment)
	if err != nil || len(review.Operations) != 1 || !reflect.DeepEqual(run.Explain, review.Operations[0].Explain) {
		t.Fatal("the working-copy CTE approval does not match exact execution")
	}
}

func TestDuckDBWorkingCopyBoundFixtureRequiresSameDocumentAndTypedValues(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-working-copy-dml-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Assessment json.RawMessage
		Run        json.RawMessage
		Preview    ExplainPreview
		Result     ExplainResult
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != 2 || fixture.Capability != DuckDBWorkingCopyDMLCapability || !fixture.Result.Valid() ||
		fixture.Result.DuckDBWorkingCopy != "updateCTE" || fixture.Preview.DuckDBWorkingCopy != "updateCTE" {
		t.Fatal("bad bound copy fixture")
	}
	review, err := ParseCommand(fixture.Assessment)
	if err != nil || len(review.Operations) != 1 {
		t.Fatal("invalid bound working-copy review")
	}
	run, err := ParseCommand(fixture.Run)
	if err != nil || run.Explain == nil || !run.Explain.DuckDBWorkingCopy || !reflect.DeepEqual(review.Operations[0].Explain, run.Explain) ||
		len(run.Explain.Parameters) != 2 || bytes.Contains([]byte(fixture.Preview.SQL), []byte(*run.Explain.Parameters[1].Value)) {
		t.Fatal("working-copy request lost original parameters or leaked a value into the preview")
	}
	for from, replacement := range map[string]string{
		`"targetDocumentId": "doc"`: `"targetDocumentId": "another"`,
		`"value": "2"`:              `"value": "-1"`,
		`"type": "ubigint"`:         `"type": "UBIGINT"`,
		`"duckDBWorkingCopy": true`: `"duckDBWorkingCopy": true, "duckDBFormat":"text"`,
	} {
		if _, err := ParseCommand(bytes.Replace(fixture.Run, []byte(from), []byte(replacement), 1)); err == nil {
			t.Fatal("unsupported bound working-copy request acquired authority")
		}
	}
}
