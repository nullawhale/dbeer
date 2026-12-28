package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestDuckDBCheckpointSharedStrictOwnerFrames(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-checkpoint-v1.json")
	var fixture struct {
		Version                                        int
		Capability                                     string
		Preview, Review, Assess, Grant, Apply, Receipt json.RawMessage
	}
	if err != nil || json.Unmarshal(raw, &fixture) != nil || fixture.Version != 1 || fixture.Capability != DuckDBCheckpointCapability {
		t.Fatal("missing checkpoint contract")
	}
	preview, err := ParseCommand(fixture.Preview)
	if err != nil || !preview.ValidDuckDBCheckpoint() || preview.Type != DuckDBCheckpointPreview {
		t.Fatal("invalid preview")
	}
	apply, err := ParseCommand(fixture.Apply)
	if err != nil || !apply.ValidDuckDBCheckpoint() || apply.Type != DuckDBCheckpointApply {
		t.Fatal("invalid apply")
	}
	assess, err := ParseCommand(fixture.Assess)
	if err != nil || len(assess.Operations) != 1 || assess.Operations[0].Type != DuckDBCheckpointApply || assess.Operations[0].DuckDBCheckpointReview != apply.DuckDBCheckpointReview {
		t.Fatal("invalid assessment")
	}
	for _, wire := range []json.RawMessage{fixture.Review, fixture.Receipt, fixture.Grant} {
		var reply Response
		if json.Unmarshal(wire, &reply) != nil {
			t.Fatal("invalid checkpoint response")
		}
		roundtrip, err := json.Marshal(reply)
		var want, got map[string]any
		if err != nil || json.Unmarshal(wire, &want) != nil || json.Unmarshal(roundtrip, &got) != nil || !reflect.DeepEqual(got, want) {
			t.Fatal("checkpoint response changed", err)
		}
		if reply.DuckDBCheckpoint != nil {
			if reply.DuckDBCheckpoint.ReviewID != apply.DuckDBCheckpointReview {
				t.Fatal("observation review changed")
			}
			invalid := int64(1)
			reply.DuckDBCheckpoint.AfterWALBytes = &invalid
			if _, err := json.Marshal(reply); err == nil {
				t.Fatal("unobserved WAL removal reported as success")
			}
		} else if reply.Assessment == nil || reply.Assessment.Authorization != apply.Authorization {
			t.Fatal("assessment grant changed")
		}
	}
	for _, input := range []json.RawMessage{fixture.Preview, fixture.Assess, fixture.Apply} {
		for _, key := range []string{"sql", "path", "connection", "table", "stream", "resultValues", "export"} {
			raw := append([]byte(`{"`+key+`":"extra",`), input[1:]...)
			if _, err := ParseCommand(raw); err == nil {
				t.Fatal("checkpoint accepted extra field", key)
			}
		}
	}
	for _, invalid := range [][]byte{
		bytes.Replace(fixture.Apply, []byte(apply.Authorization), []byte("short"), 1),
		bytes.Replace(fixture.Apply, []byte(apply.DuckDBCheckpointReview), []byte("wrong"), 1),
		bytes.Replace(fixture.Assess, []byte(DuckDBCheckpointApply), []byte("execute"), 1),
		bytes.Replace(fixture.Assess, []byte(`"duckdbCheckpointReview"`), []byte(`"sql":"CHECKPOINT","duckdbCheckpointReview"`), 1),
		bytes.Replace(fixture.Assess, []byte(`"duckdbCheckpointReview"`), []byte(`"duckdbCheckpointReview":null,"duckdbCheckpointReview"`), 1),
	} {
		if _, err := ParseCommand(invalid); err == nil {
			t.Fatal("invalid checkpoint frame admitted")
		}
	}
}
