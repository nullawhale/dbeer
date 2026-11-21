package session

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
)

type duckDBLogicalFixture struct {
	readonlyFixture
	publish func(context.Context, string) (bool, error)
}

func (f *duckDBLogicalFixture) BackupDuckDBLogical(ctx context.Context, path string) (bool, error) {
	return f.publish(ctx, path)
}

func (f *duckDBLogicalFixture) AgentFileIdentityVerified() bool { return true }

func TestDuckDBLogicalBackupManagerRoutesExactTerminal(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-logical-backup-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Command json.RawMessage
		Success map[string]any
		Unknown map[string]any
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		unknown bool
		giveErr error
		want    map[string]any
	}{
		{"verified directory", false, nil, fixture.Success},
		{"uncertain publication", true, context.Canceled, fixture.Unknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			entered := make(chan string, 1)
			physical := &duckDBLogicalFixture{readonlyFixture: readonlyFixture{testSession: testSession{closed: make(chan struct{})}},
				publish: func(_ context.Context, path string) (bool, error) {
					entered <- path
					return test.unknown, test.giveErr
				}}
			manager, connected := connectBackupFixture(t, physical, "duckdb", false)
			if !slices.Contains(connected.Capabilities, protocol.DuckDBLogicalBackupCapability) ||
				slices.Contains(connected.Capabilities, protocol.DuckDBPhysicalBackupCapability) {
				t.Fatal("logical and physical operations were not independently negotiated")
			}
			command, err := protocol.ParseCommand(fixture.Command)
			if err != nil {
				t.Fatal(err)
			}
			command.SessionID = connected.SessionID
			testBackupStarted(t, manager, command)
			terminal := receive(t, manager)
			if got := <-entered; got != command.DuckDBLogicalBackup.Path || physical.executions.Load() != 0 {
				t.Fatal("logical backup was not bound to its typed exact destination")
			}
			test.want["sessionId"] = command.SessionID
			body, err := json.Marshal(terminal)
			var wire map[string]any
			if err != nil || json.Unmarshal(body, &wire) != nil || !reflect.DeepEqual(wire, test.want) {
				t.Fatalf("logical backup terminal lost connection or publication proof: %s", body)
			}
		})
	}
}

func TestDuckDBLogicalBackupManagerRefusesOtherOwners(t *testing.T) {
	for _, test := range []struct {
		name, engine  string
		agent, native bool
	}{
		{name: "agent", engine: "duckdb", agent: true, native: true},
		{name: "other engine", engine: "postgresql", native: true},
		{name: "old physical adapter", engine: "duckdb"},
	} {
		t.Run(test.name, func(t *testing.T) {
			entered := make(chan struct{}, 1)
			var physical adapter.Session = &duckDBLogicalFixture{readonlyFixture: readonlyFixture{testSession: testSession{closed: make(chan struct{})}},
				publish: func(context.Context, string) (bool, error) { entered <- struct{}{}; return true, nil }}
			if !test.native {
				physical = newDuckDBBackupFixture(func(context.Context, string) (bool, error) { entered <- struct{}{}; return true, nil })
			}
			manager, connected := connectBackupFixture(t, physical, test.engine, test.agent)
			if slices.Contains(connected.Capabilities, protocol.DuckDBLogicalBackupCapability) {
				t.Fatal("unsupported owner advertised logical backup")
			}
			submit(t, manager, protocol.Command{Type: "duckdb.logicalBackup", RequestID: "logical", SessionID: connected.SessionID, QueryID: "query",
				DuckDBLogicalBackup: &protocol.DuckDBBackupRequest{Path: "/synthetic/logical backup"}})
			if out := receive(t, manager); out.Type != "error" || out.Category != "capability" || out.OutcomeUnknown || out.SQLCompleted || out.SQLNotExecuted {
				t.Fatalf("unsupported owner reached logical backup: %#v", out)
			}
			select {
			case <-entered:
				t.Fatal("unsupported native backup implemented the command")
			default:
			}
		})
	}
}
