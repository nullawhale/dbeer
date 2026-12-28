//go:build cgo && darwin && arm64

package duckdb

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	db "github.com/duckdb/duckdb-go-bindings"
	"golang.org/x/sys/unix"
)

func stageLogicalFixture(t *testing.T, owner *Session, root string) (*ownedLogicalBackup, error) {
	t.Helper()
	selected, release, err := owner.reserveBackupOwner()
	if err != nil {
		return nil, err
	}
	defer release()
	parent, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = unix.Close(parent) })
	return stageOwnedLogicalBackup(t.Context(), selected, parent, root)
}

func logicalFixture(t *testing.T, changes string) (root, source string) {
	t.Helper()
	base, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	root, err = os.MkdirTemp(base, "owned-logical-fixture-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	source = filepath.Join(root, "source.duckdb")
	database, err := openNativeFile(source, "READ_WRITE")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(&database)
	var conn db.Connection
	defer db.Disconnect(&conn)
	if db.Connect(database, &conn) != db.StateSuccess {
		t.Fatal("fixture connect failed")
	}
	var result db.Result
	defer db.DestroyResult(&result)
	baseSQL := `CREATE TABLE demo(id BIGINT PRIMARY KEY, payload DECIMAL(38,4), data BLOB, label VARCHAR NOT NULL);
		INSERT INTO demo VALUES (1,9007199254740993.1200,NULL,'first'),(2,-9007199254740993.0001,from_hex('00ff'),'second');
		CREATE TABLE empty(id BIGINT PRIMARY KEY, v BIGINT);`
	if db.Query(conn, baseSQL+"\n"+changes+"\nCHECKPOINT;", &result) != db.StateSuccess {
		t.Fatalf("private synthetic fixture: %s", db.ResultError(&result))
	}
	return root, source
}

func TestLogicalReviewExactPrivateRestore(t *testing.T) {
	root, selected := logicalFixture(t, "")
	owner := open(t, selected)
	backup, err := stageLogicalFixture(t, owner, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(backup.Close)
	if backup.proof.rows != 2 || len(backup.proof.tables) != 2 || backup.proof.tables[0].Name != "demo" ||
		backup.proof.tables[1].Name != "empty" || backup.proof.tables[1].RowCount != 0 || len(backup.manifest) != 4 {
		t.Fatal("missing exact captured catalog/rows")
	}
	load, err := os.ReadFile(filepath.Join(backup.bundle.path, "load.sql"))
	if err != nil || strings.Contains(string(load), root) || !strings.Contains(string(load), `FROM 'demo.parquet'`) {
		t.Fatal("portable LOAD script must use exact relative filenames")
	}
	if err := backup.VerifyPrivateRestore(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestLogicalReviewRejectsCatalogOutsideClosedScope(t *testing.T) {
	for _, fixture := range []string{
		`COMMENT ON TABLE demo IS '` + strings.Repeat("x", 16385) + `';`,
		`CREATE VIEW my_view AS SELECT * FROM demo WHERE id > 0;`,
		`CREATE VIEW my_view AS SELECT lower(label) FROM demo;`,
		`CREATE VIEW my_view AS SELECT demo.id FROM demo JOIN empty ON demo.id=empty.id;`,
		`CREATE SEQUENCE "unaccepted sequence" START 5;`,
		`CREATE MACRO local_macro(x) AS x*x;`,
		`CREATE TYPE custom_alias AS INTEGER;`,
		`CREATE INDEX secondary_idx ON demo(lower(label));`,
		`CREATE TRIGGER after_insert AFTER INSERT ON demo FOR EACH STATEMENT INSERT INTO empty VALUES (99, 42);`,
		`CREATE SCHEMA extra;`,
		`CREATE TABLE decl_default(id BIGINT PRIMARY KEY,n BIGINT DEFAULT random());`,
		`CREATE TABLE custom_type(id BIGINT PRIMARY KEY,n HUGEINT);`,
		`CREATE TABLE unsupported_generated(i BIGINT,n BIGINT AS (abs(i)));`,
		`CREATE TABLE unsupported_list(id INTEGER[]);`,
		`CREATE TABLE extra_check(id INTEGER PRIMARY KEY, n VARCHAR CHECK(length(n) > 1));`,
		`CREATE TABLE self_reference(id BIGINT PRIMARY KEY, parent BIGINT REFERENCES self_reference(id));`,
		`CREATE TABLE collated_key(id VARCHAR COLLATE NOCASE PRIMARY KEY);`,
	} {
		t.Run(strings.Split(fixture, " ")[1]+"_"+strings.Split(fixture, " ")[2], func(t *testing.T) {
			root, selected := logicalFixture(t, fixture)
			owner := open(t, selected)
			backup, err := stageLogicalFixture(t, owner, root)
			if backup != nil || !errors.Is(err, errLogicalScope) {
				t.Fatalf("out-of-scope catalog did not return a reviewed refusal: %v", err)
			}
		})
	}
}

func TestLogicalReviewPublishesOnlyVerifiedPortableDirectory(t *testing.T) {
	root, selected := logicalFixture(t, "")
	before, err := os.ReadFile(selected)
	if err != nil {
		t.Fatal(err)
	}
	owner := open(t, selected)
	destination := filepath.Join(root, "owner's logical export")
	if unknown, err := owner.BackupDuckDBLogical(t.Context(), destination); unknown || err != nil {
		t.Fatalf("logical destination did not publish: unknown=%v, err=%v", unknown, err)
	}
	files, err := os.ReadDir(destination)
	if err != nil || len(files) != 5 {
		t.Fatalf("unexpected portable directory shape: %v", err)
	}
	manifestPath := filepath.Join(destination, "manifest.json")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest logicalPublishedManifest
	if err := json.Unmarshal(data, &manifest); err != nil || manifest.Format != "dbeer-duckdb-parquet" || manifest.FormatVersion != 1 ||
		len(manifest.Tables) != 2 || manifest.Tables[0].RowCount != 2 || len(manifest.Artifacts) != 4 || strings.Contains(string(data), root) {
		t.Fatalf("invalid portable manifest: %v", err)
	}
	for _, artifact := range manifest.Artifacts {
		file := filepath.Join(destination, artifact.Name)
		body, err := os.ReadFile(file)
		if err != nil || int64(len(body)) != artifact.Bytes {
			t.Fatal("artifact size differs from its manifest")
		}
		sha := sha256.Sum256(body)
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != 0o600 || hex.EncodeToString(sha[:]) != artifact.SHA256 {
			t.Fatal("artifact digest or mode differs from its manifest")
		}
	}
	if unknown, err := owner.BackupDuckDBLogical(t.Context(), destination); unknown || err == nil {
		t.Fatalf("existing destination was not refused: unknown=%v, err=%v", unknown, err)
	}
	retained, err := os.ReadFile(manifestPath)
	if err != nil || string(retained) != string(data) {
		t.Fatal("existing logical backup was changed")
	}
	owner.Close()
	after, err := os.ReadFile(selected)
	if err != nil || string(before) != string(after) {
		t.Fatal("selected original source bytes changed")
	}
}

func TestLogicalReviewCleanupPreservesRenamedStageReplacement(t *testing.T) {
	for _, swapParent := range []bool{false, true} {
		name := "stage"
		if swapParent {
			name = "parent"
		}
		t.Run(name, func(t *testing.T) {
			root, _ := logicalFixture(t, "")
			parentPath := filepath.Join(root, "publication-parent")
			if err := os.Mkdir(parentPath, 0o700); err != nil {
				t.Fatal(err)
			}
			parent, err := unix.Open(parentPath, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(parent)
			stage, err := makePrivateLogicalDir(parent, parentPath, "")
			if err != nil {
				t.Fatal(err)
			}
			backup := &ownedLogicalBackup{root: stage}
			defer backup.Close()
			backup.bundle, err = makePrivateLogicalDir(stage.fd, stage.path, "parquet")
			if err != nil {
				t.Fatal(err)
			}
			if err := writePrivateLogicalFile(backup.bundle.fd, "schema.sql", []byte("native stage")); err != nil {
				t.Fatal(err)
			}
			moved := stage.path
			if swapParent {
				moved = parentPath
			}
			if err := os.Rename(moved, moved+".moved"); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(backup.bundle.path, 0o700); err != nil {
				t.Fatal(err)
			}
			replacement := filepath.Join(backup.bundle.path, "schema.sql")
			if err := os.WriteFile(replacement, []byte("keep this replacement"), 0o600); err != nil {
				t.Fatal(err)
			}
			backup.Close()
			retained, err := os.ReadFile(replacement)
			if err != nil || string(retained) != "keep this replacement" {
				t.Fatal("stage cleanup removed or changed a replacement inode")
			}
			if swapParent {
				original := filepath.Join(moved+".moved", stage.name)
				if _, err := os.Lstat(original); !os.IsNotExist(err) {
					t.Fatal("cleanup did not use the original held parent")
				}
			}
		})
	}
}

func TestLogicalReviewRefusesChangedSchemaAndLoadBeforeRestore(t *testing.T) {
	root, selected := logicalFixture(t, "")
	owner := open(t, selected)
	backup, err := stageLogicalFixture(t, owner, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(backup.Close)
	file := filepath.Join(backup.bundle.path, "load.sql")
	if err := os.WriteFile(file, []byte("-- deliberately different synthetic artifact\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := backup.VerifyPrivateRestore(t.Context()); !errors.Is(err, errOwnedLogicalBackup) {
		t.Fatalf("mutated generated script was not refused: %v", err)
	}
	entries, err := backup.root.entries()
	if err != nil || len(entries) != 1 || entries[0].Name() != backup.bundle.name {
		t.Fatal("a mismatched artifact created a native restore target")
	}
}
