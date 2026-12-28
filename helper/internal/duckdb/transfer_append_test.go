//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/protocol"
)

func appendOwner(t *testing.T, path string, preview bool) *transferTarget {
	t.Helper()
	c := connection(path)
	c.DuckDB.ReviewedWrites = true
	c.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	owner, err := OpenTransferTarget(t.Context(), c, preview)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	return owner.(*transferTarget)
}

func appendCells(rows ...[]protocol.CellValue) dt.RowReader {
	i := 0
	return func() ([]protocol.CellValue, error) {
		if i >= len(rows) {
			return nil, io.EOF
		}
		i++
		return rows[i-1], nil
	}
}

func appendText(value string) protocol.CellValue {
	return protocol.CellValue{Kind: "text", Value: &value}
}

func TestDuckDBTransferAppendExactCompositeKeyAndIntegerRange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "append owner.duckdb")
	seedTransferSource(t, path, `CREATE TABLE "q""table" ("id" INTEGER, code VARCHAR, "value" DECIMAL(38,9), payload BLOB, PRIMARY KEY(code,id))`,
		`INSERT INTO "q""table" VALUES (1,'é',1.25,from_hex('00ff'))`)
	ctx := t.Context()
	name := `q"table`
	before, _ := os.ReadFile(path)
	reader := appendOwner(t, path, true)
	review, err := reader.TransferAppendPreview(ctx, "main", name)
	if err != nil || !review.Target.Valid() || review.Target.Rows != 1 || !slices.Equal(review.Target.PrimaryKey, []int{1, 0}) ||
		review.SQL != `INSERT INTO "append owner"."main"."q""table" ("id", "code", "value", "payload") VALUES (CAST(? AS INTEGER), CAST(? AS VARCHAR), CAST(? AS DECIMAL(38,9)), system.main.from_base64(CAST(? AS VARCHAR)));` {
		t.Fatal("existing table or column order not recognized", err)
	}
	target := review.Target
	if _, err := reader.TransferAppendApply(ctx, "main", name, target.Digest, target.Columns, appendCells(), nil); !errors.Is(err, dt.ErrInvalid) {
		t.Fatal("the read owner accepted a write")
	}
	null := protocol.CellValue{Kind: "null"}
	row := func(id, key string) []protocol.CellValue {
		return []protocol.CellValue{appendText(id), appendText(key), null, null}
	}
	if err := review.CheckRow(row("1", "é")); !errors.Is(err, dt.ErrAppendConflict) {
		t.Fatal("existing composite key did not conflict", err)
	}
	if err := review.CheckRow(row("1", "e\u0301")); err != nil {
		t.Fatal("byte-distinct key refused", err)
	}
	if err := review.CheckRow(row("1", "e\u0301")); !errors.Is(err, dt.ErrAppendConflict) {
		t.Fatal("incoming duplicate did not conflict", err)
	}
	if err := review.CheckRow(row("2147483648", "a")); !errors.Is(err, dt.ErrInvalid) {
		t.Fatal("INTEGER overflow reached native cast", err)
	}
	reader.Close()
	if after, err := os.ReadFile(path); err != nil || !slices.Equal(before, after) {
		t.Fatal("append preview changed the original file", err)
	}
	writer := appendOwner(t, path, false)
	if _, err := writer.TransferAppendPreview(ctx, "main", name); !errors.Is(err, dt.ErrInvalid) {
		t.Fatal("write owner supplied an append review")
	}
	wrong := slices.Clone(target.Columns)
	wrong[2].Scale = 8
	if _, err := writer.TransferAppendApply(ctx, "main", name, target.Digest, wrong, appendCells(row("2", "a")), nil); !errors.Is(err, dt.ErrAppendChanged) {
		t.Fatal("changed scale reached the destination", err)
	}
	out, err := writer.TransferAppendApply(ctx, "main", name, target.Digest, target.Columns,
		appendCells(row("1", "e\u0301"), row("-2147483648", ""), row("2147483647", "NULL")), nil)
	writer.Close()
	if err != nil || out.Rows != 3 || out.TableCreated || out.OutcomeUnknown {
		t.Fatal("exact native append refused", out, err)
	}
	fresh := openTransferSource(t, path)
	_, rows, err := fresh.catalogQuery(ctx, `SELECT id::BIGINT,code FROM "q""table" ORDER BY id,code COLLATE "binary"`)
	if err != nil || !reflect.DeepEqual(rows, [][]any{{int64(-2147483648), ""}, {int64(1), "e\u0301"}, {int64(1), "é"}, {int64(2147483647), "NULL"}}) {
		t.Fatal("native data changed or was lost", err)
	}
}

func TestDuckDBTransferAppendStaleConflictRollbackAndLostCommit(t *testing.T) {
	for _, scenario := range []string{"changed rows", "replaced file", "duplicate key", "cancel after writes", "lost commit"} {
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "existing.duckdb")
			create := `CREATE TABLE ledger(id INTEGER PRIMARY KEY,note VARCHAR)`
			insert := `INSERT INTO ledger VALUES(1,'original')`
			seedTransferSource(t, path, create, insert)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reader := appendOwner(t, path, true)
			review, err := reader.TransferAppendPreview(ctx, "main", "ledger")
			reader.Close()
			if err != nil {
				t.Fatal(err)
			}
			target := review.Target
			switch scenario {
			case "changed rows":
				seedTransferSource(t, path, `UPDATE ledger SET note='changed'`)
			case "replaced file":
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
				seedTransferSource(t, path, create, insert)
			}
			writer := appendOwner(t, path, false)
			rows := [][]protocol.CellValue{{appendText("2"), appendText("second")}}
			if scenario == "duplicate key" {
				rows = append(rows, []protocol.CellValue{appendText("01"), appendText("copy")})
			}
			if scenario == "cancel after writes" {
				for i := 3; i < 1004; i++ {
					rows = append(rows, []protocol.CellValue{appendText(strconv.Itoa(i)), appendText("cancel")})
				}
			}
			cancelled, rolledBack, committed := false, false, false
			result, err := writer.applyTransferPlan(ctx, "main", "ledger", target.Digest, target.Columns, appendCells(rows...), func(n int64) {
				if n == 1000 {
					cancelled = true
					cancel()
				}
			}, true, func(command reviewedTxCommand) bool {
				rolledBack = rolledBack || command == reviewedRollbackCommand
				committed = committed || command == reviewedCommitCommand
				return scenario == "lost commit" && command == reviewedCommitCommand
			})
			if err == nil || result.TableCreated || result.Rows != 0 || result.OutcomeUnknown != (scenario == "lost commit") || committed != (scenario == "lost commit") {
				t.Fatal("unconfirmed append gained a known success", result, err)
			}
			if scenario == "lost commit" && writer.conn.Ptr != nil {
				t.Fatal("lost commit did not retire the native writer")
			}
			writer.Close()
			switch scenario {
			case "duplicate key":
				if !errors.Is(err, dt.ErrAppendConflict) || !rolledBack {
					t.Fatal("canonical duplicate was not rejected", err)
				}
			case "cancel after writes":
				if !errors.Is(err, context.Canceled) || !cancelled || !rolledBack {
					t.Fatal("interrupted batch did not roll back", err)
				}
			case "changed rows", "replaced file":
				if !errors.Is(err, dt.ErrAppendChanged) {
					t.Fatal("stale snapshot reached append", err)
				}
			}
			fresh := openTransferSource(t, path)
			_, observed, err := fresh.catalogQuery(t.Context(), "SELECT id::BIGINT,note FROM ledger ORDER BY id")
			want := [][]any{{int64(1), "original"}}
			if scenario == "changed rows" {
				want[0][1] = "changed"
			}
			if scenario == "lost commit" {
				want = append(want, []any{int64(2), "second"})
			}
			if err != nil || !reflect.DeepEqual(observed, want) {
				t.Fatal("original table or durable row count changed unexpectedly", err)
			}
		})
	}
}

func TestDuckDBTransferAppendDeclinesUnsafeShapes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unsupported.duckdb")
	seedTransferSource(t, path, `CREATE TABLE base(id BIGINT PRIMARY KEY)`,
		`CREATE TABLE dependent(id BIGINT REFERENCES base(id))`,
		`CREATE TABLE generated_value(id BIGINT, derived AS(id+1))`,
		`CREATE TABLE defaulted(id BIGINT DEFAULT 0)`,
		`CREATE TABLE checked(id INTEGER CHECK(id>0))`,
		`CREATE TABLE collated(note VARCHAR COLLATE NOCASE)`,
		`CREATE TABLE constrained(id INTEGER UNIQUE)`,
		`CREATE TABLE indexed(id INTEGER)`, `CREATE INDEX idx ON indexed(id)`,
		`CREATE TABLE unsupported(id DOUBLE)`,
		`CREATE VIEW exposed AS SELECT * FROM base`,
		`CREATE TABLE oversized AS SELECT * FROM system.main.range(10001)`)
	reader := appendOwner(t, path, true)
	for _, table := range []string{"missing", "base", "dependent", "generated_value", "defaulted", "checked", "collated", "constrained", "indexed", "unsupported", "exposed", "oversized"} {
		if _, err := reader.TransferAppendPreview(t.Context(), "main", table); err == nil {
			t.Fatal("unsupported append destination was admitted", table)
		}
	}
}
