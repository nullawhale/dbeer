//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/protocol"
)

func TestDuckDBTransferTargetRefusesWALBeforeOpening(t *testing.T) {
	for _, suffix := range []string{backupWAL, backupCheckpoint} {
		path := backupFixture(t, true)
		if suffix != backupWAL {
			if err := os.Rename(path+backupWAL, path+suffix); err != nil {
				t.Fatal(err)
			}
		}
		main, journal := snapshotBytes(t, path), snapshotBytes(t, path+suffix)
		settings := connection(path)
		settings.DuckDB.ReviewedWrites = true
		settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
		for _, readOnly := range []bool{true, false} {
			if owner, err := OpenTransferTarget(t.Context(), settings, readOnly); !errors.Is(err, dt.ErrChanged) || owner != nil {
				t.Fatal("transfer opened a file with pending recovery")
			}
			if !bytes.Equal(main, snapshotBytes(t, path)) || !bytes.Equal(journal, snapshotBytes(t, path+suffix)) {
				t.Fatal("refusal changed the database or journal")
			}
		}
	}
}

func TestDuckDBTransferTargetExactAndRetainsUnknown(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "transfer target.duckdb")
	if err := Create(ctx, path); err != nil {
		t.Fatal(err)
	}
	settings := connection(path)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	columns := []protocol.TransferColumn{
		{Name: "Row key", SourceIndex: 0, Type: "integer"},
		{Name: "amount", SourceIndex: 1, Type: "decimal", Precision: 38, Scale: 9, Nullable: true},
		{Name: "text", SourceIndex: 2, Type: "text", Nullable: true},
		{Name: "bytes", SourceIndex: 3, Type: "binary", Nullable: true},
		{Name: "active", SourceIndex: 4, Type: "boolean", Nullable: true},
	}
	cell := func(kind, value string) protocol.CellValue { return protocol.CellValue{Kind: kind, Value: &value} }
	null := protocol.CellValue{Kind: "null"}
	rows := [][]protocol.CellValue{
		{cell("text", "-9223372036854775808"), cell("text", "12345678901234567890123456789.012345678"), cell("text", "é"), cell("binary", "AP8="), cell("text", "1")},
		{cell("text", "0"), null, cell("text", ""), cell("binary", ""), cell("text", "f")},
		{cell("text", "9223372036854775807"), cell("text", "-1.12"), null, null, null},
		{cell("text", "0"), null, cell("text", ""), cell("binary", ""), cell("text", "0")},
	}
	input := func() dt.RowReader {
		i := 0
		return func() ([]protocol.CellValue, error) {
			if i == len(rows) {
				return nil, io.EOF
			}
			i++
			return rows[i-1], nil
		}
	}
	preview := func(name string) string {
		t.Helper()
		session, err := OpenTransferTarget(ctx, settings, true)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		ddl, identity, err := session.(dt.Target).TransferPreview(ctx, "main", name, columns)
		if err != nil || identity == "" || ddl == "" {
			t.Fatal("preflight did not identify an unused destination", err)
		}
		if _, err := session.(dt.Target).TransferApply(ctx, "main", name, identity, columns, input(), nil); !errors.Is(err, dt.ErrInvalid) {
			t.Fatal("the preview owner admitted writes", err)
		}
		return identity
	}
	openWriter := func() *transferTarget {
		t.Helper()
		session, err := OpenTransferTarget(ctx, settings, false)
		if err != nil {
			t.Fatal(err)
		}
		return session.(*transferTarget)
	}
	name := `Copied "rows"`
	identity := preview(name)
	after, err := os.ReadFile(path)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("preview changed the selected target", err)
	}
	writer := openWriter()
	for _, invalid := range []string{"", "NULL", "2", "yes"} {
		rows[0][4] = cell("text", invalid)
		if _, err := writer.TransferApply(ctx, "main", name, identity, columns, input(), nil); !errors.Is(err, dt.ErrInvalid) {
			t.Fatal("invalid boolean spelling reached the native write", err)
		}
	}
	rows[0][4] = cell("text", "1")
	out, err := writer.TransferApply(ctx, "main", name, identity, columns, input(), nil)
	writer.Close()
	if err != nil || !out.TableCreated || out.OutcomeUnknown || out.Rows != 4 {
		t.Fatalf("wrong exact apply outcome: %+v (%v)", out, err)
	}
	newID := preview("lost acknowledgement")
	lost := openWriter()
	out, err = lost.applyTransfer(ctx, "main", "lost acknowledgement", newID, columns, input(), nil,
		func(command reviewedTxCommand) bool { return command == reviewedCommitCommand })
	lost.Close()
	if err == nil || out.TableCreated || !out.OutcomeUnknown {
		t.Fatalf("lost COMMIT reported as known: %+v (%v)", out, err)
	}
	reader, err := Open(ctx, connection(path))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	for _, table := range []string{name, "lost acknowledgement"} {
		_, counts, err := reader.(*Session).catalogQuery(ctx, "SELECT count(*), count(active), count(*) FILTER (WHERE active) FROM main."+quoteCatalogIdentifier(table))
		if err != nil || !reflect.DeepEqual(counts, [][]any{{int64(4), int64(3), int64(1)}}) {
			t.Fatal("native reopen disagreed with the original transaction", err)
		}
	}
}

func TestDuckDBTransferTargetDriftAndCancelledCaptureNeverCreate(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "drift.duckdb")
	if err := Create(ctx, path); err != nil {
		t.Fatal(err)
	}
	settings := connection(path)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	columns := []protocol.TransferColumn{{Name: "id", SourceIndex: 0, Type: "integer"}}
	read, err := OpenTransferTarget(ctx, settings, true)
	if err != nil {
		t.Fatal(err)
	}
	_, identity, err := read.(dt.Target).TransferPreview(ctx, "main", "never_created", columns)
	read.Close()
	if err != nil {
		t.Fatal(err)
	}
	write, err := OpenTransferTarget(ctx, settings, false)
	if err != nil {
		t.Fatal(err)
	}
	defer write.Close()
	writer := write.(dt.Target)
	out, err := writer.TransferApply(ctx, "main", "different_name", identity, columns, func() ([]protocol.CellValue, error) {
		t.Fatal("mismatched absence identity consumed staged data")
		return nil, io.EOF
	}, nil)
	if !errors.Is(err, dt.ErrChanged) || out.TableCreated || out.OutcomeUnknown {
		t.Fatal("changed destination was accepted", err)
	}
	running, cancel := context.WithCancel(ctx)
	out, err = writer.TransferApply(running, "main", "never_created", identity, columns, func() ([]protocol.CellValue, error) {
		cancel()
		return nil, context.Canceled
	}, nil)
	if !errors.Is(err, context.Canceled) || out.TableCreated || out.OutcomeUnknown {
		t.Fatal("cancelled destination capture was treated as a write", err)
	}

	writing, stopWriting := context.WithCancel(ctx)
	defer stopWriting()
	rows := 0
	value := "1"
	out, err = writer.TransferApply(writing, "main", "never_created", identity, columns, func() ([]protocol.CellValue, error) {
		if rows == 1001 {
			return nil, io.EOF
		}
		rows++
		return []protocol.CellValue{{Kind: "text", Value: &value}}, nil
	}, func(count int64) {
		if count == 1000 {
			stopWriting()
		}
	})
	if !errors.Is(err, context.Canceled) || out.TableCreated || out.OutcomeUnknown {
		t.Fatal("cancelled native insert was treated as a durable transfer", err)
	}
	_, counts, err := write.(*transferTarget).catalogQuery(ctx,
		"SELECT count(*) FROM system.main.duckdb_tables() WHERE schema_name='main' AND table_name='never_created'")
	if err != nil || !reflect.DeepEqual(counts, [][]any{{int64(0)}}) {
		t.Fatal("cancelled native transfer did not roll back the new table and rows", err)
	}
}
