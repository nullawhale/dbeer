//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/session"
)

func localMonitorCommand() protocol.Command {
	return protocol.Command{Type: "monitor.snapshot", RequestID: "collect", SessionID: "owner", QueryID: "snapshot"}
}

func TestDuckDBLocalMonitorResourceScope(t *testing.T) {
	for _, managed := range []bool{false, true} {
		path := createFixture(t, "private-value")
		before := snapshotBytes(t, path)
		settings := connection(path)
		settings.DuckDB.ReviewedWrites = managed
		settings.Policy = &protocol.ExecutionPolicy{ReadOnly: !managed, Environment: "development"}
		connect := func() *Session {
			physical, err := Open(t.Context(), settings)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(physical.Close)
			return physical.(*Session)
		}
		owner, second := connect(), connect()
		if !owner.SupportsDuckDBLocalMonitor() {
			t.Fatal("missing verified owner")
		}
		if managed {
			release, err := second.reserveManagedWriter(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer release()
		}
		mustRead(t, second, "SELECT label FROM sample")
		result := owner.MonitorSnapshot(t.Context(), localMonitorCommand())
		if result.Type != "monitor.result" || result.Monitor == nil || !result.Monitor.Valid() {
			_, rows, err := owner.catalogQuery(t.Context(), duckDBLocalMonitorSQL)
			t.Fatal("snapshot unavailable", result.Message, err, len(rows))
		}
		m := result.Monitor.DuckDB
		if m.Connections != 2 || m.ActiveReads != 0 || m.FileBytes != int64(len(before)) ||
			m.ReviewedWrites != managed || m.WriterReserved != managed || m.ThreadLimit != 2 || m.TotalBlocks == 0 {
			t.Fatal("wrong resource counters", m)
		}
		raw, err := json.Marshal(result.Monitor)
		if err != nil || bytes.Contains(raw, []byte(filepath.Base(path))) || bytes.Contains(raw, []byte("private-value")) ||
			bytes.Contains(raw, []byte("SELECT")) || bytes.Contains(raw, []byte("label")) {
			t.Fatal("snapshot included private context")
		}
		second.Close()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if interrupted := owner.MonitorSnapshot(ctx, localMonitorCommand()); interrupted.Category != "cancelled" || interrupted.Monitor != nil {
			t.Fatal("cancelled poll returned an observation")
		}
		if single := owner.MonitorSnapshot(t.Context(), localMonitorCommand()); single.Monitor == nil || single.Monitor.DuckDB.Connections != 1 {
			t.Fatal("closed connection still counted")
		}
		mustRead(t, owner, "SELECT 1")
		if !bytes.Equal(before, snapshotBytes(t, path)) {
			t.Fatal("monitor changed the database")
		}
	}
}

func TestDuckDBLocalMonitorWALAndReplacement(t *testing.T) {
	path := backupFixture(t, true)
	file, wal := snapshotBytes(t, path), snapshotBytes(t, path+backupWAL)
	owner := open(t, path)
	result := owner.MonitorSnapshot(t.Context(), localMonitorCommand())
	if result.Monitor == nil || !result.Monitor.DuckDB.WALPresent || result.Monitor.DuckDB.WALBytes != int64(len(wal)) ||
		!bytes.Equal(file, snapshotBytes(t, path)) || !bytes.Equal(wal, snapshotBytes(t, path+backupWAL)) {
		t.Fatal("expected original WAL size without checkpointing")
	}
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, file, 0600); err != nil {
		t.Fatal(err)
	}
	if response := owner.MonitorSnapshot(t.Context(), localMonitorCommand()); response.Category != "conflict" || response.Monitor != nil {
		t.Fatal("replacement file was observed")
	}
}

type monitoringSink struct{ begin func() }

func (s monitoringSink) Begin(int, []protocol.Column) error { s.begin(); return nil }
func (s monitoringSink) Row(int, []*string) error           { return nil }
func (s monitoringSink) End(int, protocol.ResultSet) error  { return nil }

func TestDuckDBLocalMonitorOnlyCountsReadsOnItsFile(t *testing.T) {
	path := createFixture(t, "private-value")
	owner, tab := open(t, path), open(t, path)
	other := open(t, createFixture(t, "unrelated"))
	var same, different protocol.Response
	result := tab.ExecuteWithSink(t.Context(), protocol.Command{Type: "execute", SQL: "SELECT * FROM sample"}, monitoringSink{func() {
		same = owner.MonitorSnapshot(t.Context(), localMonitorCommand())
		different = other.MonitorSnapshot(t.Context(), localMonitorCommand())
	}})
	if result.Type != "query.result" || same.Monitor == nil || same.Monitor.DuckDB.ActiveReads != 1 || same.Monitor.DuckDB.Connections != 2 ||
		different.Monitor == nil || different.Monitor.DuckDB.ActiveReads != 0 || different.Monitor.DuckDB.Connections != 1 {
		t.Fatal("local activity must be isolated per file and include a streaming SQL read")
	}
	if idle := owner.MonitorSnapshot(t.Context(), localMonitorCommand()); idle.Monitor == nil || idle.Monitor.DuckDB.ActiveReads != 0 {
		t.Fatal("a completed SQL read remained active")
	}
	if err := os.Symlink(other.resolved, path+backupWAL); err != nil {
		t.Fatal(err)
	}
	if reply := owner.MonitorSnapshot(t.Context(), localMonitorCommand()); reply.Type != "error" || reply.Monitor != nil {
		t.Fatal("followed a WAL symlink")
	}
}

func TestDuckDBLocalMonitorOwnerAdmission(t *testing.T) {
	path := createFixture(t, "private-value")
	manager := session.New(Open)
	defer manager.Close()
	receive := func() protocol.Response {
		t.Helper()
		select {
		case reply := <-manager.Responses():
			return reply
		case <-time.After(5 * time.Second):
			t.Fatal("monitor owner timeout")
			return protocol.Response{}
		}
	}
	settings := connection(path)
	settings.Policy = &protocol.ExecutionPolicy{ReadOnly: true, Environment: "development"}
	manager.Submit(protocol.Command{Type: "connect", RequestID: "ordinary", Connection: &settings})
	owner := receive()
	if owner.Type != "connect.result" || !slices.Contains(owner.Capabilities, protocol.DuckDBLocalMonitorCapability) {
		t.Fatal("missing local capability")
	}
	poll := localMonitorCommand()
	poll.SessionID = owner.SessionID
	manager.Submit(poll)
	if start, end := receive(), receive(); start.Type != "query.started" || end.Type != "monitor.result" || end.Monitor == nil ||
		end.QueryID != poll.QueryID || end.SessionID != owner.SessionID || end.RequestID != poll.RequestID {
		t.Fatal("lost monitoring lifecycle", end.Category)
	}
	settings.SessionPurpose = protocol.DuckDBValueSearchPurpose
	manager.Submit(protocol.Command{Type: "connect", RequestID: "restricted", Connection: &settings})
	restricted := receive()
	if restricted.Type != "connect.result" || slices.Contains(restricted.Capabilities, protocol.DuckDBLocalMonitorCapability) {
		t.Fatal("search owner granted local monitoring")
	}
	poll.RequestID, poll.QueryID, poll.SessionID = "cross", "cross", restricted.SessionID
	manager.Submit(poll)
	if denied := receive(); denied.Type != "error" || denied.Category != "capability" || denied.Monitor != nil {
		t.Fatal("wrong owner admitted")
	}
	poll.RequestID, poll.QueryID, poll.SessionID, poll.SQL = "wrong", "wrong", owner.SessionID, "SELECT 1"
	manager.Submit(poll)
	if denied := receive(); denied.Type != "error" || denied.Monitor != nil {
		t.Fatal("user SQL admitted on monitor route")
	}
}
