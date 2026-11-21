//go:build cgo && darwin && arm64

package duckdb

import (
	"database/sql"
	"path/filepath"
	"testing"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

func TestDuckDBWritableProfileKeepsOrdinaryReadsNativelyReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "managed.duckdb")
	fixture, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	backupFixtureExec(t, fixture, "CREATE TABLE sample(id BIGINT PRIMARY KEY, v BIGINT)",
		"INSERT INTO sample VALUES(1, 7)", "CREATE SEQUENCE counter START 10",
		"CREATE MACRO main.lower(a) AS nextval('counter')", "CHECKPOINT")
	if err := fixture.Close(); err != nil {
		t.Fatal(err)
	}
	settings := connection(path)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development", ReadOnly: false}
	physical, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	owner := physical.(*Session)
	t.Cleanup(owner.Close)
	second, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	peer := second.(*Session)
	t.Cleanup(peer.Close)
	if !owner.managedWrites || owner.managedChangesIdentity == "" ||
		owner.managedChangesIdentity != peer.managedChangesIdentity ||
		owner.conn.Ptr == peer.conn.Ptr || owner.SetReadOnly(t.Context(), true) == nil {
		t.Fatal("writable local mode or physical session identity was not retained")
	}
	if prior, err := Open(t.Context(), connection(path)); err == nil {
		prior.Close()
		t.Fatal("same file admitted mixed native access modes")
	}
	if r := query(t.Context(), owner, "SELECT lower('source')"); r.Type != "error" || !r.Connected {
		t.Fatal("native read-only transaction allowed a stored macro to advance a sequence")
	}
	var state db.Result
	defer db.DestroyResult(&state)
	if db.Query(peer.conn, `SELECT count(*) FROM system.main.duckdb_sequences() WHERE sequence_name='counter' AND last_value IS NULL`, &state) != db.StateSuccess ||
		db.ValueInt64(&state, 0, 0) != 1 {
		t.Fatal("normal SQL read advanced persistent state")
	}
	if r := mustRead(t, owner, "SELECT v FROM sample"); *r.Rows[0][0] != "7" {
		t.Fatal("a refused readonly operation poisoned the original writable owner")
	}
}
