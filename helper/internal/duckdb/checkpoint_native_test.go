//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/session"
)

func checkpointFixture(t *testing.T) (*Session, protocol.Connection) {
	t.Helper()
	settings := connection(createFixture(t, "checkpoint"))
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	physical, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(physical.Close)
	return physical.(*Session), settings
}

func checkpointCommand(review string) protocol.Command {
	c := protocol.Command{Type: protocol.DuckDBCheckpointPreview, RequestID: "request", SessionID: "owner", QueryID: "preview"}
	if review != "" {
		c.Type = protocol.DuckDBCheckpointApply
		c.QueryID = "apply"
		c.DuckDBCheckpointReview = review
		c.Authorization = strings.Repeat("a", 64)
	}
	return c
}

func TestDuckDBCheckpointOriginalManagedFile(t *testing.T) {
	s, _ := checkpointFixture(t)
	if r := s.DuckDBCheckpoint(t.Context(), checkpointCommand("")); r.Type != "error" || !r.SQLNotExecuted {
		t.Fatal("missing WAL gained a preview")
	}
	managedFixtureSQL(t, s.conn, "CREATE TABLE cp AS SELECT i FROM range(1000) t(i)")
	preview := s.DuckDBCheckpoint(t.Context(), checkpointCommand(""))
	if preview.DuckDBCheckpoint == nil || !preview.DuckDBCheckpoint.Valid(preview.Type) {
		t.Fatal("preview unavailable", preview.Message)
	}
	c := checkpointCommand(preview.DuckDBCheckpoint.ReviewID)
	receipt := s.DuckDBCheckpoint(t.Context(), c)
	if receipt.DuckDBCheckpoint == nil || !receipt.DuckDBCheckpoint.Valid(receipt.Type) {
		t.Fatal("checkpoint unavailable", receipt.Message)
	}
	if replay := s.DuckDBCheckpoint(t.Context(), c); replay.Type != "error" || !replay.SQLNotExecuted {
		t.Fatal("checkpoint replayed")
	}
}

func TestDuckDBCheckpointRefusesStaleBusyAndUnconfirmedOwners(t *testing.T) {
	for _, test := range []string{"busy", "write", "main", "wal", "sidecar", "cancelled", "no grant", "superseded", "unbound SQL", "lost acknowledgement"} {
		t.Run(test, func(t *testing.T) {
			s, settings := checkpointFixture(t)
			managedFixtureSQL(t, s.conn, "CREATE TABLE cp AS SELECT i FROM range(1000) t(i)")
			preview := s.DuckDBCheckpoint(t.Context(), checkpointCommand(""))
			if preview.DuckDBCheckpoint == nil {
				t.Fatal("preview unavailable", preview.Message)
			}
			command := checkpointCommand(preview.DuckDBCheckpoint.ReviewID)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch test {
			case "busy":
				second, err := Open(t.Context(), settings)
				if err != nil {
					t.Fatal(err)
				}
				defer second.Close()
			case "write":
				managedFixtureSQL(t, s.conn, "INSERT INTO cp VALUES(1001)")
			case "main", "wal":
				path := s.resolved
				if test == "wal" {
					path += backupWAL
				}
				if err := os.Rename(path, path+".original"); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := os.Rename(path+".original", path); err != nil {
						t.Error(err)
					}
				}()
				if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
					t.Fatal(err)
				}
			case "sidecar":
				path := s.resolved + backupCheckpoint
				if err := os.WriteFile(path, []byte("occupied"), 0600); err != nil {
					t.Fatal(err)
				}
				defer os.Remove(path)
			case "cancelled":
				cancel()
			case "no grant":
				command.Authorization = ""
			case "superseded":
				next := s.DuckDBCheckpoint(t.Context(), checkpointCommand(""))
				if next.DuckDBCheckpoint == nil || next.DuckDBCheckpoint.ReviewID == command.DuckDBCheckpointReview {
					t.Fatal("second preview reused the review ID")
				}
			case "unbound SQL":
				command.SQL = "CHECKPOINT"
			}
			main, wal, err := s.transferRevision()
			if err != nil && test != "main" {
				t.Fatal(err)
			}
			dispatched := false
			result := s.checkpoint(ctx, command, func() bool { dispatched = true; return true })
			if test == "lost acknowledgement" {
				if !dispatched || !result.OutcomeUnknown || result.SQLNotExecuted || result.Connected || s.conn.Ptr != nil {
					t.Fatal("missing acknowledgement remained actionable")
				}
				reader := open(t, s.resolved)
				if r := mustRead(t, reader, "SELECT count(*) FROM cp"); len(r.Rows) != 1 || *r.Rows[0][0] != "1000" {
					t.Fatal("acknowledgement loss hid the actual checkpoint")
				}
			} else {
				if dispatched || result.Type != "error" || result.OutcomeUnknown || !result.SQLNotExecuted {
					t.Fatal("unreviewed or stale operation dispatched")
				}
				m, w, err := s.transferRevision()
				if test != "main" && (err != nil || m != main || w != wal) {
					t.Fatal("rejected operation changed the database")
				}
			}
			if s.HasDuckDBCheckpointReview(command.DuckDBCheckpointReview) {
				t.Fatal("consumed checkpoint remained actionable")
			}
		})
	}
}

func TestDuckDBCheckpointOwnerGrantsBindTheExactReview(t *testing.T) {
	s, settings := checkpointFixture(t)
	managedFixtureSQL(t, s.conn, "CREATE TABLE cp AS SELECT i FROM range(5) t(i)")
	manager := session.New(func(context.Context, protocol.Connection) (adapter.Session, error) { return s, nil })
	defer manager.Close()
	receive := func() protocol.Response {
		t.Helper()
		select {
		case r := <-manager.Responses():
			return r
		case <-time.After(5 * time.Second):
			t.Fatal("checkpoint manager timeout")
			return protocol.Response{}
		}
	}
	manager.Submit(protocol.Command{Type: "connect", RequestID: "connect", Connection: &settings})
	connected := receive()
	if connected.Type != "connect.result" || !slices.Contains(connected.Capabilities, protocol.DuckDBCheckpointCapability) {
		t.Fatal("managed profile missing checkpoint support")
	}
	cmd := checkpointCommand("")
	cmd.SessionID = connected.SessionID
	manager.Submit(cmd)
	start, preview := receive(), receive()
	if start.Type != "query.started" || preview.DuckDBCheckpoint == nil {
		t.Fatal("manager preview unavailable", preview.Message)
	}
	id := preview.DuckDBCheckpoint.ReviewID
	review := func(token string) protocol.Response {
		manager.Submit(protocol.Command{Type: "operation.assess", SessionID: connected.SessionID, RequestID: "assess", QueryID: "review",
			Operations: []protocol.OperationRequest{{Type: protocol.DuckDBCheckpointApply, DuckDBCheckpointReview: token}}})
		return receive()
	}
	if stale := review(strings.Repeat("0", 64)); stale.Type != "error" || stale.Assessment != nil {
		t.Fatal("unbound preview granted")
	}
	grant := review(id)
	if grant.Assessment == nil || grant.Assessment.Decision != "confirm" || grant.Assessment.Operations[0].Kind != "write" || grant.Assessment.Authorization == "" {
		t.Fatal("checkpoint did not require explicit confirmation")
	}
	cmd = checkpointCommand(id)
	cmd.SessionID = connected.SessionID
	manager.Submit(cmd)
	if denied := receive(); denied.Type != "error" || !denied.SQLNotExecuted {
		t.Fatal("wrong grant admitted")
	}
	grant = review(id)
	if grant.Assessment == nil {
		t.Fatal("new assessment unavailable")
	}
	cmd.RequestID, cmd.QueryID, cmd.Authorization = "apply", "approved", grant.Assessment.Authorization
	manager.Submit(cmd)
	start, receipt := receive(), receive()
	if start.Type != "query.started" || receipt.DuckDBCheckpoint == nil || !receipt.DuckDBCheckpoint.Valid(receipt.Type) || receipt.DuckDBCheckpoint.ReviewID != id {
		t.Fatal("missing bound checkpoint result", receipt.Message)
	}
	cmd.RequestID, cmd.QueryID = "again", "again"
	manager.Submit(cmd)
	if replay := receive(); replay.Type != "error" || !replay.SQLNotExecuted {
		t.Fatal("authorization replayed")
	}
	if replay := review(id); replay.Type != "error" || replay.Assessment != nil {
		t.Fatal("consumed checkpoint granted again")
	}
}

func TestDuckDBCheckpointWithheldFromReadOnlyAndStructure(t *testing.T) {
	path := createFixture(t, "before")
	reader := open(t, path)
	if reader.SupportsDuckDBCheckpoint() || reader.DuckDBCheckpoint(t.Context(), checkpointCommand("")).Type != "error" {
		t.Fatal("read-only owner gained a checkpoint")
	}
	reader.Close()
	settings := connection(path)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	settings.SessionPurpose = "structure"
	owner, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if owner.(*Session).SupportsDuckDBCheckpoint() {
		t.Fatal("dedicated structure owner gained a checkpoint")
	}
}
