//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func tuningTrialFixture(t *testing.T, s *Session, which string) protocol.Command {
	t.Helper()
	inspect := tuningEstimateFixture(t, s, "estimate", which)
	reply := inspectTuningFixture(t, s, inspect)
	if reply.TuningInspection == nil || reply.TuningInspection.DuckDBART == nil {
		t.Fatal("missing advice")
	}
	advice := reply.TuningInspection.DuckDBART
	r := protocol.TuningValidationRequest{Version: 1, Original: inspect.Source, Variant: inspect.Source, MetadataFingerprint: reply.TuningInspection.MetadataFingerprint,
		Target: inspect.Target, Comparison: "multiset", MaxRows: 1000, MaxBytes: 1 << 20, TimeoutMS: 30000,
		DuckDBTrial: &protocol.DuckDBTuningTrial{Column: advice.Column, EstimatedRows: advice.EstimatedRows, EstimateQueryID: inspect.EstimateQueryID}}
	return protocol.Command{Type: "tuning.validate", SessionID: "owner", QueryID: "trial", RequestID: "trial", Authorization: "confirmed", TuningValidation: &r}
}

func TestDuckDBTuningTrialExactCopyAndManagedCounterpart(t *testing.T) {
	fixture := []string{tuningFixtureDDL, strings.Replace(tuningFixtureData, "20000", "800", 1), "CREATE INDEX by_shard ON sample(shard,active)"}
	path := schemaFixture(t, fixture...)
	s := open(t, path)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	command := tuningTrialFixture(t, s, "lookup_key=515")
	if !s.AdmitDuckDBTuningTrial(*command.TuningValidation) {
		t.Fatal("trial refused")
	}
	reply := s.RunDuckDBTuningTrial(t.Context(), command)
	result := reply.TuningValidation
	if result == nil || !result.Valid() || result.OriginalRows != 1 || result.DuckDBTrial == nil || result.DuckDBTrial.DraftDigest == "" {
		t.Fatal("missing successful copy trial", reply.Type, reply.Message, result)
	}
	if s.RunDuckDBTuningTrial(t.Context(), command).Type != "error" {
		t.Fatal("replayed trial")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("source file changed")
	}
	actor, peer, _ := artIndexFixture(t)
	for _, sql := range fixture {
		artFixtureSQL(t, peer, sql)
	}
	contents := func() string {
		b, err := (duckDBARTIndexOwner{actor}).StructureLoad(t.Context(), tableedit.Target{Schema: "main", Table: "sample"})
		if err != nil || b.DuckDBARTContentDigest == "" {
			t.Fatal("missing managed counterpart", err)
		}
		return b.DuckDBARTContentDigest
	}
	original := contents()
	if original != result.DuckDBTrial.DraftDigest {
		t.Fatal("same rows, columns, keys and indexes failed to match across owners")
	}
	artFixtureSQL(t, peer, "UPDATE sample SET label=NULL WHERE id=2")
	if original == contents() {
		t.Fatal("unprojected row change was ignored")
	}
	artFixtureSQL(t, peer, "UPDATE sample SET label='entry-2' WHERE id=2")
	if original != contents() {
		t.Fatal("sort order affected digest")
	}
	artFixtureSQL(t, peer, "DROP INDEX by_shard")
	if original == contents() {
		t.Fatal("changed index inventory was ignored")
	}
}

func TestDuckDBTuningTrialRequiresFreshMatchedRecommendation(t *testing.T) {
	path := schemaFixture(t, tuningFixtureDDL, tuningFixtureData)
	s := open(t, path)
	c := tuningTrialFixture(t, s, "label='entry-103'")
	for i, mutate := range []func(*protocol.TuningValidationRequest){
		func(r *protocol.TuningValidationRequest) { r.DuckDBTrial.Column = "lower(label)" },
		func(r *protocol.TuningValidationRequest) { r.DuckDBTrial.Column = "id" },
		func(r *protocol.TuningValidationRequest) { r.DuckDBTrial.EstimateQueryID = "other" },
		func(r *protocol.TuningValidationRequest) { r.DuckDBTrial.EstimatedRows = "2" },
		func(r *protocol.TuningValidationRequest) { r.Target.Table = "other" },
		func(r *protocol.TuningValidationRequest) { r.MetadataFingerprint = tableedit.Fingerprint("other") },
		func(r *protocol.TuningValidationRequest) { r.Variant.SQL += ";CREATE INDEX unwanted ON sample(label)" },
		func(r *protocol.TuningValidationRequest) { r.MaxRows++ },
		func(r *protocol.TuningValidationRequest) {
			r.Original.SQL = strings.Replace(r.Original.SQL, "103", "104", 1)
			r.Variant = r.Original
		},
	} {
		r := *c.TuningValidation
		advice := *r.DuckDBTrial
		r.DuckDBTrial = &advice
		mutate(&r)
		if s.AdmitDuckDBTuningTrial(r) {
			t.Fatal("mutated observation admitted", i)
		}
	}
	unreviewed := c
	unreviewed.Authorization = ""
	if s.RunDuckDBTuningTrial(t.Context(), unreviewed).Type != "error" {
		t.Fatal("missing confirmation")
	}
	large := s.RunDuckDBTuningTrial(t.Context(), c)
	if large.TuningValidation == nil || !large.TuningValidation.Valid() || large.TuningValidation.DuckDBTrial.DraftDigest != "" {
		t.Fatal("oversized table did not produce bounded observations only", large.Message)
	}
	c = tuningTrialFixture(t, s, "lookup_key=515")
	s.tuningEstimate.metadata.scanCount = 0
	if s.RunDuckDBTuningTrial(t.Context(), c).Type != "error" {
		t.Fatal("stale optimizer setting admitted")
	}
	c = tuningTrialFixture(t, s, "amount=103.125000000")
	_ = tuningEstimateFixture(t, s, "new", "lookup_key=515")
	if s.AdmitDuckDBTuningTrial(*c.TuningValidation) {
		t.Fatal("superseded estimate")
	}
}
