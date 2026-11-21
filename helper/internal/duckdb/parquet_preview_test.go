//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
	"golang.org/x/sys/unix"
)

func parquetFixtureDirectory(t *testing.T) string {
	t.Helper()
	base, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	directory, err := os.MkdirTemp(base, "parquet-fixture-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	return directory
}

func parquetFixture(t *testing.T, path string, rows int) {
	t.Helper()
	err := withLogicalNativeOwner(t.Context(), nil, []string{path}, func(conn db.Connection) error {
		return logicalNativeExec(t.Context(), conn, `COPY (SELECT i::BIGINT AS id,
			(-9007199254740993.0001)::DECIMAL(38,4) AS amount,
			CASE WHEN i=0 THEN from_hex('00ff') ELSE NULL END AS bytes, CASE WHEN i=0 THEN 'NULL' ELSE '' END AS text,
			TIMESTAMP_NS '2024-02-29 12:34:56.123456789' AS at FROM range(`+fmt.Sprint(rows)+`) tbl(i)) TO `+logicalLiteral(path)+` (FORMAT PARQUET)`)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func parquetPick(t *testing.T, path string) parquetSelection {
	t.Helper()
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		t.Fatal(err)
	}
	return parquetSelection{Path: path, Identity: fileIdentity{device: stat.Dev, inode: stat.Ino}}
}

func TestParquetPreviewExactNativeValuesAndBoundedPrefix(t *testing.T) {
	root := parquetFixtureDirectory(t)
	scratch := filepath.Join(root, "private")
	if err := os.Mkdir(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, rows := range []int{0, 100, 101, 1_000} {
		t.Run(fmt.Sprint(rows), func(t *testing.T) {
			path := filepath.Join(root, fmt.Sprintf("selected 'file' %d.parquet", rows))
			parquetFixture(t, path, rows)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			preview, err := previewSelectedParquet(t.Context(), parquetPick(t, path), scratch)
			if err != nil || len(preview.Columns) != 5 || len(preview.Rows) != min(rows, 100) || preview.HasMore != (rows > 100) ||
				!protocol.NativeMatrixValid(preview.NativeValues, min(rows, 100), 5) {
				t.Fatalf("row prefix or typed output is wrong: %v rows=%d cols=%d more=%t", err, len(preview.Rows), len(preview.Columns), preview.HasMore)
			}
			if rows > 0 {
				first, second := preview.NativeValues[0], preview.NativeValues[1]
				if *first[0].Value != "0" || first[1].NativeType != "DECIMAL(38,4)" || *first[1].Value != "-9007199254740993.0001" ||
					first[2].Kind != "binary" || *first[2].Value != "AP8=" || *first[3].Value != "NULL" ||
					first[4].NativeType != "TIMESTAMP_NS" || !strings.HasSuffix(*first[4].Value, ".123456789") ||
					second[2].Kind != "null" || preview.Rows[1][2] != nil || *second[3].Value != "" {
					t.Fatalf("native value changed: timestamp type=%s", first[4].NativeType)
				}
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("selected file contents changed")
			}
			remaining, err := os.ReadDir(scratch)
			if err != nil || len(remaining) != 0 {
				t.Fatal("private scratch was not cleaned")
			}
		})
	}
}

func TestParquetPreviewRejectsUnboundAndNonregularFiles(t *testing.T) {
	root := parquetFixtureDirectory(t)
	path := filepath.Join(root, "selected.parquet")
	parquetFixture(t, path, 2)
	choice := parquetPick(t, path)
	alias := filepath.Join(root, "symlink.parquet")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	hard := filepath.Join(root, "hard.parquet")
	if err := os.Link(path, hard); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []string{path, alias, hard} {
		if _, err := previewSelectedParquet(t.Context(), parquetPick(t, candidate), root); !errors.Is(err, errParquetSelection) {
			t.Fatalf("symlink or hard link was not refused: %v", err)
		}
	}
	if err := os.Remove(hard); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatal(err)
	}
	parquetFixture(t, path, 3)
	glob := parquetSelection{Path: filepath.Join(root, "*.parquet"), Identity: choice.Identity}
	fifo := filepath.Join(root, "pipe.parquet")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, selected := range []parquetSelection{choice, glob, parquetPick(t, fifo)} {
		if _, err := previewSelectedParquet(t.Context(), selected, root); !errors.Is(err, errParquetSelection) {
			t.Fatalf("stale, glob or nonregular selection was not refused: %v", err)
		}
	}
}

func TestParquetPreviewLiteralFilenameAndOnlyPrivateNativePath(t *testing.T) {
	root := parquetFixtureDirectory(t)
	path, neighbor := filepath.Join(root, "selected.parquet"), filepath.Join(root, "neighbor.parquet")
	parquetFixture(t, path, 2)
	parquetFixture(t, neighbor, 3)
	literalName := filepath.Join(root, `picked [literal]*.parquet`)
	if err := os.Rename(path, literalName); err != nil {
		t.Fatal(err)
	}
	preview, err := previewSelectedParquet(t.Context(), parquetPick(t, literalName), root)
	if err != nil || len(preview.Rows) != 2 || preview.HasMore {
		t.Fatal("literal selected pathname was expanded or changed")
	}
	if err := withLogicalNativeOwner(t.Context(), nil, []string{literalName}, func(conn db.Connection) error {
		for _, denied := range []string{
			"SELECT * FROM system.main.read_parquet(" + logicalLiteral(neighbor) + ")",
			"SET allowed_paths = [" + logicalLiteral(neighbor) + "]",
			"SET enable_external_access = true",
		} {
			if err := logicalNativeExec(t.Context(), conn, denied); err == nil {
				t.Fatal("ephemeral owner admitted an unselected path or changed its native scope")
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestParquetPreviewRefusesSizeMalformedAndCancelled(t *testing.T) {
	root := parquetFixtureDirectory(t)
	physical := filepath.Join(root, "large.parquet")
	if err := os.WriteFile(physical, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(physical, parquetPreviewFileBytes+1); err != nil {
		t.Fatal(err)
	}
	invalid := filepath.Join(root, "invalid.parquet")
	if err := os.WriteFile(invalid, []byte("PAR1fake\x04\x00\x00\x00PAR1"), 0o600); err != nil {
		t.Fatal(err)
	}
	many := filepath.Join(root, "many.parquet")
	parquetFixture(t, many, 250001)
	for _, item := range []struct {
		path     string
		expected error
	}{{physical, errParquetLimit}, {invalid, errParquetFormat}, {many, errParquetLimit}} {
		preview, err := previewSelectedParquet(t.Context(), parquetPick(t, item.path), root)
		if !errors.Is(err, item.expected) || preview.Columns != nil || preview.Rows != nil {
			t.Fatalf("out-of-scope Parquet file returned a partial result: want %v, got %v", item.expected, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := previewSelectedParquet(ctx, parquetPick(t, many), root); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-dispatch cancellation was lost: %v", err)
	}
}

func TestParquetPreviewWorker(t *testing.T) {
	if path := os.Getenv("DBEER_TEST_PARQUET_WORKER_SOURCE"); path != "" {
		choice := parquetPick(t, path)
		if _, err := previewSelectedParquet(t.Context(), choice, filepath.Dir(path)); !errors.Is(err, errParquetFormat) {
			t.Fatalf("wrong native file kind did not return the exact known error: %v", err)
		}
		return
	}
	if path := os.Getenv("DBEER_TEST_PARQUET_WORKER_WRITER"); path != "" {
		database, err := openNativeFile(path, "READ_WRITE")
		if err == nil {
			db.Close(&database)
			t.Fatal("original native owner no longer has an exclusive file lock against a writer")
		}
		return
	}
	t.Skip("subprocess entry point")
}

func TestParquetPreviewWorkerPreservesOriginalDarwinNativeLock(t *testing.T) {
	root := parquetFixtureDirectory(t)
	path := filepath.Join(root, "mislabelled.parquet")
	fixture(t, path, "existing native owner")
	selected := open(t, path)
	for _, role := range []string{"WRITER", "SOURCE", "WRITER"} {
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestParquetPreviewWorker$")
		child.Env = append(os.Environ(), "DBEER_TEST_PARQUET_WORKER_"+role+"="+path)
		if output, err := child.CombinedOutput(); err != nil {
			t.Fatalf("independent native probe %s: %v: %s", role, err, output)
		}
	}
	if result := mustRead(t, selected, "SELECT label FROM sample"); len(result.Rows) != 1 || *result.Rows[0][0] != "existing native owner" {
		t.Fatal("original native owner no longer reads its exact data")
	}
}
