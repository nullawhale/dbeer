package protocol

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestDuckDBDataSyncWireIsClosedAndBound(t *testing.T) {
	b, err := os.ReadFile("../../../protocol/fixtures/duckdb-data-sync-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Version                         int
		Capability                      string
		Describe, Start, Preview, Apply json.RawMessage
		PreviewResult, ApplyResult      Response
	}
	if err = json.Unmarshal(b, &f); err != nil || f.Capability != DuckDBDataComparisonExtendedCapability || f.Version != Version {
		t.Fatal("invalid fixture", err)
	}
	for _, frame := range []json.RawMessage{f.Describe, f.Start, f.Preview, f.Apply} {
		c, err := ParseCommand(frame)
		if err != nil || c.DataComparison == nil {
			t.Fatal("valid comparison scope rejected", err)
		}
		encoded, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = ParseCommand(encoded); err != nil {
			t.Fatal(err)
		}
	}
	review := f.PreviewResult.DataComparison.DuckDBReview
	if !review.Changes.Valid() || DuckDBDataReviewDigest("sync-job", review.ModelDigest, *review.Changes) != review.ReviewDigest || review.ReviewDigest != f.ApplyResult.DataComparison.DuckDBReview.ReviewDigest {
		t.Fatal("review changed during transport")
	}
	for _, frame := range []string{
		strings.Replace(string(f.Describe), `"duckDBSync": true`, `"duckDBSync": false`, 1),
		strings.Replace(string(f.Start), `"duckDBExtended": true`, `"duckDBExtended": false`, 1),
		strings.Replace(string(f.Start), `"duckDBScalarKeys": true`, `"duckDBScalarKeys": false`, 1),
		strings.Replace(string(f.Start), `"readOnly": false`, `"readOnly": true`, 1),
		strings.Replace(string(f.Start), `"readOnly": true`, `"readOnly": false`, 1),
		strings.Replace(string(f.Start), `"reviewedWrites": true`, `"reviewedWrites": false`, 1),
		strings.Replace(string(f.Start), "right.duckdb", "left.duckdb", 1),
		strings.Replace(string(f.Preview), `"jobId"`, `"sql":"DELETE FROM evidence","jobId"`, 1),
		strings.Replace(string(f.Apply), `"confirmed": true`, `"confirmed": false`, 1),
		strings.Replace(string(f.Apply), `"confirmed": true`, `"confirmed": true, "changes":[]`, 1),
		strings.Replace(string(f.Apply), `"confirmed": true`, `"confirmed": true, "confirmed": false`, 1),
		strings.Replace(string(f.Apply), review.ReviewDigest, "bad", 1),
	} {
		if _, err := ParseCommand([]byte(frame)); err == nil {
			t.Fatal("forged synchronization or unsafe connection admitted")
		}
	}
}
