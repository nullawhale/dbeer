package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestDuckDBRawExplainFormatsSharedScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-raw-explain-formats-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version              int
		Capability           string
		AdditionalCapability string
		Cases                []struct {
			Assessment json.RawMessage
			Run        json.RawMessage
			Preview    ExplainPreview
			Result     ExplainResult
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil || fixture.Version != 1 ||
		fixture.Capability != DuckDBRawExplainFormatsCapability ||
		fixture.AdditionalCapability != DuckDBAdditionalRawExplainFormatsCapability || len(fixture.Cases) != 3 {
		t.Fatal("invalid DuckDB raw format fixture", err)
	}
	for _, example := range fixture.Cases {
		run, err := ParseCommand(example.Run)
		if err != nil || run.Explain == nil || run.Authorization == "" {
			t.Fatal("invalid scoped execution fixture", err)
		}
		review, err := ParseCommand(example.Assessment)
		if err != nil || len(review.Operations) != 1 || !reflect.DeepEqual(run.Explain, review.Operations[0].Explain) {
			t.Fatal("authorization lost the exact format request", err)
		}
		request, preview, result := run.Explain, example.Preview, example.Result
		prefix := "EXPLAIN ("
		if request.Mode == "analyze" {
			prefix += "ANALYZE, "
		}
		if !preview.Support.Valid() || !result.Valid() || preview.Format != request.DuckDBFormat || result.Format != request.DuckDBFormat ||
			preview.Support.Format != "json" || result.Status != "rawOnly" || result.Mode != request.Mode || !result.Complete ||
			preview.SQL != prefix+"FORMAT "+strings.ToUpper(request.DuckDBFormat)+")\n"+request.SQL {
			t.Fatal("fixture did not select one exact raw output")
		}
		witness := []byte(`"duckDBFormat": "` + request.DuckDBFormat + `"`)
		for _, value := range []string{
			`null`, `false`, `""`, `"json"`, `"web"`, `"Graphviz"`, `"HTML"`,
			`"` + request.DuckDBFormat + `","options":{"mysql":{"format":"tree"}}`,
			`"` + request.DuckDBFormat + `","planKind":"custom"`, `"` + request.DuckDBFormat + `","duckDBWorkingCopy":true`,
			`"` + request.DuckDBFormat + `","writeIntent":{"disposition":"currentSession","expectedTransactionStatus":"idle"}`,
		} {
			invalid := bytes.Replace(example.Run, witness, []byte(`"duckDBFormat": `+value), 1)
			if _, err := ParseCommand(invalid); err == nil {
				t.Fatal("unsupported raw format scope was accepted", value)
			}
		}
		for _, mutation := range []struct{ old, new string }{
			{`"targetDocumentId": "doc"`, `"targetDocumentId": "other"`},
			{`"transactionStatus": "idle"`, `"transactionStatus": "transaction"`},
		} {
			if _, err := ParseCommand(bytes.Replace(example.Run, []byte(mutation.old), []byte(mutation.new), 1)); err == nil {
				t.Fatal("borrowed or non-idle owner was accepted")
			}
		}
		for _, mutation := range []func(*ExplainResult){
			func(r *ExplainResult) { r.Status = "tree" },
			func(r *ExplainResult) { r.Complete = false },
			func(r *ExplainResult) { r.Raw = "" },
			func(r *ExplainResult) { r.DuckDBWorkingCopy = "update" },
			func(r *ExplainResult) {
				r.Metrics = map[string]ExplainMetric{"latency": {Unit: "ms", Basis: "total", UnavailableReason: "notReported"}}
			},
		} {
			invalid := result
			mutation(&invalid)
			if invalid.Valid() {
				t.Fatal("a raw response acquired an incompatible shape")
			}
		}
	}
}
