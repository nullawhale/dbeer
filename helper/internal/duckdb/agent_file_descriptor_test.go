//go:build cgo && darwin && arm64

package duckdb

import (
	"os"
	"path/filepath"
	"testing"

	db "github.com/duckdb/duckdb-go-bindings"
)

func agentDescriptorSnapshot(t *testing.T) map[int32]duckDBRegularDescriptor {
	t.Helper()
	files, err := captureDuckDBRegularDescriptors()
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func agentDescriptorNativeOpen(t *testing.T, path string) (*db.Database, *db.Connection) {
	t.Helper()
	database, err := openReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	var owner db.Connection
	if db.Connect(database, &owner) != db.StateSuccess {
		db.Close(&database)
		t.Fatal("native read-only owner unavailable")
	}
	return &database, &owner
}

func TestDuckDBAgentDescriptorAttestsOnlyNewNativeReadOnlyOpen(t *testing.T) {
	path := createFixture(t, "selected")
	_, original, err := inspectFile(path)
	if err != nil {
		t.Fatal(err)
	}

	instances.Lock()
	defer instances.Unlock()
	before := agentDescriptorSnapshot(t)
	database, owner := agentDescriptorNativeOpen(t, path)
	after := agentDescriptorSnapshot(t)
	if !attestDuckDBNativeOpen(before, after, original) {
		db.Disconnect(owner)
		db.Close(database)
		t.Fatal("new native DuckDB read-only descriptor did not prove the selected identity")
	}
	if attestDuckDBNativeOpen(after, after, original) {
		db.Disconnect(owner)
		db.Close(database)
		t.Fatal("cached descriptor without new evidence passed attestation")
	}
	db.Disconnect(owner)
	db.Close(database)
	if attestDuckDBNativeOpen(before, agentDescriptorSnapshot(t), original) {
		t.Fatal("closed native descriptor passed attestation")
	}
}

func TestDuckDBAgentDescriptorRejectsRestoredSelectedPathAfterDifferentOpen(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "selected.duckdb")
	aside := filepath.Join(directory, "original.duckdb")
	replacement := filepath.Join(directory, "replacement.duckdb")
	fixture(t, path, "selected")
	fixture(t, replacement, "replacement")
	_, original, originalErr := inspectFile(path)
	_, other, otherErr := inspectFile(replacement)
	if originalErr != nil || otherErr != nil || original == other {
		t.Fatal("distinct local fixture identities unavailable")
	}
	move := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal("fixture move failed")
		}
	}

	instances.Lock()
	defer instances.Unlock()
	before := agentDescriptorSnapshot(t)
	move(path, aside)
	move(replacement, path)
	database, owner := agentDescriptorNativeOpen(t, path)
	defer db.Close(database)
	defer db.Disconnect(owner)
	move(path, replacement)
	move(aside, path)
	if _, current, err := inspectFile(path); err != nil || current != original {
		t.Fatal("selected pathname was not restored")
	}

	after := agentDescriptorSnapshot(t)
	if attestDuckDBNativeOpen(before, after, original) {
		t.Fatal("restored pathname falsely proved the different native open")
	}
	if !attestDuckDBNativeOpen(before, after, other) {
		t.Fatal("the true live descriptor identity did not survive pathname restoration")
	}
}
