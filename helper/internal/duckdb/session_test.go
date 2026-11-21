//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
	native "github.com/duckdb/duckdb-go/v2"
)

func fixture(t *testing.T, path, label string) {
	t.Helper()
	connector, err := native.NewConnector(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connector.Close()
	conn, err := connector.Connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stmt, err := conn.Prepare(`CREATE TABLE sample AS SELECT '` + label + `' AS label`)
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	if _, err := stmt.Exec(nil); err != nil {
		t.Fatal(err)
	}
	// A stored macro may shadow a built-in name in the selected database.
	if _, err := conn.(driver.ExecerContext).ExecContext(t.Context(), `CREATE MACRO main.current_setting(name) AS 'shadowed'`, nil); err != nil {
		t.Fatal(err)
	}
}

func connection(path string) protocol.Connection {
	return protocol.Connection{Engine: "duckdb", DuckDB: &protocol.DuckDBSettings{Path: path}, SSLMode: "disable"}
}

func createFixture(t *testing.T, label string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "chosen database.duckdb")
	fixture(t, path, label)
	return path
}

func open(t *testing.T, path string) *Session {
	t.Helper()
	physical, err := Open(t.Context(), connection(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(physical.Close)
	return physical.(*Session)
}

func query(ctx context.Context, physical *Session, sql string) protocol.Response {
	return physical.Execute(ctx, protocol.Command{Type: "execute", RequestID: "r", SessionID: "s", QueryID: "q", SQL: sql, ResultValues: protocol.NativeResultValuesFormat})
}

func mustRead(t *testing.T, physical *Session, sql string) protocol.Response {
	t.Helper()
	r := query(t.Context(), physical, sql)
	if r.Type != "query.result" {
		t.Fatalf("read returned %s %s: %s", r.Type, r.Category, r.Message)
	}
	return r
}

func TestDuckDBExactNativeRowsAndPreservedDisplayPrefix(t *testing.T) {
	physical := open(t, createFixture(t, "original"))
	r := mustRead(t, physical, `SELECT label, 18446744073709551615::UBIGINT AS u,
        '340282366920938463463374607431768211455'::UHUGEINT AS u128,
        '99999999999999999999999999999999999999999999'::BIGNUM AS big,
        '-9007199254740993.1200'::DECIMAL(38,4) AS exact, from_hex('00ff') AS bytes,
        NULL AS sql_null, '' AS empty, 'NULL' AS text_null,
		{'z': [9, NULL]::INTEGER[2], 'a': 'second'} AS nested,
        [1, 2]::INTEGER[2] AS fixed, union_value(cost := 42::INTEGER) AS tagged,
        '0a1b2c3d-4e5f-6071-8293-a4b5c6d7e8f9'::UUID AS identifier
        FROM sample`)
	if r.RowCount != 1 || len(r.NativeValues) != 1 || len(r.NativeValues[0]) != 13 || r.Truncated {
		t.Fatalf("unexpected result shape: %d %d %v", r.RowCount, len(r.NativeValues), r.Truncated)
	}
	row := r.NativeValues[0]
	for i, want := range map[int]string{0: "original", 1: "18446744073709551615", 2: "340282366920938463463374607431768211455", 3: "99999999999999999999999999999999999999999999", 4: "-9007199254740993.1200", 5: "AP8=", 7: "", 8: "NULL", 12: "0a1b2c3d-4e5f-6071-8293-a4b5c6d7e8f9"} {
		if row[i].Value == nil || *row[i].Value != want || row[i].Engine != "duckdb" || row[i].NativeType == "" {
			t.Fatalf("column %d lost its native value or type: %#v", i, row[i])
		}
	}
	if row[6].Kind != "null" || r.Rows[0][6] != nil || *r.Rows[0][7] != "" || *r.Rows[0][8] != "NULL" || row[5].Kind != "binary" || row[12].Kind != "native" {
		t.Fatal("NULL, empty text, text NULL, UUID, or bytes were conflated")
	}
	fields := row[9].Entries
	if len(fields) != 2 || *fields[0].Key.Value != "z" || fields[0].Value.Items[1].Kind != "null" || *fields[1].Key.Value != "a" ||
		*fields[1].Value.Value != "second" || row[10].Kind != "tuple" || *row[11].Entries[0].Key.Value != "cost" {
		t.Fatal("nested native type, order, or nullable item was lost")
	}
	encoded, err := json.Marshal(r)
	if err != nil || !bytes.Contains(encoded, []byte(`"engine":"duckdb"`)) {
		t.Fatalf("native wire result failed: %v", err)
	}
	truncated := mustRead(t, physical, `SELECT i FROM range(1100) tbl(i) ORDER BY i`)
	if truncated.RowCount != 1100 || truncated.DisplayedRowCount != 1000 || !truncated.Truncated || *truncated.NativeValues[999][0].Value != "999" {
		t.Fatal("bounded display did not retain the exact ordered prefix and total")
	}
}

func TestDuckDBNativeReadOnlyBoundaries(t *testing.T) {
	path := createFixture(t, "unchanged")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	physical := open(t, path)
	if err := physical.SetReadOnly(t.Context(), false); err == nil {
		t.Fatal("accepted an attempt to change its access mode")
	}
	if err := physical.SetReadOnly(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if tables := mustRead(t, physical, `SHOW TABLES`); len(tables.Rows) != 1 || *tables.Rows[0][0] != "sample" {
		t.Fatal("read-only SHOW did not report the selected database's table")
	}
	foreign := filepath.Join(t.TempDir(), "outside.csv")
	if err := os.WriteFile(foreign, []byte("value\n42\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var outside db.Result
	state := db.Query(physical.conn, `SELECT * FROM read_csv_auto('`+foreign+`')`, &outside)
	db.DestroyResult(&outside)
	if state == db.StateSuccess {
		t.Fatal("native settings allowed a direct external file read")
	}
	for label, sql := range map[string]string{
		"write":    "DELETE FROM sample",
		"batch":    "SELECT 1; SELECT 2",
		"enable":   "SET enable_external_access = true",
		"load":     "LOAD httpfs",
		"read CSV": "SELECT * FROM read_csv_auto('" + foreign + "')",
		"raw time": `SELECT '24:00:00'::TIME`,
	} {
		r := query(t.Context(), physical, sql)
		if r.Type != "error" || !r.SQLNotExecuted || !r.Connected || strings.Contains(r.Message, foreign) {
			t.Fatalf("%s crossed its read-only/type boundary: %s %s %v", label, r.Type, r.Category, r.SQLNotExecuted)
		}
	}
	result := mustRead(t, physical, `SELECT label FROM sample`)
	if *result.Rows[0][0] != "unchanged" {
		t.Fatal("refused operation modified the database")
	}
	physical.Close()
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("opening and reading changed the database file")
	}
	for _, suffix := range []string{".wal", ".tmp"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("read-only connection created a sidecar")
		}
	}
}

func TestDuckDBNativeExistingFilenameCannotBecomeOptions(t *testing.T) {
	path := createFixture(t, "selected file")
	selected := filepath.Join(filepath.Dir(path), "name?access_mode=READ_WRITE.duckdb")
	if err := os.Rename(path, selected); err != nil {
		t.Fatal(err)
	}
	if physical, err := Open(t.Context(), connection(selected)); err == nil {
		physical.Close()
		t.Fatal("an ambiguous filename reached the native database open")
	}
}

func TestDuckDBNativeIndependentOwnersCancellationAndReplacement(t *testing.T) {
	path := createFixture(t, "before")
	alias := filepath.Join(filepath.Dir(path), "alias.duckdb")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	first, second := open(t, path), open(t, alias)
	if first.conn.Ptr == second.conn.Ptr || first.identity != second.identity {
		t.Fatal("local file aliases failed to acquire independent connections on one instance")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	done := make(chan protocol.Response, 1)
	go func() { done <- query(ctx, first, `SELECT sum(i*j) FROM range(150000) a(i), range(150000) b(j)`) }()
	if *mustRead(t, second, `SELECT label FROM sample`).Rows[0][0] != "before" {
		t.Fatal("second owner did not return the original row")
	}
	select {
	case r := <-done:
		if r.Type != "error" || r.Category != "timeout" || !r.Connected {
			t.Fatalf("native timeout did not remain on the original owner: %s %s", r.Type, r.Category)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("native query did not settle after cancellation")
	}
	if *mustRead(t, first, `SELECT label FROM sample`).Rows[0][0] != "before" {
		t.Fatal("cancelled native owner was not reusable")
	}
	replacement := createFixture(t, "after")
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if next, err := Open(t.Context(), connection(path)); err == nil {
		next.Close()
		t.Fatal("replacement inherited a live instance keyed by the old path")
	}
	for _, session := range []*Session{first, second} {
		if r := query(t.Context(), session, `SELECT label FROM sample`); r.Type != "error" || r.Category != "conflict" || r.Connected || !r.SQLNotExecuted {
			t.Fatalf("a retired native file remained usable: %s %s", r.Type, r.Category)
		}
	}
	if *mustRead(t, open(t, path), `SELECT label FROM sample`).Rows[0][0] != "after" {
		t.Fatal("new native instance did not open the explicitly reselected file")
	}
}
