//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/protocol"
)

func seedTransferSource(t *testing.T, path string, sqls ...string) {
	t.Helper()
	db, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range sqls {
		if _, err := db.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func openTransferSource(t *testing.T, path string) *Session {
	t.Helper()
	settings := connection(path)
	settings.Policy = &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: true}
	owner, err := OpenTransferSource(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	return owner.(*Session)
}

func TestDuckDBTransferSourceReopensAndCapturesExactNativeValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source file.duckdb")
	seedTransferSource(t, path, `CREATE SCHEMA "quoted schema"`,
		`CREATE TABLE "quoted schema"."q""table" ("big" BIGINT NOT NULL, amount DECIMAL(38,18), data BLOB, note VARCHAR)`,
		`INSERT INTO "quoted schema"."q""table" VALUES
			(-9223372036854775808, '12345678901234567890.123456789012345678', from_hex('0000FF'), 'NULL'),
			(9223372036854775807, NULL, from_hex(''), ''),
			(42, NULL, NULL, NULL), (42, NULL, NULL, NULL)`)
	const schema, table = "quoted schema", `q"table`
	first := openTransferSource(t, path)
	description, err := first.TransferDescribe(t.Context(), schema, table)
	first.Close()
	if err != nil || len(description.Digest) != 64 {
		t.Fatalf("describe persistent source: %v", err)
	}
	wantColumns := []protocol.TransferColumn{
		{SourceIndex: 0, Name: "big", Type: "integer"},
		{SourceIndex: 1, Name: "amount", Type: "decimal", Nullable: true, Precision: 38, Scale: 18},
		{SourceIndex: 2, Name: "data", Type: "binary", Nullable: true},
		{SourceIndex: 3, Name: "note", Type: "text", Nullable: true},
	}
	if !reflect.DeepEqual(description.Columns, wantColumns) {
		t.Fatalf("native columns = %#v", description.Columns)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	second := openTransferSource(t, path)
	rows := map[string]int{}
	got, err := second.TransferCapture(t.Context(), schema, table, description.Digest, func(row []protocol.CellValue) error {
		flat := []any{}
		for _, value := range row {
			if value.Value == nil {
				flat = append(flat, value.Kind)
			} else {
				flat = append(flat, value.Kind, *value.Value)
			}
		}
		rows[dt.Digest(flat)]++
		return nil
	})
	second.Close()
	if err != nil || got.Digest != description.Digest {
		t.Fatalf("capture on independent physical reopen: %v", err)
	}
	wantRows := map[string]int{
		dt.Digest([]any{"text", "-9223372036854775808", "text", "12345678901234567890.123456789012345678", "binary", "AAD/", "text", "NULL"}): 1,
		dt.Digest([]any{"text", "9223372036854775807", "null", "binary", "", "text", ""}):                                                     1,
		dt.Digest([]any{"text", "42", "null", "null", "null"}):                                                                                2,
	}
	if !reflect.DeepEqual(rows, wantRows) {
		t.Fatal("native numeric, BLOB, empty, NULL or duplicate values changed")
	}
	after, err := os.ReadFile(path)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("source file content changed")
	}
}

func TestDuckDBTransferSourceRejectsSameShapeRecreationAndFileReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.duckdb")
	const ddl = `CREATE TABLE source(id BIGINT)`
	seedTransferSource(t, path, ddl)
	first := openTransferSource(t, path)
	description, err := first.TransferDescribe(t.Context(), "main", "source")
	first.Close()
	if err != nil {
		t.Fatal(err)
	}
	seedTransferSource(t, path, `DROP TABLE source`, ddl, `INSERT INTO source VALUES(5)`)
	second := openTransferSource(t, path)
	consumer := func([]protocol.CellValue) error { t.Fatal("changed source reached value capture"); return nil }
	if _, err := second.TransferCapture(t.Context(), "main", "source", description.Digest, consumer); !errors.Is(err, dt.ErrChanged) {
		t.Fatalf("same-shape replacement: %v", err)
	}
	current, err := second.TransferDescribe(t.Context(), "main", "source")
	second.Close()
	if err != nil || current.Digest == description.Digest {
		t.Fatal("missing replacement evidence")
	}
	replacement := filepath.Join(t.TempDir(), "replacement.duckdb")
	seedTransferSource(t, replacement, ddl, `INSERT INTO source VALUES(5)`)
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	third := openTransferSource(t, path)
	if _, err := third.TransferCapture(t.Context(), "main", "source", current.Digest, consumer); !errors.Is(err, dt.ErrChanged) {
		t.Fatalf("same-path file replacement: %v", err)
	}
}

func TestDuckDBTransferSourceCancellationAndRestrictedScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.duckdb")
	seedTransferSource(t, path, `CREATE TABLE allowed AS SELECT i::BIGINT id FROM range(3000) tbl(i)`,
		`CREATE VIEW view_source AS SELECT * FROM allowed`,
		`CREATE TABLE generated_source(id BIGINT, doubled AS(id+id))`,
		`CREATE TABLE other_type(id HUGEINT)`)
	ordinary := open(t, path)
	if _, err := ordinary.TransferDescribe(t.Context(), "main", "allowed"); !errors.Is(err, dt.ErrInvalid) {
		t.Fatal("unverified ordinary SQL owner was admitted")
	}
	ordinary.Close()
	owner := openTransferSource(t, path)
	for _, target := range []string{"view_source", "generated_source", "other_type", "ALLOWED"} {
		if _, err := owner.TransferDescribe(t.Context(), "main", target); !errors.Is(err, dt.ErrInvalid) {
			t.Fatalf("invalid source was admitted: %v", err)
		}
	}
	description, err := owner.TransferDescribe(t.Context(), "main", "allowed")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rows := 0
	_, err = owner.TransferCapture(ctx, "main", "allowed", description.Digest, func([]protocol.CellValue) error {
		rows++
		cancel()
		return nil
	})
	if rows != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel retained a success: %d, %v", rows, err)
	}
	if again, err := owner.TransferDescribe(t.Context(), "main", "allowed"); err != nil || again.Digest != description.Digest {
		t.Fatal("cancel did not settle original native owner")
	}
}
