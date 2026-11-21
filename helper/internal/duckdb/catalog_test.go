//go:build cgo && darwin && arm64

package duckdb

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

const fixtureCatalogSchema = `odd "schema"`

func createCatalogFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "chosen database.duckdb")
	db, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	queries := []string{
		`CREATE SCHEMA "odd ""schema"""`,
		`CREATE SCHEMA "CHOSEN DATABASE"`,
		`CREATE SCHEMA "odd ""schema""".nested`,
		`CREATE TABLE "chosen database"."CHOSEN DATABASE".collision (id INT DEFAULT 1)`,
		`CREATE TABLE "odd ""schema""".nested.hidden_nested (id INT)`,
		`CREATE TABLE "odd ""schema"""."parent %?" (p INT NOT NULL UNIQUE, k VARCHAR COLLATE NOCASE, CONSTRAINT ordered_pk PRIMARY KEY(k,p))`,
		`CREATE TABLE "odd ""schema"""."child; --" (a INT, b VARCHAR, quoted VARCHAR DEFAULT '', n INT DEFAULT NULL, g AS (a+1), FOREIGN KEY(b,a) REFERENCES "parent %?"(k,p))`,
		`INSERT INTO "odd ""schema"""."parent %?" SELECT i, 'z'||i FROM range(250) tbl(i)`,
		`INSERT INTO "odd ""schema"""."parent %?" VALUES (300,'a'), (301,'A')`,
		`CREATE VIEW "odd ""schema"""."Child_View" AS SELECT a,g FROM "odd ""schema"""."child; --"`,
		`CREATE TABLE main.keyless AS SELECT i FROM range(250) tbl(i)`,
		`CREATE VIEW main.view_without_key AS SELECT * FROM main.keyless`,
		`CREATE TEMP TABLE hidden_temporary (id INT)`,
		`CREATE MACRO main.current_database() AS 'wrong'`,
		`CREATE MACRO main.duckdb_tables() AS TABLE SELECT 'fake' AS table_name`,
		`CREATE MACRO main.list_position(a,b) AS 42`,
		`CREATE MACRO main.instr(a,b) AS 0`,
	}
	for _, query := range queries {
		if _, err := db.ExecContext(t.Context(), query); err != nil {
			t.Fatalf("create catalog fixture: %v", err)
		}
	}
	return path
}

func requestCatalog(t *testing.T, session *Session, request protocol.CatalogRequest) protocol.Response {
	t.Helper()
	return session.Catalog(t.Context(), protocol.Command{Type: "catalog", RequestID: "request", QueryID: "query",
		SessionID: "owner", Catalog: &request, ResultValues: protocol.NativeResultValuesFormat})
}

func expectCatalog(t *testing.T, session *Session, request protocol.CatalogRequest) []map[string]string {
	t.Helper()
	reply := requestCatalog(t, session, request)
	if reply.Type != "query.result" || !reply.Connected || reply.TransactionStatus != "idle" ||
		reply.RequestID != "request" || reply.QueryID != "query" || reply.SessionID != "owner" ||
		reply.RowCount != int64(len(reply.Rows)) || reply.DisplayedRowCount != len(reply.Rows) {
		t.Fatalf("%s did not produce complete catalog result: %#v", request.Kind, reply)
	}
	items := make([]map[string]string, len(reply.Rows))
	for i, row := range reply.Rows {
		items[i] = make(map[string]string)
		for j, value := range row {
			if value != nil {
				items[i][reply.Columns[j].Name] = *value
			}
		}
	}
	return items
}

func TestDuckDBNativePersistentCatalog(t *testing.T) {
	session := open(t, createCatalogFixture(t))
	schemas := expectCatalog(t, session, protocol.CatalogRequest{Kind: "schemas"})
	if want := []map[string]string{
		{"name": "CHOSEN DATABASE", "kind": "schema"},
		{"name": "main", "kind": "schema"},
		{"name": fixtureCatalogSchema, "kind": "schema"},
	}; !reflect.DeepEqual(schemas, want) {
		t.Fatalf("schemas = %#v", schemas)
	}
	objects := expectCatalog(t, session, protocol.CatalogRequest{Kind: "objects", Schema: fixtureCatalogSchema, ObjectKind: "table"})
	if want := []map[string]string{
		{"name": "child; --", "schema": fixtureCatalogSchema, "kind": "table", "identity": ""},
		{"name": "parent %?", "schema": fixtureCatalogSchema, "kind": "table", "identity": ""},
	}; !reflect.DeepEqual(objects, want) {
		t.Fatalf("objects = %#v", objects)
	}
	mainObjects := expectCatalog(t, session, protocol.CatalogRequest{Kind: "objects", Schema: "main", ObjectKind: "table"})
	if len(mainObjects) != 1 || mainObjects[0]["name"] != "keyless" {
		t.Fatalf("main persistent root objects = %#v", mainObjects)
	}
	matches := expectCatalog(t, session, protocol.CatalogRequest{Kind: "search", Search: "%?"})
	if len(matches) != 1 || matches[0]["name"] != "parent %?" {
		t.Fatalf("literal search = %#v", matches)
	}
	matches = expectCatalog(t, session, protocol.CatalogRequest{Kind: "search", Schema: fixtureCatalogSchema, Search: "CHILD"})
	if len(matches) != 2 || matches[0]["kind"] != "view" || matches[1]["kind"] != "table" {
		t.Fatalf("scoped case-folded search = %#v", matches)
	}
	if matches := expectCatalog(t, session, protocol.CatalogRequest{Kind: "search", Search: "hidden_"}); len(matches) != 0 {
		t.Fatalf("nonpersistent or nested objects escaped the root scope: %#v", matches)
	}
}

func TestDuckDBNativeCatalogStructureAndGeneratedSQL(t *testing.T) {
	session := open(t, createCatalogFixture(t))
	ref := func(kind, object, objectKind string) []map[string]string {
		return expectCatalog(t, session, protocol.CatalogRequest{Kind: kind, Schema: fixtureCatalogSchema, Object: object, ObjectKind: objectKind})
	}
	parent := ref("columns", "parent %?", "table")
	if len(parent) != 2 || parent[0]["name"] != "p" || parent[0]["primaryKey"] != "2" || parent[0]["nullable"] != "false" ||
		parent[1]["name"] != "k" || parent[1]["nativeType"] != "VARCHAR" || parent[1]["primaryKey"] != "1" || parent[1]["editable"] != "false" {
		t.Fatalf("columns and key ordering = %#v", parent)
	}
	child := ref("columns", "child; --", "table")
	if len(child) != 5 || child[0]["primaryKey"] != "0" || child[2]["default"] != "''" || child[3]["default"] != "NULL" || child[4]["generated"] == "" {
		t.Fatalf("defaults/generated metadata = %#v", child)
	}
	if _, present := child[4]["default"]; present {
		t.Fatalf("generated expression was presented as a default: %#v", child[4])
	}
	keys := ref("keys", "parent %?", "table")
	if len(keys) != 2 || keys[0]["kind"] != "unique" || keys[1]["kind"] != "primaryKey" || keys[1]["definition"] != "PRIMARY KEY(k, p)" {
		t.Fatalf("native keys = %#v", keys)
	}
	pairs := ref("foreignKeys", "child; --", "table")
	want := []map[string]string{
		{"name": "child; --_b_a_k_p_fkey", "targetSchema": fixtureCatalogSchema, "targetTable": "parent %?", "sourceColumn": "b", "targetColumn": "k", "position": "1"},
		{"name": "child; --_b_a_k_p_fkey", "targetSchema": fixtureCatalogSchema, "targetTable": "parent %?", "sourceColumn": "a", "targetColumn": "p", "position": "2"},
	}
	if !reflect.DeepEqual(pairs, want) {
		t.Fatalf("ordered foreign key = %#v", pairs)
	}
	view := ref("definition", "Child_View", "view")
	if len(view) != 1 || !strings.Contains(view[0]["definition"], `CREATE VIEW "odd ""schema""".Child_View`) {
		t.Fatalf("native view DDL = %#v", view)
	}
	if viewKeys := ref("keys", "Child_View", "view"); len(viewKeys) != 0 {
		t.Fatalf("view inherited table keys: %#v", viewKeys)
	}
	name := ref("name", "child; --", "table")
	const quoted = `"odd ""schema"""."child; --"`
	if len(name) != 1 || name[0]["name"] != quoted {
		t.Fatalf("qualified name = %#v", name)
	}
	selectSQL := ref("select", "child; --", "table")
	if len(selectSQL) != 1 || selectSQL[0]["sql"] != "SELECT * FROM "+quoted+" LIMIT 200" {
		t.Fatalf("generated SELECT = %#v", selectSQL)
	}
	if reply := mustRead(t, session, selectSQL[0]["sql"]); reply.RowCount != 0 || len(reply.Columns) != 5 {
		t.Fatalf("generated SELECT could not be used: %#v", reply)
	}
	ambiguous := expectCatalog(t, session, protocol.CatalogRequest{Kind: "select", Schema: "CHOSEN DATABASE", Object: "collision", ObjectKind: "table"})
	if len(ambiguous) != 1 || ambiguous[0]["sql"] != `SELECT * FROM "CHOSEN DATABASE"."CHOSEN DATABASE"."collision" LIMIT 200` {
		t.Fatalf("ambiguous catalog-qualified SELECT = %#v", ambiguous)
	}
	_ = mustRead(t, session, ambiguous[0]["sql"])
}

func TestDuckDBNativeCatalogBrowseAndBoundaries(t *testing.T) {
	path := createCatalogFixture(t)
	session := open(t, path)
	request := protocol.CatalogRequest{Kind: "browse", Schema: fixtureCatalogSchema, Object: "parent %?", ObjectKind: "table"}
	first := requestCatalog(t, session, request)
	if first.Type != "query.result" || first.RowCount != 200 || len(first.NativeValues) != 200 ||
		*first.NativeValues[0][1].Value != "A" || *first.NativeValues[1][1].Value != "a" ||
		!strings.Contains(first.SQL, `ORDER BY "k" COLLATE "binary", "p" LIMIT 200`) {
		t.Fatalf("primary-key browse starts with wrong page: type=%s rows=%d error=%s %s", first.Type, first.RowCount, first.Category, first.Message)
	}
	request.Page = 1
	second := requestCatalog(t, session, request)
	if second.Type != "query.result" || second.RowCount != 52 || len(second.NativeValues) != 52 ||
		!strings.HasSuffix(second.SQL, " LIMIT 200 OFFSET 200") {
		t.Fatalf("stable browse continuation: type=%s rows=%d", second.Type, second.RowCount)
	}
	if *first.NativeValues[199][0].Value == *second.NativeValues[0][0].Value {
		t.Fatal("ordered browse duplicates its previous boundary")
	}
	for kind, object := range map[string]string{"table": "keyless", "view": "view_without_key"} {
		r := protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: object, ObjectKind: kind}
		if page := requestCatalog(t, session, r); page.Type != "query.result" || page.RowCount != 200 {
			t.Fatalf("first keyless page failed: %s %s", kind, page.Type)
		}
		r.Page = 1
		if page := requestCatalog(t, session, r); page.Type != "error" || !page.SQLNotExecuted || !page.Connected {
			t.Fatalf("unsupported continuation was not refused: %s %s", kind, page.Type)
		}
	}
	request.Sort = []protocol.CatalogSort{{Column: "P", Direction: "asc"}}
	if reply := requestCatalog(t, session, request); reply.Type != "error" || !reply.SQLNotExecuted {
		t.Fatal("sort using a different stored column spelling was not refused")
	}
	modified := protocol.CatalogRequest{Kind: "columns", Schema: fixtureCatalogSchema, Object: "parent %?", ObjectKind: "view"}
	if reply := requestCatalog(t, session, modified); reply.Type != "error" {
		t.Fatal("catalog accepted a mismatched object kind")
	}
	modified.Object, modified.ObjectKind = `parent %?" ; DROP TABLE keyless; --`, "table"
	if reply := requestCatalog(t, session, modified); reply.Type != "error" || !reply.Connected {
		t.Fatal("unavailable catalog identifier did not fail safely")
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if r := requestCatalog(t, session, protocol.CatalogRequest{Kind: "schemas"}); r.Category != "conflict" || r.Connected || !r.SQLNotExecuted {
		t.Fatalf("changed file retained catalog access: %#v", r)
	}
}

func TestDuckDBNativeCatalogDeduplicatesForeignKeysAndBoundsMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "foreign keys.duckdb")
	db, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	queries := []string{
		`CREATE TABLE parent (id INT PRIMARY KEY)`,
		`CREATE TABLE other_parent (id INT PRIMARY KEY)`,
		`CREATE TABLE child (id INT REFERENCES parent(id), FOREIGN KEY(id) REFERENCES parent(id))`,
		`CREATE TABLE conflicting (id INT REFERENCES parent(id), FOREIGN KEY(id) REFERENCES other_parent(id))`,
		"CREATE VIEW large_definition AS SELECT '" + strings.Repeat("a", 256<<10) + "' AS value",
	}
	for _, query := range queries {
		if _, err := db.ExecContext(t.Context(), query); err != nil {
			t.Fatalf("create duplicate catalog fixture: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	session := open(t, path)
	foreignKeys := protocol.CatalogRequest{Kind: "foreignKeys", Schema: "main", Object: "child", ObjectKind: "table"}
	if rows := expectCatalog(t, session, foreignKeys); len(rows) != 1 || rows[0]["targetTable"] != "parent" {
		t.Fatalf("duplicate identical constraints did not yield one mapping: %#v", rows)
	}
	foreignKeys.Object = "conflicting"
	if reply := requestCatalog(t, session, foreignKeys); reply.Type != "error" || !reply.Connected || len(reply.Rows) != 0 {
		t.Fatal("native name collision produced ambiguous foreign-key metadata")
	}
	definition := protocol.CatalogRequest{Kind: "definition", Schema: "main", Object: "large_definition", ObjectKind: "view"}
	if reply := requestCatalog(t, session, definition); reply.Type != "error" || reply.Category != "result" || len(reply.Rows) != 0 {
		t.Fatal("an oversized definition escaped the catalog response budget")
	}
}

func TestDuckDBNativeCatalogResolvesDeclaredCompositeAndSelfReferences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ER specimen.duckdb")
	db, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	queries := []string{
		`CREATE SCHEMA "ER odd"`,
		`CREATE SCHEMA "Other Site"`,
		`CREATE TABLE "ER odd"."Parent Record"("A" BIGINT, "B" BIGINT, PRIMARY KEY("b","a"))`,
		`CREATE TABLE "ER odd"."Child Record"("Ref A" BIGINT, "Ref B" BIGINT, FOREIGN KEY("ref b","ref a") REFERENCES "parent record"("b","a"))`,
		`CREATE TABLE "ER odd"."Thread Node"("ID" BIGINT PRIMARY KEY, "Parent" BIGINT, FOREIGN KEY("parent") REFERENCES "thread node"("id"))`,
		`CREATE TABLE "Other Site"."Child Record"("Shadow" BIGINT)`,
	}
	for _, query := range queries {
		if _, err := db.ExecContext(t.Context(), query); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	session := open(t, path)
	const schema = "ER odd"
	lookup := func(kind, object string) []map[string]string {
		return expectCatalog(t, session, protocol.CatalogRequest{Kind: kind, Schema: schema, Object: object, ObjectKind: "table"})
	}
	parent := lookup("columns", "Parent Record")
	if len(parent) != 2 || parent[0]["name"] != "A" || parent[0]["primaryKey"] != "2" || parent[0]["nullable"] != "false" ||
		parent[1]["name"] != "B" || parent[1]["primaryKey"] != "1" || parent[1]["nullable"] != "false" {
		t.Fatalf("exact native column identities and PK order = %#v", parent)
	}
	composite := lookup("foreignKeys", "Child Record")
	if len(composite) != 2 || composite[0]["name"] != composite[1]["name"] {
		t.Fatalf("expected one ordered composite FK, got %#v", composite)
	}
	want := []map[string]string{
		{"name": composite[0]["name"], "targetSchema": schema, "targetTable": "Parent Record", "sourceColumn": "Ref B", "targetColumn": "B", "position": "1"},
		{"name": composite[0]["name"], "targetSchema": schema, "targetTable": "Parent Record", "sourceColumn": "Ref A", "targetColumn": "A", "position": "2"},
	}
	if composite[0]["name"] == "" || !reflect.DeepEqual(composite, want) {
		t.Fatalf("composite FK resolution = %#v", composite)
	}
	self := lookup("foreignKeys", "Thread Node")
	if len(self) != 1 || self[0]["name"] == "" || self[0]["targetSchema"] != schema || self[0]["targetTable"] != "Thread Node" ||
		self[0]["sourceColumn"] != "Parent" || self[0]["targetColumn"] != "ID" || self[0]["position"] != "1" {
		t.Fatalf("self-reference resolution = %#v", self)
	}
	if rows := lookup("foreignKeys", "Parent Record"); len(rows) != 0 {
		t.Fatalf("an incoming reference became an outgoing key: %#v", rows)
	}
	matches := expectCatalog(t, session, protocol.CatalogRequest{Kind: "search", Schema: schema, Search: "child"})
	if len(matches) != 1 || matches[0]["schema"] != schema || matches[0]["name"] != "Child Record" {
		t.Fatalf("selected schema search escaped its namespace: %#v", matches)
	}
}
