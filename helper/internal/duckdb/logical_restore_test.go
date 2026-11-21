//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func publishedLogicalRestoreFixture(t *testing.T) (string, string) {
	t.Helper()
	root, source := logicalFixture(t, "")
	owner := open(t, source)
	packagePath := filepath.Join(root, "selected package")
	if unknown, err := owner.BackupDuckDBLogical(t.Context(), packagePath); unknown || err != nil {
		t.Fatalf("fixture backup failed (unknown=%v): %v", unknown, err)
	}
	owner.Close()
	return root, packagePath
}

func rewriteLogicalRestoreFixture(t *testing.T, packagePath string, update func(*logicalPublishedManifest)) {
	t.Helper()
	path := filepath.Join(packagePath, logicalRestoreManifestName)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var manifest logicalPublishedManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		t.Fatal(err)
	}
	update(&manifest)
	body, err = json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(body, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLogicalRestoreTypedPackageDoesNotExecuteBundledScripts(t *testing.T) {
	root, packagePath := publishedLogicalRestoreFixture(t)
	before, err := reviewLogicalRestore(t.Context(), packagePath)
	if err != nil {
		t.Fatal(err)
	}
	rewriteLogicalRestoreFixture(t, packagePath, func(manifest *logicalPublishedManifest) {
		for i, artifact := range manifest.Artifacts {
			if !strings.HasSuffix(artifact.Name, ".sql") {
				continue
			}
			// Deliberately invalid SQL with a valid artifact hash proves that
			// the selected package's scripts are never parsed by DuckDB.
			body := []byte("BROKEN SQL CANNOT BE RUN AS A STATEMENT;\n")
			if err := os.WriteFile(filepath.Join(packagePath, artifact.Name), body, 0600); err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(body)
			manifest.Artifacts[i].Bytes, manifest.Artifacts[i].SHA256 = int64(len(body)), hex.EncodeToString(digest[:])
		}
	})
	destination := filepath.Join(root, "user's restored data.duckdb")
	if err := restoreLogicalPackage(t.Context(), before, destination); !errors.Is(err, errLogicalRestorePackage) {
		t.Fatalf("changed manifest after review: %v", err)
	}
	selection, err := reviewLogicalRestore(t.Context(), packagePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(selection.tables) != 2 || selection.tables[0].RowCount != 2 || selection.tables[1].RowCount != 0 {
		t.Fatal("review lost exact declared table/row facts")
	}
	if err := restoreLogicalPackage(t.Context(), selection, destination); err != nil {
		t.Fatal(err)
	}

	file, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyLogicalRestoredCatalog(t.Context(), destination, before.tables); err != nil {
		t.Fatal("new standalone file differs from the package facts")
	}
	owner := open(t, destination)
	row := mustRead(t, owner, "SELECT id, payload, data, label FROM main.demo ORDER BY id")
	if len(row.Rows) != 2 || *row.Rows[0][1] != "9007199254740993.1200" ||
		row.Rows[0][2] != nil || *row.Rows[1][1] != "-9007199254740993.0001" || *row.Rows[1][2] != "AP8=" {
		t.Fatal("normal local owner lost exact native decimal, NULL or BLOB")
	}
	owner.Close()
	if err := restoreLogicalPackage(t.Context(), selection, destination); !errors.Is(err, errLogicalRestoreDestination) {
		t.Fatalf("same-name restore did not refuse the existing file: %v", err)
	}
	after, err := os.ReadFile(destination)
	if err != nil || !bytes.Equal(file, after) {
		t.Fatal("restored file changed across read-only use and occupied-path refusal")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".dbeer-duckdb-logical-") {
			t.Fatal("restore leaked a private staging directory")
		}
	}
}

func TestLogicalRestoreRejectsUnreviewedPackageAndCoercion(t *testing.T) {
	for _, name := range []string{"digest", "schema-digest", "shape", "row-count", "row-digest", "unknown-artifact",
		"symlink-artifact", "hardlink-artifact", "directory-replacement", "same-package-destination", "preexisting-sidecar"} {
		t.Run(name, func(t *testing.T) {
			root, packagePath := publishedLogicalRestoreFixture(t)
			output := filepath.Join(root, "restored.duckdb")
			native := filepath.Join(packagePath, "demo.parquet")
			switch name {
			case "shape", "row-count", "row-digest":
				rewriteLogicalRestoreFixture(t, packagePath, func(manifest *logicalPublishedManifest) {
					switch name {
					case "shape":
						// Native COPY could convert DECIMAL to text. The
						// observed Parquet logical shape must match before COPY.
						manifest.Tables[0].Columns[1].Type = "VARCHAR"
					case "row-count":
						manifest.Tables[0].RowCount = 1
					case "row-digest":
						manifest.Tables[0].Rows = strings.Repeat("1", 64)
					}
				})
			}
			selection, err := reviewLogicalRestore(t.Context(), packagePath)
			if err != nil {
				t.Fatal(err)
			}
			want := errLogicalRestorePackage
			switch name {
			case "digest", "schema-digest":
				file := native
				if name == "schema-digest" {
					file = filepath.Join(packagePath, "schema.sql")
				}
				body, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				body[0] ^= 1
				if err := os.WriteFile(file, body, 0600); err != nil {
					t.Fatal(err)
				}
			case "shape", "row-count", "row-digest":
				want = errLogicalProof
			case "unknown-artifact":
				if err := os.WriteFile(filepath.Join(packagePath, "extra.parquet"), []byte("bad"), 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink-artifact", "hardlink-artifact":
				external := filepath.Join(root, "outside.parquet")
				if err := os.Rename(native, external); err != nil {
					t.Fatal(err)
				}
				makeLink := os.Symlink
				if name == "hardlink-artifact" {
					makeLink = os.Link
				}
				if err := makeLink(external, native); err != nil {
					t.Fatal(err)
				}
			case "directory-replacement":
				previous := filepath.Join(root, "package-moved")
				if err := os.Rename(packagePath, previous); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(packagePath, 0700); err != nil {
					t.Fatal(err)
				}
				entries, err := os.ReadDir(previous)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					body, err := os.ReadFile(filepath.Join(previous, entry.Name()))
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(packagePath, entry.Name()), body, 0600); err != nil {
						t.Fatal(err)
					}
				}
			case "same-package-destination":
				output = filepath.Join(packagePath, "restored.duckdb")
				want = errLogicalRestoreDestination
			case "preexisting-sidecar":
				if err := os.WriteFile(output+backupWAL, []byte("unrelated WAL"), 0600); err != nil {
					t.Fatal(err)
				}
				want = errLogicalRestoreDestination
			}
			if err := restoreLogicalPackage(t.Context(), selection, output); !errors.Is(err, want) {
				t.Fatalf("stale, unsafe or inaccurate package was not refused: %v", err)
			}
			if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("a refused package published a destination")
			}
		})
	}
}

func TestLogicalRestoreManifestRefusesInjectionAndUnboundedShapes(t *testing.T) {
	for _, caseName := range []string{"identifier", "type", "row-limit", "path", "size", "duplicate-key"} {
		t.Run(caseName, func(t *testing.T) {
			_, packagePath := publishedLogicalRestoreFixture(t)
			if caseName == "duplicate-key" {
				manifestPath := filepath.Join(packagePath, logicalRestoreManifestName)
				body, err := os.ReadFile(manifestPath)
				if err != nil {
					t.Fatal(err)
				}
				body = bytes.Replace(body, []byte("\"formatVersion\": 1,"), []byte("\"formatVersion\": 1,\n  \"formatVersion\": 1,"), 1)
				if err := os.WriteFile(manifestPath, body, 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				rewriteLogicalRestoreFixture(t, packagePath, func(manifest *logicalPublishedManifest) {
					switch caseName {
					case "identifier":
						manifest.Tables[0].Name = "demo; drop table demo"
					case "type":
						manifest.Tables[0].Columns[1].Type = "DECIMAL(38,4) DEFAULT 7"
					case "row-limit":
						manifest.Tables[0].RowCount = logicalMaxRows + 1
					case "path":
						manifest.Artifacts[0].Name = "../unapproved.parquet"
					case "size":
						manifest.Artifacts[0].Bytes = logicalRestoreParquetMax + 1
					}
				})
			}
			if _, err := reviewLogicalRestore(t.Context(), packagePath); !errors.Is(err, errLogicalRestorePackage) {
				t.Fatalf("invalid manifest was admitted: %v", err)
			}
		})
	}
}

func TestLogicalRestoreAnchorsExclusivePublication(t *testing.T) {
	for _, scenario := range []string{"peer-file", "peer-wal", "moved-parent", "cancelled", "parallel"} {
		t.Run(scenario, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			parent := filepath.Join(root, "selected")
			if err := os.Mkdir(parent, 0700); err != nil {
				t.Fatal(err)
			}
			parentFD, err := logicalRestoreDirectory(parent)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = unix.Close(parentFD) })
			const base = "restored.duckdb"
			stage := func(body string) (*privateLogicalDir, unix.Stat_t) {
				dir, err := makePrivateLogicalDir(parentFD, parent, "")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { dir.close(base) })
				if err := writePrivateLogicalFile(dir.fd, base, []byte(body)); err != nil {
					t.Fatal(err)
				}
				stamp, err := verifyStagedFile(dir.fd, dir.path, base)
				if err != nil {
					t.Fatal(err)
				}
				return dir, stamp
			}
			directory, stamp := stage("first source")
			path := filepath.Join(parent, base)
			ctx := t.Context()
			switch scenario {
			case "peer-file", "peer-wal":
				peer := path
				if scenario == "peer-wal" {
					peer += backupWAL
				}
				if err := os.WriteFile(peer, []byte("peer content"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := publishLogicalRestoredFile(ctx, parentFD, parent, directory, base, stamp); !errors.Is(err, errLogicalRestoreDestination) {
					t.Fatalf("late peer path did not refuse publication: %v", err)
				}
				if data, err := os.ReadFile(peer); err != nil || string(data) != "peer content" {
					t.Fatal("an independent file was changed")
				}
			case "moved-parent":
				moved := filepath.Join(root, "moved")
				if err := os.Rename(parent, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(parent, 0700); err != nil {
					t.Fatal(err)
				}
				if err := publishLogicalRestoredFile(ctx, parentFD, parent, directory, base, stamp); !errors.Is(err, errLogicalRestoreDestination) {
					t.Fatalf("changed parent did not refuse publication: %v", err)
				}
				if _, err := os.Lstat(filepath.Join(moved, base)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("the removed destination was published")
				}
			case "cancelled":
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				if err := publishLogicalRestoredFile(cancelled, parentFD, parent, directory, base, stamp); !errors.Is(err, context.Canceled) {
					t.Fatalf("cancellation crossed publication: %v", err)
				}
			case "parallel":
				secondDir, secondStamp := stage("second source")
				replies := make(chan error, 2)
				go func() { replies <- publishLogicalRestoredFile(ctx, parentFD, parent, directory, base, stamp) }()
				go func() { replies <- publishLogicalRestoredFile(ctx, parentFD, parent, secondDir, base, secondStamp) }()
				var success, refused int
				for range 2 {
					err := <-replies
					if err == nil {
						success++
					} else if errors.Is(err, errLogicalRestoreDestination) {
						refused++
					}
				}
				payload, err := os.ReadFile(path)
				if success != 1 || refused != 1 || err != nil ||
					(string(payload) != "first source" && string(payload) != "second source") {
					t.Fatal("two concurrent candidates failed the single exclusive publication")
				}
				return
			}
			if scenario != "peer-file" {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("a refused operation published its staged file")
				}
			}
		})
	}
}
