//go:build cgo && darwin && arm64

package duckdb

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

func openManagedChangesFixture(t *testing.T) (writer, observer *Session) {
	t.Helper()
	selected := filepath.Join(t.TempDir(), "managed.duckdb")
	var config db.Config
	if db.CreateConfig(&config) != db.StateSuccess {
		t.Fatal("native config unavailable")
	}
	defer db.DestroyConfig(&config)
	for _, option := range [][2]string{{"access_mode", "READ_WRITE"}, {"max_temp_directory_size", "0B"},
		{"allow_unsigned_extensions", "false"}, {"allow_community_extensions", "false"},
		{"autoinstall_known_extensions", "false"}, {"autoload_known_extensions", "false"},
		{"enable_external_access", "false"}, {"lock_configuration", "true"}} {
		if db.SetConfig(config, option[0], option[1]) != db.StateSuccess {
			t.Fatal("native fixture configuration unavailable")
		}
	}
	var database db.Database
	var message string
	if db.OpenExt(selected, &database, config, &message) != db.StateSuccess {
		t.Fatal("native managed fixture unavailable")
	}
	var first, second db.Connection
	registered := false
	t.Cleanup(func() {
		if !registered {
			db.Disconnect(&first)
			db.Disconnect(&second)
			db.Close(&database)
		}
	})
	if db.Connect(database, &first) != db.StateSuccess || db.Connect(database, &second) != db.StateSuccess || first.Ptr == second.Ptr {
		t.Fatal("fixture requires two independent native owners")
	}
	managedFixtureSQL(t, first, `CREATE TABLE "n""rows" (n BIGINT, id BIGINT PRIMARY KEY);
		INSERT INTO "n""rows" VALUES (10,1), (NULL,2), (30,3);`)
	path, identity, err := inspectFile(selected)
	if err != nil {
		t.Fatal(err)
	}
	const nonce = "bc190893ba522c0aba31ae539c1bbe0855fd6f260e60cd9190bec641ad3df035"
	permit := make(chan struct{}, 1)
	writer = &Session{conn: first, selected: selected, resolved: path, identity: identity,
		managedWrites: true, managedChangesIdentity: nonce, managedWriter: permit}
	observer = &Session{conn: second, selected: selected, resolved: path, identity: identity,
		managedWrites: true, managedChangesIdentity: nonce, managedWriter: permit}
	instances.Lock()
	instances.byFile[identity] = &localInstance{database: database, path: path, owners: 2, managedOwners: 2,
		managedWrites: true, managedChangesIdentity: nonce, managedWriter: permit}
	instances.byPath[path] = identity
	instances.Unlock()
	registered = true
	t.Cleanup(writer.Close)
	t.Cleanup(observer.Close)
	return writer, observer
}

func managedFixtureSQL(t *testing.T, conn db.Connection, sql string) {
	t.Helper()
	var result db.Result
	defer db.DestroyResult(&result)
	if db.Query(conn, sql, &result) != db.StateSuccess {
		t.Fatalf("native fixture command failed: type=%v", db.ResultErrorType(&result))
	}
}

func managedFixtureBrowse(t *testing.T, owner *Session, table string) protocol.Response {
	t.Helper()
	result := owner.Catalog(t.Context(), protocol.Command{Type: "catalog", Catalog: &protocol.CatalogRequest{
		Kind: "browse", Schema: "main", Object: table, ObjectKind: "table"}, ResultValues: protocol.NativeResultValuesFormat})
	if result.Type != "query.result" {
		t.Fatalf("catalog Browse failed: %s: %s", result.Category, result.Message)
	}
	return result
}

func managedFixtureRequest(t *testing.T, owner *Session, rows ...protocol.RowChange) *protocol.ChangesRequest {
	t.Helper()
	result := managedFixtureBrowse(t, owner, `n"rows`)
	if result.Source == nil || len(result.Source.SourceServerIdentity) != 64 {
		proof, err := owner.reviewedChangeTable(t.Context(), "main", `n"rows`)
		t.Fatalf("managed generated Browse has no source evidence: proof=%v, err=%v", proof.identity != "", err)
	}
	return &protocol.ChangesRequest{Schema: "main", Table: `n"rows`, SourceServerIdentity: result.Source.SourceServerIdentity,
		Columns: []protocol.SnapshotColumn{{Name: "n", Engine: "duckdb", NativeType: "BIGINT"}, {Name: "id", Engine: "duckdb", NativeType: "BIGINT"}}, Changes: rows}
}

func duckDBText(text string) protocol.CellValue {
	return protocol.CellValue{Kind: "text", Value: &text}
}

func managedFixtureUpdate(key string, before, after protocol.CellValue) protocol.RowChange {
	return protocol.RowChange{Kind: "update", Original: []protocol.CellValue{before, duckDBText(key)},
		Values: []protocol.ColumnAssignment{{Column: "n", Value: after}}}
}

func callReviewedChanges(t *testing.T, owner *Session, kind string, request *protocol.ChangesRequest) protocol.Response {
	t.Helper()
	return owner.ReviewedChanges(t.Context(), protocol.Command{Type: "changes." + kind, Changes: request})
}

func expectManagedValue(t *testing.T, owner *Session, key int64, expected *string) {
	t.Helper()
	result := owner.Execute(t.Context(), protocol.Command{Type: "execute", SQL: fmt.Sprintf(`SELECT n FROM "n""rows" WHERE id = %d`, key)})
	if result.Type != "query.result" || len(result.Rows) != 1 || len(result.Rows[0]) != 1 {
		t.Fatal("native fixture row unavailable")
	}
	actual := result.Rows[0][0]
	if (expected == nil) != (actual == nil) || expected != nil && *expected != *actual {
		t.Fatal("native fixture row does not contain exactly the expected value")
	}
}

func TestDuckDBManagedReviewedChangesUseNativeBrowseAndTypedAcknowledgement(t *testing.T) {
	writer, observer := openManagedChangesFixture(t)
	browse := managedFixtureBrowse(t, observer, `n"rows`)
	if browse.Source == nil || len(browse.Source.Columns) != 2 || len(browse.NativeValues) != 3 ||
		!browse.Source.Columns[0].Editable || browse.Source.Columns[0].PrimaryKey != 0 ||
		browse.Source.Columns[1].Editable || browse.Source.Columns[1].PrimaryKey != 1 {
		t.Fatal("browse lacks exact native ordered edit provenance")
	}
	if raw := writer.Execute(t.Context(), protocol.Command{Type: "execute", SQL: `SELECT * FROM "n""rows"`}); raw.Type != "query.result" || raw.Source != nil {
		t.Fatal("free-form DuckDB SQL acquired edit provenance")
	}
	columns := observer.Catalog(t.Context(), protocol.Command{Type: "catalog", Catalog: &protocol.CatalogRequest{
		Kind: "columns", Schema: "main", Object: `n"rows`, ObjectKind: "table"}})
	if len(columns.Rows) != 2 || *columns.Rows[0][6] != "true" || *columns.Rows[1][6] != "false" {
		t.Fatal("catalog marks the wrong column editable")
	}
	null := protocol.CellValue{Kind: "null"}
	min, max := "-9223372036854775808", "9223372036854775807"
	request := managedFixtureRequest(t, observer, managedFixtureUpdate("1", duckDBText("10"), duckDBText(min)),
		managedFixtureUpdate("2", null, duckDBText(max)), managedFixtureUpdate("3", duckDBText("30"), null))
	if noPreview := callReviewedChanges(t, writer, "apply", request); !noPreview.SQLNotExecuted || noPreview.Category != "policy" {
		t.Fatal("apply skipped the native same-owner preview")
	}
	preview := callReviewedChanges(t, writer, "preview", request)
	if preview.Type != "query.result" || len(preview.Rows) != 3 || !strings.Contains(*preview.Rows[0][1], `"n""rows" SET "n" = ? WHERE "id" = ? AND "n" IS NOT DISTINCT FROM ?`) ||
		*preview.Rows[0][2] != "[-9223372036854775808,1,10]" || *preview.Rows[1][2] != "[9223372036854775807,2,null]" || *preview.Rows[2][2] != "[null,3,30]" {
		t.Fatal("preview did not show the exact SQL with typed bound values")
	}
	old := "10"
	expectManagedValue(t, observer, 1, &old)
	expectManagedValue(t, observer, 2, nil)
	applied := callReviewedChanges(t, writer, "apply", request)
	if applied.Type != "query.result" || applied.AppliedChangeCount == nil || *applied.AppliedChangeCount != 3 ||
		applied.RowCount != 3 || !applied.SQLCompleted || applied.OutcomeUnknown || applied.TransactionStatus != "idle" {
		t.Fatalf("apply lost its known native commit: %s %s", applied.Category, applied.Message)
	}
	expectManagedValue(t, observer, 1, &min)
	expectManagedValue(t, observer, 2, &max)
	expectManagedValue(t, observer, 3, nil)
	if again := callReviewedChanges(t, writer, "apply", request); !again.SQLNotExecuted || again.Category != "policy" {
		t.Fatal("apply replayed a consumed preview")
	}
}

func TestDuckDBManagedMixedRowsKeepExactPreviewAndKnownAtomicCommit(t *testing.T) {
	writer, observer := openManagedChangesFixture(t)
	managedFixtureSQL(t, writer.conn, `CREATE TABLE "CaseRow" ("Value" BIGINT, "ID" BIGINT, PRIMARY KEY ("id"))`)
	caseBrowse := managedFixtureBrowse(t, observer, "CaseRow")
	if caseBrowse.Source == nil || len(caseBrowse.Source.Columns) != 2 || caseBrowse.Source.Columns[1].Name != "ID" ||
		caseBrowse.Source.Columns[1].PrimaryKey != 1 || !caseBrowse.Source.Columns[0].Editable {
		t.Fatal("mixed-case native constraint did not resolve to the verified column ordinal")
	}
	null := protocol.CellValue{Kind: "null"}
	const key = "-9223372036854775808"
	insert := protocol.RowChange{Kind: "insert", Values: []protocol.ColumnAssignment{
		{Column: "id", Value: duckDBText(key)}, {Column: "n", Value: null},
	}}
	delete := protocol.RowChange{Kind: "delete", Original: []protocol.CellValue{null, duckDBText("2")}}
	max := "9223372036854775807"
	request := managedFixtureRequest(t, observer, insert, delete,
		managedFixtureUpdate("1", duckDBText("10"), duckDBText(max)))
	preview := callReviewedChanges(t, writer, "preview", request)
	if preview.Type != "query.result" || len(preview.Rows) != 3 || *preview.Rows[0][0] != "insert" || *preview.Rows[1][0] != "delete" ||
		*preview.Rows[2][0] != "update" || *preview.Rows[0][2] != "[-9223372036854775808,null]" || *preview.Rows[1][2] != "[2,null]" {
		t.Fatal("mixed preview did not show exact operations and typed bindings")
	}
	if result := callReviewedChanges(t, writer, "apply", request); result.AppliedChangeCount == nil || *result.AppliedChangeCount != 3 || !result.SQLCompleted {
		t.Fatalf("mixed changes did not receive exact commit: %s %s", result.Category, result.Message)
	}
	expectManagedValue(t, observer, math.MinInt64, nil)
	expectManagedValue(t, observer, 1, &max)
	if result := mustRead(t, observer, `SELECT id FROM "n""rows" WHERE id=2`); result.RowCount != 0 {
		t.Fatal("the deleted source survived mixed apply")
	}

	insert.Values[0].Value = duckDBText("3")
	request = managedFixtureRequest(t, observer, managedFixtureUpdate("1", duckDBText(max), duckDBText("8")), insert)
	if preview := callReviewedChanges(t, writer, "preview", request); preview.Type != "query.result" {
		t.Fatal("the duplicate native row fixture did not reach its reviewed preview")
	}
	if duplicate := callReviewedChanges(t, writer, "apply", request); duplicate.Category != "conflict" || duplicate.OutcomeUnknown || !duplicate.Connected {
		t.Fatalf("native duplicate did not preserve known rollback: %s %s", duplicate.Category, duplicate.Message)
	}
	expectManagedValue(t, observer, 1, &max)
	insert.Values[0].Value = null
	request = managedFixtureRequest(t, observer, insert)
	if invalid := callReviewedChanges(t, writer, "preview", request); invalid.Category != "validation" || !invalid.SQLNotExecuted {
		t.Fatal("a NULL primary key reached reviewed mutation preview")
	}
}

func TestDuckDBManagedReviewedChangesRollBackStaleBatch(t *testing.T) {
	writer, observer := openManagedChangesFixture(t)
	request := managedFixtureRequest(t, observer, managedFixtureUpdate("1", duckDBText("10"), duckDBText("11")),
		managedFixtureUpdate("2", protocol.CellValue{Kind: "null"}, duckDBText("21")))
	if out := callReviewedChanges(t, writer, "preview", request); out.Type != "query.result" {
		t.Fatal(out.Message)
	}
	managedFixtureSQL(t, observer.conn, `UPDATE "n""rows" SET n = 77 WHERE id = 2`)
	failed := callReviewedChanges(t, writer, "apply", request)
	if failed.Category != "conflict" || failed.OutcomeUnknown || failed.SQLNotExecuted || !failed.Connected || failed.TransactionStatus != "idle" {
		t.Fatalf("stale batch did not establish rollback: %s %s", failed.Category, failed.Message)
	}
	old, peer := "10", "77"
	expectManagedValue(t, observer, 1, &old)
	expectManagedValue(t, observer, 2, &peer)
	if retry := callReviewedChanges(t, writer, "apply", request); !retry.SQLNotExecuted || retry.Category != "policy" {
		t.Fatal("stale apply was replayed")
	}
}

func TestDuckDBManagedReviewedChangesRecheckCatalogAfterBegin(t *testing.T) {
	writer, observer := openManagedChangesFixture(t)
	request := managedFixtureRequest(t, observer, managedFixtureUpdate("1", duckDBText("10"), duckDBText("11")))
	if callReviewedChanges(t, writer, "preview", request).Type != "query.result" {
		t.Fatal("fixture preview failed")
	}
	dispatchedUpdate := false
	out := writer.reviewedChanges(t.Context(), protocol.Command{Type: "changes.apply", Changes: request}, func(command reviewedTxCommand) bool {
		switch command {
		case reviewedBeginCommand:
			managedFixtureSQL(t, observer.conn, `DROP TABLE "n""rows"; CREATE TABLE "n""rows" (n BIGINT, id BIGINT PRIMARY KEY);
				INSERT INTO "n""rows" VALUES (10,1)`)
		case reviewedApplyCommand:
			dispatchedUpdate = true
		}
		return false
	})
	if out.Category != "conflict" || !out.SQLNotExecuted || out.OutcomeUnknown || dispatchedUpdate {
		t.Fatalf("native table replacement reached an update: category=%s sent=%v", out.Category, dispatchedUpdate)
	}
	old := "10"
	expectManagedValue(t, observer, 1, &old)
}

func TestDuckDBManagedReviewedChangesRefuseTriggerAddedAfterPreview(t *testing.T) {
	writer, observer := openManagedChangesFixture(t)
	request := managedFixtureRequest(t, observer, managedFixtureUpdate("1", duckDBText("10"), duckDBText("11")))
	if out := callReviewedChanges(t, writer, "preview", request); out.Type != "query.result" {
		t.Fatal("fixture preview failed", out.Message)
	}
	managedFixtureSQL(t, observer.conn, `CREATE TABLE audit(id BIGINT PRIMARY KEY, marker BIGINT);
		CREATE TRIGGER record_update AFTER UPDATE ON MAIN."N""ROWS" FOR EACH STATEMENT INSERT INTO audit VALUES (1, 99)`)
	if result := managedFixtureBrowse(t, observer, `n"rows`); result.Source != nil {
		t.Fatal("a triggered table advertised reviewed write provenance")
	}
	if result := managedFixtureBrowse(t, observer, "audit"); result.Source == nil {
		t.Fatal("the table without a trigger lost its reviewed write provenance")
	}
	if out := callReviewedChanges(t, writer, "apply", request); out.Category != "conflict" || !out.SQLNotExecuted || out.OutcomeUnknown {
		t.Fatal("a trigger added after Preview did not prevent Apply")
	}
	original := "10"
	expectManagedValue(t, observer, 1, &original)
	if result := managedFixtureBrowse(t, observer, "audit"); len(result.Rows) != 0 {
		t.Fatal("the trigger wrote an unreviewed row")
	}
}

func TestDuckDBManagedReviewedChangesRejectSourceRetargetAndUnsupportedShape(t *testing.T) {
	writer, observer := openManagedChangesFixture(t)
	request := managedFixtureRequest(t, observer, managedFixtureUpdate("1", duckDBText("10"), duckDBText("11")))
	if callReviewedChanges(t, writer, "preview", request).Type != "query.result" {
		t.Fatal("fixture preview failed")
	}
	managedFixtureSQL(t, observer.conn, `DROP TABLE "n""rows"; CREATE TABLE "n""rows" (n BIGINT, id BIGINT PRIMARY KEY);
		INSERT INTO "n""rows" VALUES (10,1)`)
	if stale := callReviewedChanges(t, writer, "apply", request); stale.Category != "conflict" || !stale.SQLNotExecuted || stale.OutcomeUnknown {
		t.Fatal("a same-name native table replacement reused a prior source")
	}
	refreshed := managedFixtureRequest(t, observer, request.Changes...)
	if refreshed.SourceServerIdentity == request.SourceServerIdentity {
		t.Fatal("same-name replacement retained the previous table's identity")
	}
	refreshed.Changes[0].Values[0].Column = "id"
	if rejected := callReviewedChanges(t, writer, "preview", refreshed); rejected.Category != "validation" || !rejected.SQLNotExecuted {
		t.Fatal("primary key mutation reached preview")
	}
	managedFixtureSQL(t, observer.conn, `CREATE TABLE checks(id BIGINT PRIMARY KEY, n BIGINT CHECK(n>0));
		CREATE TABLE more(id BIGINT PRIMARY KEY, n BIGINT, other BIGINT);
		CREATE TABLE defaults(id BIGINT PRIMARY KEY, n BIGINT DEFAULT NULL);
		CREATE TABLE referenced(id BIGINT PRIMARY KEY, n BIGINT);
		CREATE TABLE refs(id BIGINT PRIMARY KEY, n BIGINT REFERENCES referenced(id));
		CREATE TABLE indexed(id BIGINT PRIMARY KEY, n BIGINT); CREATE INDEX an_index ON indexed(n);`)
	for _, name := range []string{"checks", "defaults", "referenced", "refs", "indexed"} {
		want := name != "checks" && TypedReviewedRowsAvailable()
		if browse := managedFixtureBrowse(t, observer, name); (browse.Source != nil) != want {
			t.Fatal("table provenance does not match the reviewed constraint scope", name)
		}
	}
	if result := managedFixtureBrowse(t, observer, "more"); (result.Source != nil) != TypedReviewedRowsAvailable() {
		t.Fatal("wider all-BIGINT table did not match typed grid capability")
	}
	request = managedFixtureRequest(t, observer, managedFixtureUpdate("1", duckDBText("10"), duckDBText("11")))
	if callReviewedChanges(t, writer, "preview", request).Type != "query.result" {
		t.Fatal("fixture preview on replacement table failed")
	}
	if err := os.Rename(writer.selected, writer.selected+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(writer.selected, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if replaced := callReviewedChanges(t, writer, "apply", request); replaced.Category != "conflict" || !replaced.SQLNotExecuted || replaced.OutcomeUnknown || replaced.Connected {
		t.Fatal("a replaced selected file reached native apply")
	}
}

func TestDuckDBManagedReviewedChangesRetireOnMissingAcknowledgement(t *testing.T) {
	for _, phase := range []reviewedTxCommand{reviewedApplyCommand, reviewedCommitCommand} {
		t.Run(fmt.Sprint(phase), func(t *testing.T) {
			writer, observer := openManagedChangesFixture(t)
			request := managedFixtureRequest(t, observer, managedFixtureUpdate("1", duckDBText("10"), duckDBText("11")))
			if callReviewedChanges(t, writer, "preview", request).Type != "query.result" {
				t.Fatal("fixture preview failed")
			}
			out := writer.reviewedChanges(t.Context(), protocol.Command{Type: "changes.apply", Changes: request},
				func(command reviewedTxCommand) bool { return command == phase })
			if out.Type != "error" || !out.OutcomeUnknown || out.Connected || out.TransactionStatus != "" || out.AppliedChangeCount != nil {
				t.Fatal("acknowledgement loss did not retire the owner as unknown")
			}
			encoded, err := json.Marshal(out)
			if err != nil || strings.Contains(string(encoded), `"transactionStatus"`) {
				t.Fatal("retired unknown owner published a transaction status")
			}
			if replay := callReviewedChanges(t, writer, "apply", request); !replay.SQLNotExecuted || replay.Connected {
				t.Fatal("unknown apply could replay on its retired native owner")
			}
			expected := "10"
			if phase == reviewedCommitCommand {
				expected = "11"
			}
			expectManagedValue(t, observer, 1, &expected)
		})
	}
}

func TestDuckDBManagedReviewedChangesPublicReadonlyDoesNotAdvertiseSource(t *testing.T) {
	file := fixedFixture(t, `CREATE TABLE sample(id BIGINT PRIMARY KEY, n BIGINT); INSERT INTO sample VALUES (1,2)`)
	owner := open(t, file)
	result := managedFixtureBrowse(t, owner, "sample")
	if owner.SupportsReviewedChanges() || result.Source != nil {
		t.Fatal("ordinary read-only DuckDB acquired change provenance")
	}
	if _, err := json.Marshal(result); err != nil {
		t.Fatal(err)
	}
}
