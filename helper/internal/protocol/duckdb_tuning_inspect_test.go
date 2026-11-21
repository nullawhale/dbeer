package protocol

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestDuckDBTuningInspectSharedContract(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-tuning-inspect-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Command    json.RawMessage
		Reply      Response
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != 1 || fixture.Capability != DuckDBTuningInspectCapability {
		t.Fatal("invalid exact DuckDB inspection fixture")
	}
	command, err := ParseCommand(fixture.Command)
	reply := fixture.Reply
	if err != nil || command.Type != "tuning.inspect" || command.TuningInspect == nil ||
		reply.Type != "tuning.inspect.result" || reply.SessionID != command.SessionID || reply.QueryID != command.QueryID ||
		reply.TransactionStatus != "idle" || reply.TuningInspection == nil || !reply.TuningInspection.Valid() {
		t.Fatal("contract lost exact Estimate and observation", err)
	}
	if terminal, err := json.Marshal(reply); err != nil || !json.Valid(terminal) {
		t.Fatal("read-only observation could not travel on the existing tuning terminal", err)
	}
	for _, invalid := range []any{nil, "", strings.Repeat("x", MaxIDBytes+1), 42} {
		var fields map[string]any
		_ = json.Unmarshal(fixture.Command, &fields)
		fields["tuningInspect"].(map[string]any)["estimateQueryId"] = invalid
		malformed, _ := json.Marshal(fields)
		if _, err := ParseCommand(malformed); err == nil {
			t.Fatalf("invalid transient Estimate ID accepted: %v", invalid)
		}
	}
	missing := *command.TuningInspect
	missing.EstimateQueryID = ""
	if missing.Valid() {
		t.Fatal("portable Estimate was admitted")
	}
	copyCapture := *command.TuningInspect
	copyCapture.Source.DuckDBWorkingCopy = true
	if copyCapture.Valid() {
		t.Fatal("working-copy Estimate was admitted")
	}
	rawCapture := *command.TuningInspect
	rawCapture.Capture.Format = "text"
	if rawCapture.Valid() {
		t.Fatal("raw text Estimate was admitted")
	}
	advice := *reply.TuningInspection.DuckDBART
	for _, changed := range []DuckDBTuningARTAdvice{
		{NodeID: "1", Column: "unsafe;sql", EstimatedRows: "1"},
		{NodeID: "1", Column: advice.Column, EstimatedRows: "01"},
		{NodeID: "other", Column: advice.Column, EstimatedRows: "1"},
	} {
		if changed.Valid() {
			t.Fatal("invalid read-only observation admitted")
		}
	}
	withActions := *reply.TuningInspection
	withActions.Variants = []TuningVariant{{}}
	if withActions.Valid() {
		t.Fatal("DuckDB inspection gained variant scope")
	}
}
