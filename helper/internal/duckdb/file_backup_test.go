//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func backupFixtureExec(t *testing.T, database *sql.DB, statements ...string) {
	t.Helper()
	for _, query := range statements {
		if _, err := database.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDuckDBBackupWALChild(t *testing.T) {
	path := os.Getenv("DBEER_TEST_FILE_BACKUP_CHILD")
	if path == "" {
		t.Skip("backup subprocess entry point")
	}
	database, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	backupFixtureExec(t, database, "BEGIN",
		`INSERT INTO items VALUES (2,'-9007199254740993.0001',from_hex('00ff'))`, "COMMIT")
	os.Exit(0)
}

func backupFixture(t *testing.T, wal bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.derivative.duckdb")
	database, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	backupFixtureExec(t, database,
		`CREATE TABLE items(id INTEGER PRIMARY KEY, amount DECIMAL(38,4), payload BLOB)`,
		`CREATE INDEX amount_idx ON items(amount)`,
		`CREATE SEQUENCE ticket START 17`,
		`CREATE MACRO square(x) AS x*x`,
		`CREATE VIEW summary AS SELECT id, square(id) AS power FROM items`,
		`INSERT INTO items VALUES (1,'9007199254740993.1200',NULL)`, "CHECKPOINT")
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if wal {
		command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDuckDBBackupWALChild$")
		command.Env = append(os.Environ(), "DBEER_TEST_FILE_BACKUP_CHILD="+path)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("backup WAL child: %v %s", err, output)
		}
		if info, err := os.Stat(path + backupWAL); err != nil || info.Size() == 0 {
			t.Fatal("native engine did not leave the intended uncheckpointed WAL", err)
		}
	}
	return path
}

func snapshotBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func mustNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected unpublished path or sidecar, got %v", err)
	}
}

func assertBackupWriterExcluded(t *testing.T, source string) {
	t.Helper()
	competing := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDuckDBBackupWALChild$")
	competing.Env = append(os.Environ(), "DBEER_TEST_FILE_BACKUP_CHILD="+source)
	if output, err := competing.CombinedOutput(); err == nil || !bytes.Contains(output, []byte("Could not set lock")) {
		t.Fatalf("expected competing native writer to be denied by the retained read lock: %v %s", err, output)
	}
}

func TestDuckDBNativePhysicalBackup(t *testing.T) {
	for _, variant := range []struct {
		name string
		wal  bool
	}{{"main-only", false}, {"with-wal", true}} {
		t.Run(variant.name, func(t *testing.T) {
			source := backupFixture(t, variant.wal)
			before := snapshotBytes(t, source)
			var beforeWAL []byte
			if variant.wal {
				beforeWAL = snapshotBytes(t, source+backupWAL)
			}
			session := open(t, source)
			if variant.wal {
				assertBackupWriterExcluded(t, source)
			}

			targetDir := t.TempDir()
			target := filepath.Join(targetDir, "retained backup.duckdb")
			if err := session.PhysicalBackup(t.Context(), target); err != nil {
				t.Fatal(err)
			}
			if variant.wal {
				assertBackupWriterExcluded(t, source)
			}
			mustNotExist(t, target+backupWAL)
			mustNotExist(t, target+backupCheckpoint)
			info, err := os.Stat(target)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("published backup is not a single private file", err)
			}
			entries, err := os.ReadDir(targetDir)
			if err != nil || len(entries) != 1 {
				t.Fatal("backup left a stage or sidecar", err)
			}

			reopened := open(t, target)
			rows := mustRead(t, reopened, "SELECT id, amount, payload FROM items ORDER BY id")
			want := 1
			if variant.wal {
				want = 2
			}
			if len(rows.NativeValues) != want || *rows.NativeValues[0][1].Value != "9007199254740993.1200" ||
				rows.NativeValues[0][2].Kind != "null" {
				t.Fatal("standalone backup lost its exact original decimal or SQL null")
			}
			if variant.wal && (*rows.NativeValues[1][1].Value != "-9007199254740993.0001" ||
				*rows.NativeValues[1][2].Value != "AP8=") {
				t.Fatal("standalone backup lost committed WAL decimal or exact binary bytes")
			}
			if r := mustRead(t, reopened, "SELECT power FROM summary ORDER BY id"); r.RowCount != int64(want) {
				t.Fatal("native view or macro disappeared")
			}
			for _, item := range []struct{ query, expected string }{
				{"SELECT index_name FROM system.main.duckdb_indexes() WHERE index_name='amount_idx'", "amount_idx"},
				{"SELECT sequence_name FROM system.main.duckdb_sequences() WHERE sequence_name='ticket' AND start_value=17", "ticket"},
			} {
				_, metadata, err := reopened.catalogQuery(t.Context(), item.query)
				if err != nil || len(metadata) != 1 || len(metadata[0]) != 1 || metadata[0][0] != item.expected {
					t.Fatal("native index or sequence disappeared", err)
				}
			}
			reopened.Close()
			if r := mustRead(t, session, "SELECT id FROM items"); r.RowCount != int64(want) {
				t.Fatal("source owner no longer operated on the original snapshot")
			}
			session.Close()
			if !bytes.Equal(before, snapshotBytes(t, source)) {
				t.Fatal("source file changed")
			}
			if variant.wal {
				if !bytes.Equal(beforeWAL, snapshotBytes(t, source+backupWAL)) {
					t.Fatal("source WAL changed")
				}
			} else {
				mustNotExist(t, source+backupWAL)
			}
			mustNotExist(t, source+backupCheckpoint)
		})
	}
}

func TestDuckDBPhysicalBackupOwnerAndDestination(t *testing.T) {
	source := backupFixture(t, false)
	session := open(t, source)
	alias := filepath.Join(t.TempDir(), "alias.duckdb")
	if err := os.Symlink(source, alias); err != nil {
		t.Fatal(err)
	}
	peer := open(t, alias)
	target := filepath.Join(t.TempDir(), "destination.duckdb")
	if err := session.PhysicalBackup(t.Context(), target); !errors.Is(err, errBackupOwner) {
		t.Fatal("backup accepted a second owner alias", err)
	}
	mustNotExist(t, target)
	peer.Close()

	if err := session.PhysicalBackup(t.Context(), source+backupWAL); err == nil {
		t.Fatal("backup wrote into an unused source companion path")
	}
	mustNotExist(t, source+backupWAL)

	for _, occupied := range []string{target, target + backupWAL, target + backupCheckpoint} {
		if err := os.Symlink(source, occupied); err != nil {
			t.Fatal(err)
		}
		if err := session.PhysicalBackup(t.Context(), target); err == nil {
			t.Fatal("backup accepted an occupied destination or sidecar")
		}
		if got, err := os.Readlink(occupied); err != nil || got != source {
			t.Fatal("backup touched an occupied destination or sidecar", err)
		}
		if err := os.Remove(occupied); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := session.PhysicalBackup(ctx, target); !errors.Is(err, context.Canceled) {
		t.Fatal("backup lost cancellation before reservation", err)
	}
	mustNotExist(t, target)
	if err := session.PhysicalBackup(t.Context(), target); err != nil {
		t.Fatal("owner did not recover after safe refusal or cancellation", err)
	}
}

func TestDuckDBPhysicalBackupRefusesDriftBeforePublication(t *testing.T) {
	tests := []struct {
		name string
		run  func(source, destination string) error
		want error
	}{
		{"source-wal-appeared", func(source, _ string) error {
			return os.WriteFile(source+backupWAL, []byte("drift"), 0600)
		}, errBackupSourceChanged},
		{"source-main-replaced", func(source, _ string) error {
			if err := os.Rename(source, source+".original"); err != nil {
				return err
			}
			return os.WriteFile(source, []byte("replacement"), 0600)
		}, errBackupOwner},
		{"destination-file-appeared", func(_, destination string) error {
			return os.WriteFile(destination, []byte("other owner's file"), 0600)
		}, nil},
		{"destination-wal-appeared", func(_, destination string) error {
			return os.WriteFile(destination+backupWAL, []byte("other owner's file"), 0600)
		}, nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			source := backupFixture(t, false)
			session := open(t, source)
			owner, release, err := session.reserveBackupOwner()
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			dest := filepath.Join(t.TempDir(), "drift-test.duckdb")
			err = physicalFileBackup(t.Context(), owner, dest, func(ctx context.Context, staged string) error {
				if err := restorePrivateFileBackup(ctx, staged); err != nil {
					return err
				}
				return test.run(source, dest)
			})
			if err == nil || test.want != nil && !errors.Is(err, test.want) || errors.Is(err, ErrBackupOutcomeUnknown) {
				t.Fatalf("backup did not report a definite prepublication refusal: %v", err)
			}
			if test.name == "destination-file-appeared" {
				if data := snapshotBytes(t, dest); string(data) != "other owner's file" {
					t.Fatal("a concurrent destination writer was overwritten")
				}
			} else {
				mustNotExist(t, dest)
			}
		})
	}
}

type backupWriteFunc func([]byte) (int, error)

func (f backupWriteFunc) Write(chunk []byte) (int, error) { return f(chunk) }

func TestDuckDBPhysicalBackupRetainsSourceLockThroughChunksAndOwnerClose(t *testing.T) {
	source := backupFixture(t, true)
	session := open(t, source)
	assertBackupWriterExcluded(t, source)

	owner, release, err := session.reserveBackupOwner()
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := openBackupSnapshot(owner)
	if err != nil {
		t.Fatal(err)
	}
	first := true
	write := backupWriteFunc(func(chunk []byte) (int, error) {
		if len(chunk) > backupChunkSize {
			t.Fatal("backup read exceeded the bounded chunk size")
		}
		if first {
			assertBackupWriterExcluded(t, source)
			if peer, err := Open(t.Context(), connection(source)); err == nil {
				peer.Close()
				t.Fatal("backup admitted a new owner while reading source bytes")
			}
			first = false
		}
		return len(chunk), nil
	})
	if _, err := backupDigest(t.Context(), snapshot.main.file, snapshot.main.stat.Size, write, make([]byte, backupChunkSize)); err != nil || first {
		t.Fatal("backup did not observe its first source chunk", err)
	}
	snapshot.close()
	release()
	original, wal := owner.files.main, owner.files.wal
	if original == nil || wal == nil {
		t.Fatal("native WAL backup did not retain both source handles")
	}
	target := filepath.Join(t.TempDir(), "repeated.duckdb")
	if err := session.PhysicalBackup(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	if owner.files.main != original || owner.files.wal != wal {
		t.Fatal("repeated backup allocated another source handle pair")
	}
	assertBackupWriterExcluded(t, source)

	session.Close()
	if _, err := original.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatal("final native owner close retained the main read descriptor", err)
	}
	if _, err := wal.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatal("final native owner close retained the WAL read descriptor", err)
	}
}

func TestDuckDBPhysicalBackupCanCancelDuringBoundedCopy(t *testing.T) {
	source := backupFixture(t, false)
	session := open(t, source)
	owner, release, err := session.reserveBackupOwner()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	snapshot, err := openBackupSnapshot(owner)
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	chunks := 0
	write := backupWriteFunc(func(chunk []byte) (int, error) {
		chunks++
		cancel()
		return len(chunk), nil
	})
	if _, err := backupDigest(ctx, snapshot.main.file, snapshot.main.stat.Size, write, make([]byte, backupChunkSize)); !errors.Is(err, context.Canceled) || chunks != 1 {
		t.Fatalf("copy failed to stop between chunks: chunks=%d error=%v", chunks, err)
	}
}
