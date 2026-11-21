package session

import (
	"context"
	"fmt"
	"testing"
	"time"

	"dbeer/helper/internal/mariadb"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBExplainInsertUsesNormalReviewAndOneUseAuthorityLive(t *testing.T) {
	ctx := context.Background()
	settings := mariaDBManagerSettings(t)
	observer, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native INSERT Explain fixture unavailable")
	}
	defer observer.Close()
	database := mariadb.QuoteIdentifier(settings.Database)
	table := database + "." + mariadb.QuoteIdentifier(fmt.Sprintf("f_insert_explain_%d", time.Now().UnixNano()))
	defer observer.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + table})
	if r := observer.Execute(ctx, protocol.Command{SQL: "CREATE TABLE " + table + " (id BIGINT PRIMARY KEY,payload VARBINARY(8)) ENGINE=InnoDB"}); r.Type != "query.result" {
		t.Fatal("native INSERT Explain fixture could not create a table")
	}
	manager := New(mariadb.Open)
	defer manager.Close()
	connect := func(readOnly bool) string {
		t.Helper()
		config := settings
		config.Policy = &protocol.ExecutionPolicy{Environment: "development", ReadOnly: readOnly}
		submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &config})
		reply := receive(t, manager)
		if reply.Type != "connect.result" || reply.ExplainSupport == nil || reply.ExplainSupport.DML == nil ||
			!reply.ExplainSupport.DML.AllowsEstimated("insert") {
			t.Fatal("MariaDB owner did not advertise the proven INSERT form")
		}
		return reply.SessionID
	}
	run := func(owner string, command protocol.Command) protocol.Response {
		command.SessionID, command.RequestID, command.QueryID = owner, tableedit.Token(), tableedit.Token()
		submit(t, manager, command)
		return mariaDBManagerTerminal(t, manager)
	}
	assess := func(owner string, request protocol.ExplainRequest) protocol.Response {
		return run(owner, protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: "explain.run", Explain: &request}}})
	}
	execute := func(owner string, request protocol.ExplainRequest, authorization string) protocol.Response {
		return run(owner, protocol.Command{Type: "explain.run", Explain: &request, Authorization: authorization})
	}
	observeCount := func(want string) {
		t.Helper()
		r := observer.Execute(ctx, protocol.Command{SQL: "SELECT COUNT(*) FROM " + table})
		if r.Type != "query.result" || len(r.Rows) != 1 || len(r.Rows[0]) != 1 || r.Rows[0][0] == nil || *r.Rows[0][0] != want {
			t.Fatal("disposable INSERT target changed outside its single reviewed execution")
		}
	}
	writable, readOnly := connect(false), connect(true)
	value := func(text string) *string { return &text }
	request := protocol.ExplainRequest{SQL: "INSERT INTO " + table + " VALUES(:id,:payload)", Mode: "plan",
		Parameters: []protocol.QueryParameter{{Name: "id", Type: "integer", Value: value("9223372036854775807")},
			{Name: "payload", Type: "text", Value: value("")}}}
	estimate := assess(readOnly, request)
	if estimate.Assessment == nil || estimate.Assessment.Decision != "allow" || len(estimate.Assessment.Operations) != 1 ||
		estimate.Assessment.Operations[0].Kind != "read" || estimate.Assessment.Operations[0].Explain == nil ||
		estimate.Assessment.Operations[0].Explain.DML == nil || estimate.Assessment.Operations[0].Explain.DML.Statement != "insert" {
		t.Fatal("estimated INSERT did not retain ordinary read-only authorization")
	}
	refused := execute(readOnly, request, estimate.Assessment.Authorization)
	if refused.Type != "error" || refused.Category != "sql" || refused.SQLState != "25006" || !refused.Connected {
		t.Fatal("native read-only owner did not retain the server's INSERT Estimate refusal")
	}
	estimate = assess(writable, request)
	if estimate.Assessment == nil || estimate.Assessment.Decision != "allow" {
		t.Fatal("pure estimated INSERT required write confirmation")
	}
	planned := execute(writable, request, estimate.Assessment.Authorization)
	if planned.Type != "explain.result" || planned.Explain == nil || planned.Explain.DML == nil || planned.Explain.DML.Execution != "estimated" {
		t.Fatal("native estimated INSERT was unavailable on the write-capable owner")
	}
	observeCount("0")
	routine := protocol.ExplainRequest{Mode: "plan", SQL: "INSERT INTO " + table + " SELECT unknown_f_parity_routine(),NULL"}
	if blocked := assess(readOnly, routine); blocked.Assessment == nil || blocked.Assessment.Decision != "deny" {
		t.Fatal("estimated INSERT bypassed the existing routine side-effect policy")
	}

	request.Mode = "analyze"
	request.Context = &protocol.ExplainContext{DocumentID: "source", TargetDocumentID: "target", ProfileID: "profile", SessionID: writable, RangeLength: len(request.SQL), TransactionStatus: "idle"}
	request.WriteIntent = &protocol.ExplainWriteIntent{Disposition: "currentSession", ExpectedTransactionStatus: "idle"}
	readonlyRequest := request
	readonlyContext := *request.Context
	readonlyContext.SessionID = readOnly
	readonlyRequest.Context = &readonlyContext
	if blocked := assess(readOnly, readonlyRequest); blocked.Assessment == nil || blocked.Assessment.Decision != "deny" {
		t.Fatal("read-only owner received native INSERT Analyze authority")
	}
	review := func() string {
		t.Helper()
		assessed := assess(writable, request)
		if assessed.Assessment == nil || assessed.Assessment.Decision != "confirm" || len(assessed.Assessment.Operations) != 1 ||
			assessed.Assessment.Operations[0].Explain == nil || assessed.Assessment.Operations[0].Explain.DML == nil ||
			assessed.Assessment.Operations[0].Explain.DML.Statement != "insert" ||
			assessed.Assessment.Operations[0].Explain.SQL != "ANALYZE FORMAT=JSON\nINSERT INTO "+table+" VALUES(?,?)" {
			t.Fatal("native INSERT Analyze did not require exact confirmation")
		}
		return assessed.Assessment.Authorization
	}
	drift := request
	drift.Parameters = append([]protocol.QueryParameter(nil), request.Parameters...)
	drift.Parameters[1].Value = value("NULL")
	if denied := execute(writable, drift, review()); denied.Type != "error" || denied.Category != "policy" || !denied.SQLNotExecuted {
		t.Fatal("changed INSERT bind values reused native Analyze authority")
	}
	observeCount("0")
	grant := review()
	runtime := execute(writable, request, grant)
	if runtime.Type != "explain.result" || runtime.Explain == nil || runtime.Explain.DML == nil ||
		runtime.Explain.DML.Persistence != "committed" || runtime.Explain.DML.TargetExecution != "executed" {
		t.Fatal("the single confirmed INSERT Analyze did not produce a native receipt")
	}
	if replay := execute(writable, request, grant); replay.Type != "error" || replay.Category != "policy" {
		t.Fatal("native INSERT Analyze confirmation was replayable")
	}
	observeCount("1")
}
