package protocol

import (
	"encoding/json"
	"math"
	"os"
	"reflect"
	"testing"
)

func TestDuckDBLocalMonitorContract(t *testing.T) {
	body, err := os.ReadFile("../../../protocol/fixtures/duckdb-local-monitor-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Capability string
		Command    json.RawMessage
		Result     json.RawMessage
	}
	if err := json.Unmarshal(body, &fixture); err != nil || fixture.Capability != DuckDBLocalMonitorCapability {
		t.Fatal("invalid fixture", err)
	}
	command, err := ParseCommand(fixture.Command)
	if err != nil || command.Type != "monitor.snapshot" {
		t.Fatal("invalid monitor command", err)
	}
	var response Response
	if err := json.Unmarshal(fixture.Result, &response); err != nil || response.Monitor == nil || !response.Monitor.Valid() ||
		response.Monitor.DuckDB.FileBytes != 9007199254740993 {
		t.Fatal("invalid monitor fixture", err)
	}
	encoded, err := json.Marshal(response)
	var expected, actual map[string]json.RawMessage
	if err != nil || json.Unmarshal(fixture.Result, &expected) != nil || json.Unmarshal(encoded, &actual) != nil || len(expected) != len(actual) {
		t.Fatal("wire response drifted", err)
	}
	var roundTrip Response
	if json.Unmarshal(encoded, &roundTrip) != nil || !reflect.DeepEqual(roundTrip, response) {
		t.Fatal("round-trip changed the exact observation")
	}
	for _, mutate := range []func(*SessionMonitorSnapshot){
		func(s *SessionMonitorSnapshot) { s.Engine = "postgresql" },
		func(s *SessionMonitorSnapshot) { s.DuckDB = nil },
		func(s *SessionMonitorSnapshot) { s.SessionsComplete = true },
		func(s *SessionMonitorSnapshot) { s.WaitsComplete = true },
		func(s *SessionMonitorSnapshot) { s.Sessions = []MonitoredSession{{ID: "1"}} },
		func(s *SessionMonitorSnapshot) {
			s.Waits = []MonitorWait{{WaitingID: "1", BlockingID: "2", Kind: "lock"}}
		},
		func(s *SessionMonitorSnapshot) { s.Notices = []string{"private context"} },
		func(s *SessionMonitorSnapshot) { s.DuckDB.WALPresent = false },
		func(s *SessionMonitorSnapshot) { s.DuckDB.ReviewedWrites, s.DuckDB.WriterReserved = false, true },
		func(s *SessionMonitorSnapshot) { s.DuckDB.ActiveReads = int64(s.DuckDB.Connections) },
		func(s *SessionMonitorSnapshot) {
			s.DuckDB.MemoryBytes, s.DuckDB.IndexMemoryBytes = math.MaxInt64, math.MaxInt64
		},
		func(s *SessionMonitorSnapshot) { s.DuckDB.FreeBlocks = s.DuckDB.TotalBlocks + 1 },
		func(s *SessionMonitorSnapshot) { s.DuckDB.TemporaryBytes = -1 },
	} {
		snapshot := *response.Monitor
		metrics := *snapshot.DuckDB
		snapshot.DuckDB = &metrics
		mutate(&snapshot)
		if snapshot.Valid() {
			t.Fatal("accepted inconsistent local observation")
		}
	}
}
