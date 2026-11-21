//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

func TestDuckDBWorkingCopyExplainRetainsExactMainAndWAL(t *testing.T) {
	path := backupFixture(t, true)
	before, wal := snapshotBytes(t, path), snapshotBytes(t, path+backupWAL)
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	owner := open(t, path)
	defer owner.Close()
	peer := open(t, path)
	defer peer.Close()
	witness := func() {
		t.Helper()
		_, rows, err := owner.catalogQuery(t.Context(),
			"SELECT id::BIGINT,amount::VARCHAR,system.main.hex(payload) FROM main.items ORDER BY id")
		want := [][]any{{int64(1), "9007199254740993.1200", nil}, {int64(2), "-9007199254740993.0001", "00FF"}}
		_, sequence, seqErr := owner.catalogQuery(t.Context(),
			"SELECT last_value::BIGINT FROM system.main.duckdb_sequences() WHERE sequence_name='ticket'")
		if err != nil || seqErr != nil || !reflect.DeepEqual(rows, want) || !reflect.DeepEqual(sequence, [][]any{{nil}}) {
			t.Fatal("the exact original rows or sequence changed")
		}
		remaining, err := os.ReadDir(scratch)
		if err != nil || len(remaining) != 0 {
			t.Fatal("private working-copy files remained after completion", err)
		}
	}
	run := func(ctx context.Context, sql, mode string) protocol.Response {
		t.Helper()
		request := protocol.ExplainRequest{SQL: sql, Mode: mode, DuckDBWorkingCopy: true,
			Context: &protocol.ExplainContext{DocumentID: "doc", TargetDocumentID: "doc", ProfileID: "profile",
				SessionID: "owner", TransactionStatus: "idle", RangeLength: len(sql)}}
		prepared, err := owner.PrepareExplain(request)
		if err != nil {
			t.Fatal(err)
		}
		return owner.ExecuteExplain(ctx, protocol.Command{Type: "explain.run", SessionID: "owner", QueryID: "copy",
			Explain: &request, Authorization: "assessed", PreparedExplainSQL: prepared.Preview.SQL})
	}
	const table = `"source"."main"."items"`
	for _, item := range []struct{ kind, sql string }{
		{"insert", "INSERT INTO " + table + " VALUES (9,nextval('ticket'),from_hex(''))"},
		{"update", "UPDATE " + table + " SET amount=-42.2500,payload=NULL WHERE id=2 RETURNING id"},
		{"delete", "DELETE FROM " + table + " WHERE id=2"},
		{"insertCTE", "WITH changed AS (INSERT INTO " + table + " (id,amount,payload) " +
			"VALUES (9,nextval('ticket'),from_hex('')), (10,-42.2500,NULL) RETURNING *) SELECT * FROM changed"},
	} {
		for _, mode := range []string{"plan", "analyze"} {
			response := run(t.Context(), item.sql, mode)
			if response.Type != "explain.result" || response.Explain == nil ||
				response.Explain.DuckDBWorkingCopy != item.kind || response.Explain.Mode != mode ||
				response.Explain.Status != "tree" || !response.Explain.Valid() ||
				!response.SQLCompleted || response.SQLNotExecuted || response.OutcomeUnknown || response.TransactionStatus != "idle" {
				t.Fatalf("unexpected working-copy %s terminal: %s %s", mode, response.Type, response.Message)
			}
			witness()
		}
	}

	cte := "WITH added AS (INSERT INTO " + table + " (id,amount,payload) " +
		"VALUES (9,nextval('ticket'),from_hex('')), (10,-42.2500,NULL) RETURNING *) SELECT * FROM added"
	for _, mode := range []string{"plan", "analyze"} {
		if err := owner.withExplainWorkingCopy(t.Context(), func(conn db.Connection, verify func() error) error {
			if !workingCopyNativeDML(conn, cte, "insertCTE") || workingCopyNativeDML(conn, cte, "insert") {
				t.Fatal("the native outer SELECT was confused with direct INSERT")
			}
			prefix := "EXPLAIN (FORMAT JSON)\n"
			var want [][]any
			var sequence any
			if mode == "analyze" {
				prefix = "EXPLAIN (ANALYZE, FORMAT JSON)\n"
				want = [][]any{{int64(9), "17.0000", ""}, {int64(10), "-42.2500", nil}}
				sequence = int64(17)
			}
			result, ack, err := collectDuckDBExplain(t.Context(), conn, prefix+cte, mode, nil, verify)
			if err != nil || !ack.completed || result.Limited {
				t.Fatal("the disposable engine did not acknowledge the exact CTE", mode, err)
			}
			clone := &Session{conn: conn}
			_, rows, err := clone.catalogQuery(t.Context(), "SELECT id::BIGINT,amount::VARCHAR,system.main.hex(payload) FROM main.items WHERE id>=9 ORDER BY id")
			_, sequences, seqErr := clone.catalogQuery(t.Context(),
				"SELECT last_value::BIGINT FROM system.main.duckdb_sequences() WHERE sequence_name='ticket'")
			if err != nil || seqErr != nil || !reflect.DeepEqual(rows, want) || !reflect.DeepEqual(sequences, [][]any{{sequence}}) {
				t.Fatal("working-copy CTE changed the wrong disposable rows or sequence", mode, rows, sequences, err, seqErr)
			}
			return nil
		}); err != nil {
			t.Fatal("private CTE proof failed to roll back and clean up", err)
		}
		witness()
	}

	duplicate := run(t.Context(), "INSERT INTO "+table+" VALUES (2,nextval('ticket'),NULL)", "analyze")
	if duplicate.Type != "error" || duplicate.SQLCompleted || duplicate.SQLNotExecuted || duplicate.OutcomeUnknown || !duplicate.Connected {
		t.Fatal("native cloned DML failure lost its read-only origin")
	}
	witness()
	external := filepath.Join(filepath.Dir(path), "unselected.txt")
	if err := os.WriteFile(external, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"plan", "analyze"} {
		refused := run(t.Context(), "INSERT INTO "+table+" SELECT 10,1,encode(content) FROM read_text("+logicalLiteral(external)+")", mode)
		if refused.Type != "error" || !refused.SQLNotExecuted || !refused.Connected || refused.OutcomeUnknown {
			t.Fatal("unselected file access acquired native authority")
		}
		witness()
	}

	destination := filepath.Join(scratch, "blocked.duckdb")
	if err := owner.PhysicalBackup(t.Context(), destination); !errors.Is(err, errBackupOwner) {
		t.Fatal("a shared source owner acquired a physical backup", err)
	}
	mustNotExist(t, destination)
	if err := owner.withExplainWorkingCopy(t.Context(), func(_ db.Connection, verify func() error) error {
		if _, release, err := peer.reserveSnapshotOwner(false); !errors.Is(err, errWorkingCopyOwner) {
			if release != nil {
				release()
			}
			t.Fatal("a second same-file working copy acquired the held snapshot reservation", err)
		}
		_, read, err := peer.catalogQuery(t.Context(), "SELECT count(*)::BIGINT FROM main.items")
		if err != nil || !reflect.DeepEqual(read, [][]any{{int64(2)}}) {
			t.Fatal("a sibling read-only owner was blocked by the snapshot", err)
		}
		writer := connection(path)
		writer.DuckDB.ReviewedWrites = true
		writer.Policy = &protocol.ExecutionPolicy{Environment: "development"}
		if opened, err := Open(t.Context(), writer); err == nil {
			opened.Close()
			t.Fatal("a same-process writable owner joined the active snapshot")
		}
		assertBackupWriterExcluded(t, path)
		peer.Close()
		return verify()
	}); err != nil {
		t.Fatal("the original copy lease did not survive its readonly sibling disconnect", err)
	}
	witness()

	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	cancelled := run(ctx, "UPDATE "+table+" SET amount=(SELECT sum(a.i::HUGEINT*b.i) FROM range(150000) a(i),range(150000) b(i)) WHERE id=2", "analyze")
	if cancelled.Type != "error" || cancelled.Category != "timeout" || !cancelled.Connected || cancelled.OutcomeUnknown {
		t.Fatal("copy cancellation failed to preserve the original owner", cancelled.Type, cancelled.Category)
	}
	witness()
	assertBackupWriterExcluded(t, path)
	owner.Close()
	if !bytes.Equal(before, snapshotBytes(t, path)) || !bytes.Equal(wal, snapshotBytes(t, path+backupWAL)) {
		t.Fatal("the original DuckDB data or WAL bytes changed")
	}
}

func TestDuckDBWorkingCopyExplainRefusesReplacedOriginal(t *testing.T) {
	path := backupFixture(t, false)
	before := snapshotBytes(t, path)
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	owner := open(t, path)
	defer owner.Close()

	const sql = "DELETE FROM main.items WHERE id=1"
	request := protocol.ExplainRequest{SQL: sql, Mode: "analyze", DuckDBWorkingCopy: true,
		Context: &protocol.ExplainContext{DocumentID: "doc", TargetDocumentID: "doc", ProfileID: "profile",
			SessionID: "owner", TransactionStatus: "idle", RangeLength: len(sql)}}
	prepared, err := owner.PrepareExplain(request)
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(filepath.Dir(path), "moved.duckdb")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	response := owner.ExecuteExplain(t.Context(), protocol.Command{Type: "explain.run", SessionID: "owner", QueryID: "copy",
		Explain: &request, Authorization: "assessed", PreparedExplainSQL: prepared.Preview.SQL})
	if response.Type != "error" || response.Category != "conflict" || !response.SQLNotExecuted ||
		response.Connected || response.OutcomeUnknown {
		t.Fatal("working-copy admission authorized a byte-identical replacement inode", response.Type, response.Category)
	}
	if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 ||
		!bytes.Equal(before, snapshotBytes(t, path)) || !bytes.Equal(before, snapshotBytes(t, moved)) {
		t.Fatal("working-copy refusal changed or staged one of the source files", err)
	}
}
