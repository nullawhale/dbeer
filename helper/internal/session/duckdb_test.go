package session

import (
	"context"
	"slices"
	"testing"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
)

func TestDuckDBManagerRequiresEffectiveReadOnly(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy *protocol.ExecutionPolicy
	}{
		{"omitted", nil},
		{"false", &protocol.ExecutionPolicy{Environment: "production"}},
		{"true", &protocol.ExecutionPolicy{Environment: "development", ReadOnly: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			con := protocol.Connection{Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: "/synthetic/data.duckdb"}, Policy: tc.policy}
			physical := &readonlyFixture{testSession: testSession{closed: make(chan struct{})}}
			opened := make(chan protocol.Connection, 1)
			manager := New(func(_ context.Context, c protocol.Connection) (adapter.Session, error) {
				opened <- c
				return physical, nil
			})
			defer manager.Close()
			submit(t, manager, protocol.Command{Type: "connect", RequestID: "connect", Connection: &con})
			connected := receive(t, manager)
			want := []string{"execute", "cancel", "quoteIdentifiers", "executionPolicy", "operationAssessment", protocol.NativeResultValuesCapability, "serverReadOnly", protocol.DuckDBReadOnlyCapability}
			if connected.Type != "connect.result" || connected.Engine != "duckdb" || connected.OperationSupport != nil ||
				!slices.Equal(connected.Capabilities, want) || !physical.enabled.Load() {
				t.Fatal("DuckDB advertised unsupported capabilities or failed to enforce native readonly")
			}
			environment := "unspecified"
			if tc.policy != nil {
				environment = tc.policy.Environment
			}
			wantPolicy := protocol.ExecutionPolicy{Environment: environment, ReadOnly: true}
			if c := <-opened; c.Policy == nil || *c.Policy != wantPolicy {
				t.Fatal("DuckDB opener did not receive the effective policy")
			}
			assess := func(id string, ops ...protocol.OperationRequest) protocol.Response {
				t.Helper()
				submit(t, manager, protocol.Command{Type: "operation.assess", RequestID: id, QueryID: id, SessionID: connected.SessionID, Operations: ops})
				return receive(t, manager)
			}
			const query = "WITH r AS (SELECT 1 AS n) SELECT n FROM r"
			read := protocol.OperationRequest{Type: "execute", SQL: query}
			if verdict := assess("read", read).Assessment; verdict == nil || verdict.Policy != wantPolicy || verdict.Decision != "allow" {
				t.Fatal("ordinary DuckDB read was not assessed with the effective policy")
			}
			if reply := assess("batch", read, read); reply.Type != "error" || reply.Category != "capability" {
				t.Fatal("DuckDB accepted a multi-operation SQL script")
			}
			if verdict := assess("multiple", protocol.OperationRequest{Type: "execute", SQL: "SELECT 1; SELECT 2"}).Assessment; verdict == nil || verdict.Decision != "deny" || verdict.Authorization != "" {
				t.Fatal("DuckDB allowed approval for multiple statements")
			}
			for _, test := range []struct {
				cmd      protocol.Command
				category string
			}{
				{protocol.Command{Type: "execute", SQL: "DELETE FROM demo"}, "policy"},
				{protocol.Command{Type: "execute", SQL: "SELECT 1; SELECT 2"}, "policy"},
				{protocol.Command{Type: "execute", SQL: "SELECT * FROM '/synthetic/input.parquet'"}, "policy"},
				{protocol.Command{Type: "execute", SQL: "BEGIN"}, "policy"},
				{protocol.Command{Type: "execute", SQL: "SELECT $x", Parameters: []protocol.QueryParameter{{Name: "x", Type: "integer"}}}, "validation"},
				{protocol.Command{Type: "execute", SQL: "SELECT 1", Export: &protocol.ExportRequest{Path: "/synthetic/export.csv", Format: "csv"}}, "capability"},
				{protocol.Command{Type: "catalog", Catalog: &protocol.CatalogRequest{Kind: "schemas"}}, "capability"},
			} {
				cmd := test.cmd
				cmd.RequestID, cmd.QueryID, cmd.SessionID = "blocked", "blocked", connected.SessionID
				submit(t, manager, cmd)
				reply := receive(t, manager)
				if reply.Type != "error" || reply.Category != test.category || !reply.Connected || cmd.Type == "execute" && !reply.SQLNotExecuted || physical.executions.Load() != 0 {
					t.Fatalf("unsupported request reached the adapter or lost the owner: %s %s", reply.Type, reply.Category)
				}
			}
			startTestQuery(t, manager, connected.SessionID, "allowed", query)
			if receive(t, manager).Type != "query.result" || physical.executions.Load() != 1 {
				t.Fatal("ordinary read did not reach its retained DuckDB owner")
			}
		})
	}
}

func TestDuckDBManagerRefusesUnprovedNativeReadOnly(t *testing.T) {
	physical := &testSession{closed: make(chan struct{})}
	manager := New(func(context.Context, protocol.Connection) (adapter.Session, error) { return physical, nil })
	defer manager.Close()
	connection := &protocol.Connection{Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: "/synthetic/data.duckdb"}}
	submit(t, manager, protocol.Command{Type: "connect", RequestID: "connect", Connection: connection})
	if reply := receive(t, manager); reply.Type != "error" || len(reply.Capabilities) != 0 {
		t.Fatal("DuckDB emitted capabilities without native readonly proof")
	}
}

type duckDBWritableFixture struct{ readonlyFixture }

func (*duckDBWritableFixture) SupportsReviewedChanges() bool { return true }

func (*duckDBWritableFixture) ReviewedChanges(_ context.Context, cmd protocol.Command) protocol.Response {
	return protocol.Response{Type: "query.result", RequestID: cmd.RequestID, TransactionStatus: "idle"}
}

func TestDuckDBWritableProfileDoesNotAuthorizeRawWrites(t *testing.T) {
	physical := &duckDBWritableFixture{readonlyFixture{testSession: testSession{closed: make(chan struct{})}}}
	settings := protocol.Connection{
		Engine: "duckdb", SSLMode: "disable",
		DuckDB: &protocol.DuckDBSettings{Path: "/synthetic/managed.duckdb", ReviewedWrites: true},
		Policy: &protocol.ExecutionPolicy{Environment: "development"},
	}
	manager := New(func(_ context.Context, incoming protocol.Connection) (adapter.Session, error) {
		if incoming.Policy == nil || incoming.Policy.ReadOnly || !incoming.DuckDB.ReviewedWrites {
			t.Error("the managed profile did not pass the requested effective policy")
		}
		return physical, nil
	})
	defer manager.Close()
	submit(t, manager, protocol.Command{Type: "connect", RequestID: "connect", Connection: &settings})
	owner := receive(t, manager)
	if owner.Type != "connect.result" || !slices.Contains(owner.Capabilities, protocol.DuckDBReviewedWriteCapability) ||
		!slices.Contains(owner.Capabilities, "gridEditing") || slices.Contains(owner.Capabilities, "serverReadOnly") ||
		slices.Contains(owner.Capabilities, protocol.DuckDBReadOnlyCapability) ||
		slices.Contains(owner.Capabilities, protocol.DuckDBPhysicalBackupCapability) {
		t.Fatal("writable session capabilities exceed the verified reviewed-write scope")
	}
	const write = "UPDATE sample SET val=2"
	submit(t, manager, protocol.Command{Type: "operation.assess", SessionID: owner.SessionID, RequestID: "assess",
		Operations: []protocol.OperationRequest{{Type: "execute", SQL: write}}})
	if decision := receive(t, manager).Assessment; decision == nil || decision.Decision != "deny" || decision.Authorization != "" {
		t.Fatal("raw SQL on a managed editing profile was authorized to write")
	}
	submit(t, manager, protocol.Command{Type: "execute", SQL: write, RequestID: "raw", QueryID: "raw-query", SessionID: owner.SessionID})
	if r := receive(t, manager); r.Type != "error" || !r.SQLNotExecuted || physical.executions.Load() > 0 {
		t.Fatal("raw SQL write reached a writable physical owner")
	}
	startTestQuery(t, manager, owner.SessionID, "read", "SELECT 1")
	if r := receive(t, manager); r.Type != "query.result" || physical.executions.Load() != 1 {
		t.Fatal("the retained writable owner did not accept a guarded readonly query")
	}
}
