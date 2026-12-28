//go:build cgo && darwin && arm64

package duckdb

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBSearchMatchReopensOnlyTheLiveAttestedOriginal(t *testing.T) {
	seed := func(path, payload string) {
		t.Helper()
		database, err := sql.Open("duckdb", path)
		if err != nil {
			t.Fatal(err)
		}
		backupFixtureExec(t, database, `CREATE TABLE "keyed""table" ("exact""key" BIGINT PRIMARY KEY, payload VARCHAR)`)
		if _, err := database.ExecContext(t.Context(), `INSERT INTO "keyed""table" VALUES (-9223372036854775808, ?), (7, 'same-row-other-key')`, payload); err != nil {
			t.Fatal(err)
		}
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	directory := t.TempDir()
	original := filepath.Join(directory, "selected.duckdb")
	replacement := filepath.Join(directory, "other.duckdb")
	selected := filepath.Join(directory, "alias.duckdb")
	seed(original, "original-row")
	seed(replacement, "same-key-wrong-file")
	if err := os.Symlink(original, selected); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(original)
	if err != nil {
		t.Fatal(err)
	}
	qualified, identity, err := inspectFile(selected)
	if err != nil || qualified != canonical {
		t.Fatal("original physical selected file is unavailable", err)
	}
	settings := connection(selected)
	settings.Policy = &protocol.ExecutionPolicy{ReadOnly: true, Environment: "unspecified"}
	ordinary, err := Open(ctx, settings)
	if err != nil {
		t.Fatal("ordinary selected file owner", err)
	}
	defer ordinary.Close()
	searchSettings := settings
	searchSettings.SessionPurpose = protocol.DuckDBValueSearchPurpose
	searchSettings.DuckDBSearchMatches = true
	opened, err := Open(ctx, searchSettings)
	if err != nil {
		t.Fatal("dedicated owner on the existing read-only instance", err)
	}
	search := opened.(*Session)
	defer search.Close()
	if !search.SupportsDuckDBSearchMatchOpen() {
		t.Fatal("the existing read-only instance does not have descriptor evidence")
	}
	find := protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: `keyed"table`, ObjectKind: "table"}
	key := "-9223372036854775808"
	find.FilterExpression = &protocol.CatalogFilterExpression{Kind: "condition", Condition: &protocol.CatalogFilter{
		Column: `exact"key`, Operator: "eq", Value: &key,
	}}
	read := func(owner *Session, session, queryID string) protocol.Response {
		return owner.Catalog(ctx, protocol.Command{Type: "catalog", RequestID: queryID, SessionID: session, QueryID: queryID,
			Catalog: &find, ResultValues: protocol.NativeResultValuesFormat})
	}
	before := read(search, "search-owner", "observed")
	if before.Type != "query.result" || len(before.Columns) != 1 || len(before.NativeValues) != 1 ||
		before.NativeValues[0][0].Kind != "integer" || *before.NativeValues[0][0].Value != key ||
		!protocol.ValidDuckDBSearchMatchReceipt(before.DuckDBSearchMatch) {
		t.Fatal("dedicated search did not prove the exact signed key", before.Message)
	}
	reopen := settings
	reopen.DuckDBSearchMatchOpen = before.DuckDBSearchMatch
	otherFile := reopen
	otherFile.DuckDB = &protocol.DuckDBSettings{Path: replacement}
	if other, err := Open(ctx, otherFile); err == nil {
		other.Close()
		t.Fatal("receipt crossed selected native files")
	}
	legacySettings := searchSettings
	legacySettings.DuckDBSearchMatches = false
	legacy, err := Open(ctx, legacySettings)
	if err != nil {
		t.Fatal("legacy search owner was rejected", err)
	}
	defer legacy.Close()
	if result := read(legacy.(*Session), "legacy-owner", "legacy"); result.Type != "query.result" || result.DuckDBSearchMatch != "" {
		t.Fatal("ordinary legacy search was changed or acquired match authority")
	}
	searchTable, err := search.lookupCatalogRelation(ctx, find)
	if err != nil || searchTable.definition == nil || !searchTable.primaryKey {
		t.Fatal("original native relation evidence unavailable", err)
	}
	instances.Lock()
	originalInstance := instances.byFile[identity]
	instances.Unlock()
	secondary, err := Open(ctx, reopen)
	if err != nil {
		t.Fatal("readonly join of the original native instance", err)
	}
	target := secondary.(*Session)
	defer target.Close()
	if replay, err := Open(ctx, reopen); err == nil {
		replay.Close()
		t.Fatal("consumed match authority was replayed")
	}
	instances.Lock()
	sameNative := instances.byFile[identity] == originalInstance && originalInstance.owners == 4
	instances.Unlock()
	if !sameNative || target.conn.Ptr == search.conn.Ptr || !target.sameFile() {
		t.Fatal("normal Browse did not have a separate connection on the same original instance")
	}
	assertBackupWriterExcluded(t, original)
	observed := read(target, "target-owner", "guarded")
	targetTable, err := target.lookupCatalogRelation(ctx, find)
	if err != nil || targetTable.database != searchTable.database || targetTable.schemaOID != searchTable.schemaOID ||
		targetTable.oid != searchTable.oid || targetTable.definition == nil || *targetTable.definition != *searchTable.definition ||
		observed.Type != "query.result" || len(observed.Columns) != 2 || len(observed.NativeValues) != 1 ||
		*observed.NativeValues[0][1].Value != "original-row" {
		t.Fatal("ordinary key Browse lost original relation/key/row evidence", err)
	}
	unused := read(search, "search-owner", "unused").DuckDBSearchMatch
	if !protocol.ValidDuckDBSearchMatchReceipt(unused) {
		t.Fatal("a separate current native find did not mint a receipt")
	}
	search.Close()
	reopen.DuckDBSearchMatchOpen = unused
	if expired, err := Open(ctx, reopen); err == nil {
		expired.Close()
		t.Fatal("a different live owner kept the closed search owner's authority")
	}
	if existing := read(target, "target-owner", "after-search-close"); existing.Type != "query.result" ||
		len(existing.NativeValues) != 1 || *existing.NativeValues[0][1].Value != "original-row" || existing.DuckDBSearchMatch != "" {
		t.Fatal("closing Find Data lost the already opened independent ordinary table")
	}
	newSearch, err := Open(ctx, searchSettings)
	if err != nil {
		t.Fatal(err)
	}
	defer newSearch.Close()
	search = newSearch.(*Session)
	stale := read(search, "new-search-owner", "stale").DuckDBSearchMatch
	if !protocol.ValidDuckDBSearchMatchReceipt(stale) {
		t.Fatal("the new correct source did not mint a receipt")
	}
	if err := os.Remove(selected); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(replacement, selected); err != nil {
		t.Fatal(err)
	}
	if search.sameFile() || target.sameFile() {
		t.Fatal("same-key replacement crossed the original path/instance witness")
	}
	reopen.DuckDBSearchMatchOpen = stale
	if invalid, err := Open(ctx, reopen); err == nil {
		invalid.Close()
		t.Fatal("unused receipt crossed a same-schema and same-key file replacement")
	}
	if rejected := read(target, "target-owner", "replaced"); rejected.Type != "error" || rejected.Category != "conflict" || rejected.Connected {
		t.Fatal("ordinary Browse returned rows after the selected alias was retargeted")
	}
}

func TestDuckDBSearchMatchScalarKeysRequireNegotiationAndExactReopen(t *testing.T) {
	path := fixedFixture(t, `CREATE TABLE tiny_keys(payload VARCHAR, id TINYINT PRIMARY KEY);
		INSERT INTO tiny_keys VALUES ('exact', -128);
		CREATE TABLE small_keys(payload VARCHAR, id SMALLINT PRIMARY KEY);
		INSERT INTO small_keys VALUES ('exact', -32768);
		CREATE TABLE int_keys(payload VARCHAR, id INTEGER PRIMARY KEY);
		INSERT INTO int_keys VALUES ('exact', -2147483648);
		CREATE TABLE decimal_keys(payload VARCHAR, id DECIMAL(38,9) PRIMARY KEY);
		INSERT INTO decimal_keys VALUES ('exact',12345678901234567890123456789.012345600),
		    ('near',12345678901234567890123456789.012345601), ('zero',0);
		CREATE TABLE binary_keys(payload VARCHAR, id BLOB PRIMARY KEY);
		INSERT INTO binary_keys VALUES ('exact', system.main.from_hex('00ff')),('empty', system.main.from_hex(''));
		CREATE TABLE text_keys(payload VARCHAR, id VARCHAR PRIMARY KEY);
		INSERT INTO text_keys VALUES ('exact','é'),('decomposed','é'),('empty', ''),('literal', 'NULL');
		CREATE TABLE uuid_keys(payload VARCHAR, id UUID PRIMARY KEY);
		INSERT INTO uuid_keys VALUES ('exact','d3f0e2b9-c780-41fb-997d-a1aea7d6234c');
		CREATE TABLE compound_keys(payload VARCHAR, id VARCHAR, PRIMARY KEY(id,payload));
		INSERT INTO compound_keys VALUES ('exact','é');`)
	target := connection(path)
	target.Policy = &protocol.ExecutionPolicy{ReadOnly: true, Environment: "unspecified"}
	openSearch := func(scalars bool) *Session {
		t.Helper()
		settings := target
		settings.SessionPurpose = protocol.DuckDBValueSearchPurpose
		settings.DuckDBSearchMatches, settings.DuckDBSearchScalarMatches = true, scalars
		owner, err := Open(t.Context(), settings)
		if err != nil {
			t.Fatal("opening dedicated search", err)
		}
		t.Cleanup(owner.Close)
		return owner.(*Session)
	}
	legacy, search := openSearch(false), openSearch(true)
	browse := func(s *Session, table, column, operator, value string) protocol.Response {
		t.Helper()
		request := protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: table, ObjectKind: "table",
			FilterExpression: &protocol.CatalogFilterExpression{Kind: "condition",
				Condition: &protocol.CatalogFilter{Column: column, Operator: operator, Value: &value}}}
		response := s.Catalog(t.Context(), protocol.Command{Type: "catalog", RequestID: "browse", SessionID: "s", QueryID: "q",
			Catalog: &request, ResultValues: protocol.NativeResultValuesFormat})
		if response.Type != "query.result" || response.RowCount != 1 {
			t.Fatalf("expected one matching row for %s: %s %s", table, response.Type, response.Category)
		}
		return response
	}
	for _, test := range []struct{ table, operand, stored, payload string }{
		{"tiny_keys", "-128", "-128", "exact"},
		{"small_keys", "-32768", "-32768", "exact"},
		{"int_keys", "-2147483648", "-2147483648", "exact"},
		{"decimal_keys", "12345678901234567890123456789.0123456", "12345678901234567890123456789.012345600", "exact"},
		{"decimal_keys", "-0.00", "0.000000000", "zero"},
		{"binary_keys", "AP8=", "AP8=", "exact"},
		{"binary_keys", "", "", "empty"},
		{"text_keys", "é", "é", "exact"},
		{"text_keys", "e\u0301", "e\u0301", "decomposed"},
		{"text_keys", "", "", "empty"},
		{"text_keys", "NULL", "NULL", "literal"},
		{"uuid_keys", "d3f0e2b9-c780-41fb-997d-a1aea7d6234c", "d3f0e2b9-c780-41fb-997d-a1aea7d6234c", "exact"},
	} {
		t.Run(test.table, func(t *testing.T) {
			if browse(legacy, test.table, "id", "eq", test.operand).DuckDBSearchMatch != "" {
				t.Fatal("legacy BIGINT-only search received an expanded receipt")
			}
			result := browse(search, test.table, "id", "eq", test.operand)
			if !protocol.ValidDuckDBSearchMatchReceipt(result.DuckDBSearchMatch) || !result.ValidDuckDBSearchObservation() ||
				*result.NativeValues[0][0].Value != test.stored {
				t.Fatal("the exact native key was not retained")
			}
			settings := target
			settings.DuckDBSearchMatchOpen = result.DuckDBSearchMatch
			opened, err := Open(t.Context(), settings)
			if err != nil {
				t.Fatal("reopening the retained native match", err)
			}
			defer opened.Close()
			row := browse(opened.(*Session), test.table, "id", "eq", test.operand)
			if len(row.Columns) != 2 || row.DuckDBSearchMatch != "" || *row.Rows[0][0] != test.payload ||
				*row.Rows[0][1] != test.stored || row.Columns[1].NativeType != result.Columns[0].NativeType {
				t.Fatal("ordinary Browse lost the exact key, native type or payload")
			}
		})
	}
	if browse(search, "text_keys", "id", "contains", "ULL").DuckDBSearchMatch != "" ||
		browse(search, "text_keys", "payload", "eq", "exact").DuckDBSearchMatch != "" ||
		browse(search, "compound_keys", "id", "eq", "é").DuckDBSearchMatch != "" {
		t.Fatal("partial key, substring or non-key match received a receipt")
	}
}
