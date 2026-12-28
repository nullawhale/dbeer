//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func boundEnumRequest(t *testing.T) (protocol.Command, []*string) {
	t.Helper()
	var fixture struct {
		Execute json.RawMessage
		Labels  []*string
	}
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-bound-enum-v1.json")
	if err != nil || json.Unmarshal(data, &fixture) != nil || len(fixture.Labels) != 5 {
		t.Fatal("invalid bound enum fixture")
	}
	command, err := protocol.ParseCommand(fixture.Execute)
	if err != nil {
		t.Fatal(err)
	}
	command.Authorization = "reviewed"
	return command, fixture.Labels
}

func TestDuckDBBoundEnumContainersMatchNativeWire(t *testing.T) {
	command, labels := boundEnumRequest(t)
	owner := open(t, fixedFixture(t, rawEnumFixture))
	reply := owner.Execute(t.Context(), command)
	if reply.Type != "query.result" || reply.SessionID != command.SessionID || len(reply.Columns) != 2 ||
		len(reply.NativeValues) != len(labels) || reply.Truncated {
		t.Fatalf("bound enum read did not return the full native result: %s %s", reply.Category, reply.Message)
	}
	encoded, err := json.Marshal(reply.NativeValues)
	var rows [][]protocol.NativeValue
	if err != nil || json.Unmarshal(encoded, &rows) != nil || !reflect.DeepEqual(reply.NativeValues, rows) {
		t.Fatal("nested values changed during native wire round trip")
	}
	var dictionary string
	for i, row := range rows {
		if len(row) != 2 || row[0].TypeIdentity != reply.Columns[0].TypeIdentity ||
			row[1].TypeIdentity != reply.Columns[1].TypeIdentity || len(row[0].Entries) != 2 {
			t.Fatal("bound result lost its column identities")
		}
		fixed, tagged := row[0].Entries[0].Value, row[0].Entries[1].Value
		for _, container := range []protocol.NativeValue{row[0], row[1], fixed, tagged} {
			if !strings.HasPrefix(container.TypeIdentity, "duckdb:enum-tree:") || container.Engine != "duckdb" || container.NativeType == "" {
				t.Fatal("nested container lost its declared dictionaries")
			}
		}
		if fixed.Kind != "tuple" || len(fixed.Items) != 2 || tagged.Kind != "object" || len(tagged.Entries) != 1 ||
			tagged.Entries[0].Key.Value == nil || *tagged.Entries[0].Key.Value != "mark" {
			t.Fatal("fixed array or selected UNION tag changed")
		}
		if i == 0 {
			dictionary = fixed.Items[0].TypeIdentity
			if !strings.HasPrefix(dictionary, "duckdb:enum:") || row[1].Kind != "null" {
				t.Fatal("SQL NULL lost its dictionary evidence")
			}
		}
		check := func(cell protocol.NativeValue, expected *string) {
			t.Helper()
			if cell.NativeType != "ENUM" || cell.TypeIdentity != dictionary ||
				!reflect.DeepEqual(cell.Value, expected) || (expected == nil && cell.Kind != "null") || (expected != nil && cell.Kind != "native") {
				t.Fatalf("label or dictionary changed in row %d", i)
			}
		}
		check(fixed.Items[0], labels[i])
		check(fixed.Items[1], nil)
		check(tagged.Entries[0].Value, labels[i])
		if labels[i] != nil {
			if row[1].Kind != "map" || len(row[1].Entries) != 1 || len(row[1].Entries[0].Value.Items) != 2 {
				t.Fatal("nested MAP and LIST shape changed")
			}
			entry := row[1].Entries[0]
			check(entry.Key, labels[i])
			check(entry.Value.Items[0], labels[i])
			check(entry.Value.Items[1], nil)
		}
	}
	for _, field := range []string{"native", "authorization"} {
		other := command
		if field == "native" {
			other.ResultValues = ""
		} else {
			other.Authorization = ""
		}
		if rejected := owner.Execute(t.Context(), other); rejected.Type != "error" || !rejected.SQLNotExecuted || !rejected.Connected {
			t.Fatal("bound read bypassed admission")
		}
	}
}

type cancelBoundSink struct {
	cancel context.CancelFunc
	event  string
	events []string
}

func (s *cancelBoundSink) record(event string) error {
	s.events = append(s.events, event)
	if s.event == event {
		s.cancel()
	}
	return nil
}
func (s *cancelBoundSink) Begin(int, []protocol.Column) error          { return s.record("begin") }
func (s *cancelBoundSink) NativeRow(int, []protocol.NativeValue) error { return s.record("native") }
func (s *cancelBoundSink) Row(int, []*string) error                    { return s.record("row") }
func (s *cancelBoundSink) Flush(int) error                             { return s.record("flush") }
func (s *cancelBoundSink) End(int, protocol.ResultSet) error           { return s.record("end") }

func TestDuckDBBoundEnumCancellationStopsDeliveryAndReleasesOriginalOwner(t *testing.T) {
	command, _ := boundEnumRequest(t)
	command.SQL = "SELECT [label, NULL] FROM items WHERE id = :minimum"
	owner := open(t, fixedFixture(t, rawEnumFixture))
	events := []string{"begin", "native", "row", "flush"}
	for i, event := range events {
		t.Run(event, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sink := &cancelBoundSink{event: event, cancel: cancel}
			reply := owner.ExecuteWithSink(ctx, command, sink)
			if reply.Type != "error" || reply.Category != "cancelled" || reply.SQLCompleted || reply.SQLNotExecuted ||
				!reply.Connected || !slices.Equal(sink.events, events[:i+1]) {
				t.Fatalf("cancelled stream crossed the delivery boundary: %s %v", reply.Category, sink.events)
			}
			next := owner.Execute(t.Context(), command)
			if next.Type != "query.result" || next.RowCount != 1 || next.TransactionStatus != "idle" || next.SessionID != command.SessionID {
				t.Fatal("interruption poisoned the original owner")
			}
		})
	}
}

func TestDuckDBBoundNativeUnsupportedShapeFailsBeforeDispatch(t *testing.T) {
	command, _ := boundEnumRequest(t)
	owner := open(t, fixedFixture(t, rawEnumFixture))
	for _, test := range []struct{ sql, reason string }{
		{"SELECT [:minimum::VARIANT] AS sensitive_alias", "VARIANT"},
		{"SELECT label,label,label,label,label AS sensitive_alias FROM items WHERE id=:minimum", "4 ENUM"},
	} {
		command.SQL = test.sql
		r := owner.Execute(t.Context(), command)
		if r.Category != "result" || !r.SQLNotExecuted || !r.Connected || !strings.Contains(r.Message, test.reason) ||
			strings.Contains(r.Message, "sensitive_alias") || len(r.Columns) != 0 || len(r.NativeValues) != 0 {
			t.Fatalf("unsupported native metadata did not fail safely for %s: %s %s", test.reason, r.Category, r.Message)
		}
	}
}
