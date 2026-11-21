package session

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
)

type duckDBBackupFixture struct {
	readonlyFixture
	backup func(context.Context, string) (bool, error)
}

func (f *duckDBBackupFixture) BackupDuckDBFile(ctx context.Context, path string) (bool, error) {
	return f.backup(ctx, path)
}

func (f *duckDBBackupFixture) AgentFileIdentityVerified() bool { return true }

func newDuckDBBackupFixture(backup func(context.Context, string) (bool, error)) *duckDBBackupFixture {
	return &duckDBBackupFixture{
		readonlyFixture: readonlyFixture{testSession: testSession{closed: make(chan struct{})}},
		backup:          backup,
	}
}

func connectBackupFixture(t *testing.T, physical adapter.Session, engine string, agent bool) (*Manager, protocol.Response) {
	t.Helper()
	manager := New(func(context.Context, protocol.Connection) (adapter.Session, error) {
		return physical, nil
	})
	t.Cleanup(manager.Close)
	c := protocol.Connection{Engine: engine, SSLMode: "disable"}
	if engine == "duckdb" {
		c.DuckDB = &protocol.DuckDBSettings{Path: "/synthetic/original.duckdb"}
		if agent {
			c.DuckDBFileIdentity = &protocol.DuckDBAgentFileIdentity{Device: "9", Inode: "5"}
			c.Policy = &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: true}
		}
	} else {
		c.Host, c.Database, c.User, c.Port = "127.0.0.1", "fixture", "fixture", 5432
	}
	submit(t, manager, protocol.Command{Type: "connect", RequestID: "connect", Connection: &c})
	connected := receive(t, manager)
	if connected.Type != "connect.result" || connected.TransactionStatus != "idle" || connected.Engine != engine {
		t.Fatalf("backup fixture connection was refused: %s %s", connected.Category, connected.Message)
	}
	return manager, connected
}

func fileBackupCommand(sessionID string) protocol.Command {
	return protocol.Command{Type: "duckdb.backup", RequestID: "backup", QueryID: "work", SessionID: sessionID,
		DuckDBBackup: &protocol.DuckDBBackupRequest{Path: "/synthetic/selected backup.duckdb"}}
}

func testBackupStarted(t *testing.T, manager *Manager, command protocol.Command) {
	t.Helper()
	submit(t, manager, command)
	started := receive(t, manager)
	if started.Type != "query.started" || started.RequestID != command.RequestID ||
		started.SessionID != command.SessionID || started.QueryID != command.QueryID {
		t.Fatalf("invalid correlated backup start: %#v", started)
	}
}

func TestDuckDBManagerPhysicalBackupPublicationReceipts(t *testing.T) {
	for _, test := range []struct {
		name, kind, category string
		unknown              bool
		err                  error
	}{
		{name: "published", kind: "duckdb.backup.result"},
		{name: "known refusal", kind: "error", category: "file", err: errors.New("private source or path")},
		{name: "uncertain publication wins a late cancellation", kind: "error", category: "file", unknown: true, err: context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			entered := make(chan string, 1)
			physical := newDuckDBBackupFixture(func(_ context.Context, path string) (bool, error) {
				entered <- path
				return test.unknown, test.err
			})
			manager, connected := connectBackupFixture(t, physical, "duckdb", false)
			if !slices.Contains(connected.Capabilities, protocol.DuckDBPhysicalBackupCapability) {
				t.Fatal("ordinary native backup owner did not negotiate its capability")
			}
			command := fileBackupCommand(connected.SessionID)
			testBackupStarted(t, manager, command)
			reply := receive(t, manager)
			if got := <-entered; got != command.DuckDBBackup.Path {
				t.Fatal("owner did not receive the exact selected destination")
			}
			if reply.Type != test.kind || reply.Category != test.category || reply.OutcomeUnknown != test.unknown ||
				reply.RequestID != command.RequestID || reply.SessionID != command.SessionID || reply.QueryID != command.QueryID ||
				!reply.Connected || reply.TransactionStatus != "idle" || reply.SQLCompleted || reply.SQLNotExecuted ||
				reply.Message == "private source or path" || physical.executions.Load() != 0 {
				t.Fatalf("backup was treated as SQL, leaked a driver error, or lost its outcome: %#v", reply)
			}
		})
	}
}

func TestDuckDBManagerScopesPhysicalBackupToOrdinaryOwners(t *testing.T) {
	for _, test := range []struct {
		name, engine  string
		agent, native bool
	}{
		{name: "agent file owner", engine: "duckdb", agent: true, native: true},
		{name: "missing native implementation", engine: "duckdb"},
		{name: "different engine", engine: "postgresql", native: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			native := newDuckDBBackupFixture(func(context.Context, string) (bool, error) {
				return true, nil
			})
			var physical adapter.Session = native
			if !test.native {
				physical = &native.readonlyFixture
			}
			manager, connected := connectBackupFixture(t, physical, test.engine, test.agent)
			if slices.Contains(connected.Capabilities, protocol.DuckDBPhysicalBackupCapability) {
				t.Fatal("unbound owner advertised physical backup")
			}
			submit(t, manager, fileBackupCommand(connected.SessionID))
			if reply := receive(t, manager); reply.Type != "error" || reply.Category != "capability" ||
				reply.OutcomeUnknown || !reply.Connected {
				t.Fatalf("unsupported owner reached backup: %#v", reply)
			}
		})
	}
}

func TestDuckDBManagerPhysicalBackupCancelKeepsOriginalOwner(t *testing.T) {
	ctxObserved := make(chan context.Context, 1)
	retire := make(chan struct{})
	physical := newDuckDBBackupFixture(func(ctx context.Context, _ string) (bool, error) {
		ctxObserved <- ctx
		<-ctx.Done()
		<-retire
		return false, ctx.Err()
	})
	manager, connected := connectBackupFixture(t, physical, "duckdb", false)
	release := sync.OnceFunc(func() { close(retire) })
	defer release()
	command := fileBackupCommand(connected.SessionID)
	testBackupStarted(t, manager, command)
	op := <-ctxObserved
	ack := manager.Control(protocol.Command{Type: "cancel", RequestID: "cancel", SessionID: command.SessionID, QueryID: command.QueryID})
	if ack == nil || ack.Type != "cancel.ack" || ack.Status != "accepted" || op.Err() != context.Canceled {
		t.Fatal("priority cancellation did not reach the backup")
	}
	if reply := manager.Control(protocol.Command{Type: "disconnect", RequestID: "disconnect", SessionID: command.SessionID}); reply != nil {
		t.Fatalf("disconnect completed before the physical operation settled: %#v", reply)
	}
	select {
	case <-physical.closed:
		t.Fatal("source closed while the file backup still retained it")
	default:
	}
	release()
	result := receive(t, manager)
	if result.Type != "error" || result.Category != "cancelled" || result.OutcomeUnknown ||
		result.SessionID != command.SessionID || result.QueryID != command.QueryID {
		t.Fatalf("backup cancellation did not settle the original work request: %#v", result)
	}
	reply := receive(t, manager)
	if reply.Type != "disconnect.ack" || reply.RequestID != "disconnect" {
		t.Fatalf("original owner did not close after backup settlement: %#v", reply)
	}
	select {
	case <-physical.closed:
	default:
		t.Fatal("disconnect was acknowledged before physically closing the owner")
	}
}
