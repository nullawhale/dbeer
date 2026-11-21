//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDuckDBExplicitNativeFileCreate(t *testing.T) {
	dir := t.TempDir()
	selected := filepath.Join(dir, "new.duckdb")
	if _, err := Open(t.Context(), connection(selected)); err == nil {
		t.Fatal("ordinary open created a local database")
	}
	if _, err := os.Stat(selected); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("ordinary open changed the destination")
	}

	for _, name := range []string{"original.duckdb", "linked.duckdb"} {
		original := filepath.Join(dir, "original.duckdb")
		subject := filepath.Join(dir, name)
		if name == "original.duckdb" {
			if err := os.WriteFile(subject, []byte("preserve"), 0600); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Symlink(original, subject); err != nil {
			t.Fatal(err)
		}
		if err := Create(t.Context(), subject); err == nil {
			t.Fatal("creation overwrote an existing file or link")
		}
		bytes, err := os.ReadFile(subject)
		if err != nil || string(bytes) != "preserve" {
			t.Fatal("occupied destination changed")
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Create(ctx, selected); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation lost before file initialization", err)
	}
	if _, err := os.Stat(selected); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cancelled creation changed destination")
	}

	outcomes := make(chan error, 2)
	for range 2 {
		go func() { outcomes <- Create(t.Context(), selected) }()
	}
	first, second := <-outcomes, <-outcomes
	if (first == nil) == (second == nil) {
		t.Fatalf("expected exactly one exclusive file publication: %v %v", first, second)
	}
	info, err := os.Lstat(selected)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("new DuckDB file is not private")
	}
	s := open(t, selected)
	if r := mustRead(t, s, "SHOW TABLES"); r.RowCount != 0 {
		t.Fatal("new DuckDB database was not empty")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 3 {
		t.Fatal("file creation left temporary directory or WAL sidecars", err)
	}
}
