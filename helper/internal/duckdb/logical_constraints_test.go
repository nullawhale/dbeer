//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLogicalRelationalBackupAndRestore(t *testing.T) {
	root, source := logicalFixture(t, `
		CREATE TABLE zparent (id BIGINT PRIMARY KEY, label VARCHAR, num INTEGER, UNIQUE (num, label));
		CREATE TABLE child (id BIGINT PRIMARY KEY, name VARCHAR, n INTEGER, ref BIGINT,
			FOREIGN KEY (n, name) REFERENCES ZPARENT (NUM, LABEL), FOREIGN KEY (ref) REFERENCES demo(id));
		CREATE TABLE achild (id BIGINT PRIMARY KEY, child_id BIGINT REFERENCES child(id));
		INSERT INTO zparent VALUES(9, 'text', 1), (10, NULL, 1);
		INSERT INTO child VALUES(7,'text',1,1), (8,NULL,NULL,NULL);
		INSERT INTO achild VALUES (1,7);`)
	before := snapshotBytes(t, source)
	owner := open(t, source)
	pkg := filepath.Join(root, "related")
	if unknown, err := owner.BackupDuckDBLogical(t.Context(), pkg); unknown || err != nil {
		t.Fatalf("logical export failed: unknown=%v err=%v", unknown, err)
	}
	owner.Close()
	selection, err := reviewLogicalRestore(t.Context(), pkg)
	if err != nil || selection.version != logicalVersion3 || len(selection.tables) != 5 {
		t.Fatal("expected v3 with all five tables", err)
	}
	child, parent := selection.tables[1], selection.tables[4]
	if child.Name != "child" || parent.Name != "zparent" || len(parent.UniqueKeys) != 1 ||
		!slices.Equal(parent.UniqueKeys[0], []string{"num", "label"}) ||
		len(child.ForeignKeys) != 2 || child.ForeignKeys[0].ReferenceTable != "zparent" ||
		!slices.Equal(child.ForeignKeys[0].Columns, []string{"n", "name"}) ||
		!slices.Equal(child.ForeignKeys[0].ReferenceColumns, parent.UniqueKeys[0]) {
		t.Fatal("lost the ordered foreign key to a unique key")
	}
	for _, name := range []string{"schema.sql", "load.sql"} {
		body, err := os.ReadFile(filepath.Join(pkg, name))
		parent := bytes.Index(body, []byte(`main."zparent"`))
		child := bytes.Index(body, []byte(`main."child"`))
		grandchild := bytes.Index(body, []byte(`main."achild"`))
		if err != nil || parent < 0 || parent >= child || child >= grandchild {
			t.Fatal("portable scripts must process the parent before each dependent", name, err)
		}
	}
	destination := filepath.Join(root, "related.duckdb")
	if err := restoreLogicalPackage(t.Context(), selection, destination); err != nil {
		t.Fatal(err)
	}
	if err := verifyLogicalRestoredCatalog(t.Context(), destination, selection.tables); err != nil {
		t.Fatal("restored relationships were changed", err)
	}
	if !bytes.Equal(before, snapshotBytes(t, source)) {
		t.Fatal("export changed the original file")
	}
	manifestFile := filepath.Join(pkg, logicalRestoreManifestName)
	original, err := os.ReadFile(manifestFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"missing parent", "type mismatch", "key order", "cycle", "duplicate target", "empty unique", "legacy", "changed mapping"} {
		t.Run(scenario, func(t *testing.T) {
			if err := os.WriteFile(manifestFile, original, 0600); err != nil {
				t.Fatal(err)
			}
			rewriteLogicalRestoreFixture(t, pkg, func(manifest *logicalPublishedManifest) {
				key := &manifest.Tables[1].ForeignKeys[0]
				switch scenario {
				case "missing parent":
					key.ReferenceTable = "missing"
				case "type mismatch":
					slices.Reverse(key.Columns)
				case "key order":
					slices.Reverse(key.ReferenceColumns)
					slices.Reverse(key.Columns)
				case "cycle":
					manifest.Tables[1].ForeignKeys[1].ReferenceTable = "achild"
				case "duplicate target":
					key.ReferenceColumns[1] = key.ReferenceColumns[0]
				case "empty unique":
					manifest.Tables[4].UniqueKeys = append(manifest.Tables[4].UniqueKeys, []string{})
				case "legacy":
					manifest.FormatVersion = 2
				case "changed mapping":
					manifest.Tables[0].ForeignKeys[0].ReferenceTable = "demo"
				}
			})
			current, err := reviewLogicalRestore(t.Context(), pkg)
			if scenario != "changed mapping" {
				if !errors.Is(err, errLogicalRestorePackage) {
					t.Fatal("accepted malformed constraints", err)
				}
				return
			}
			if err != nil {
				t.Fatal("structurally valid mapping should be checked against the row digest", err)
			}
			refused := filepath.Join(root, "changed.duckdb")
			if err := restoreLogicalPackage(t.Context(), current, refused); !errors.Is(err, errLogicalProof) {
				t.Fatal("changed key matched original evidence", err)
			}
			if _, err := os.Lstat(refused); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("changed relationship was published")
			}
		})
	}
}

func TestLogicalKeylessAndExtendedScalars(t *testing.T) {
	root, source := logicalFixture(t, `
		CREATE TABLE aa (name VARCHAR, payload BLOB);
		INSERT INTO aa VALUES ('',from_hex('')), ('a'||chr(0),from_hex('00ff')), (NULL,NULL), ('',from_hex(''));
		CREATE TABLE ab (id SMALLINT UNIQUE, label VARCHAR NOT NULL);
		INSERT INTO ab VALUES (-32768,'min'), (NULL,'x'), (NULL,'x');
		CREATE TABLE ac (ref SMALLINT REFERENCES ab(id));
		INSERT INTO ac VALUES (-32768), (-32768), (NULL);
		CREATE TABLE ad (n INTEGER);
		CREATE TABLE ae (u UUID PRIMARY KEY, a TINYINT, b SMALLINT, c UTINYINT, d USMALLINT, e UINTEGER, f UBIGINT,
			g DATE, h TIME, i TIMESTAMP, j TIMESTAMP_NS);
		INSERT INTO ae VALUES ('7fff0000-0000-0000-0000-000000000001', -128,-32768,255,65535,4294967295,18446744073709551615,
			'2024-02-29','23:59:59.999999','1968-01-02 04:05:06.123456','2024-01-02 03:04:05.123456789');`)
	owner := open(t, source)
	pkg := filepath.Join(root, "no-key")
	if unknown, err := owner.BackupDuckDBLogical(t.Context(), pkg); unknown || err != nil {
		t.Fatalf("logical export failed: unknown=%v err=%v", unknown, err)
	}
	owner.Close()
	selected, err := reviewLogicalRestore(t.Context(), pkg)
	if err != nil || selected.version != logicalVersion3 || len(selected.tables) != 7 ||
		!selected.tables[0].Keyless || selected.tables[0].RowCount != 4 ||
		!selected.tables[3].Keyless || selected.tables[3].RowCount != 0 || selected.tables[4].Keyless {
		t.Fatal("incomplete evidence for keyless tables", err)
	}
	destination := filepath.Join(root, "no-key.duckdb")
	if err := restoreLogicalPackage(t.Context(), selected, destination); err != nil {
		t.Fatal(err)
	}
	if err := verifyLogicalRestoredCatalog(t.Context(), destination, selected.tables); err != nil {
		t.Fatal("restored keyless tables differ", err)
	}
	restored := open(t, destination)
	counts := mustRead(t, restored, `SELECT count(*), count(name), count(payload), count(*) FILTER (WHERE name='') FROM aa`)
	if len(counts.Rows) != 1 || *counts.Rows[0][0] != "4" || *counts.Rows[0][1] != "3" || *counts.Rows[0][2] != "3" || *counts.Rows[0][3] != "2" {
		t.Fatal("lost duplicate, NULL or empty values")
	}
	restored.Close()
	rewriteLogicalRestoreFixture(t, pkg, func(manifest *logicalPublishedManifest) {
		manifest.Tables[0].Keyless = false
	})
	if _, err := reviewLogicalRestore(t.Context(), pkg); !errors.Is(err, errLogicalRestorePackage) {
		t.Fatal("missing key declaration was not refused", err)
	}
}

func TestLogicalBackupAndRestorePreserveARTAndComments(t *testing.T) {
	root, source := logicalFixture(t, `
		COMMENT ON TABLE demo IS 'O''Neil; -- exact';
		COMMENT ON COLUMN demo.payload IS 'Money ''€''';
		CREATE UNIQUE INDEX by_value ON demo(label,payload);
		CREATE INDEX by_data ON demo(data);
		COMMENT ON INDEX by_data IS 'Binary';
		COMMENT ON TABLE empty IS '';
		CREATE INDEX by_v ON empty(v);`)
	owner := open(t, source)
	pkg := filepath.Join(root, "indexed")
	if unknown, err := owner.BackupDuckDBLogical(t.Context(), pkg); unknown || err != nil {
		t.Fatalf("logical export failed: unknown=%v err=%v", unknown, err)
	}
	owner.Close()
	selected, err := reviewLogicalRestore(t.Context(), pkg)
	if err != nil || selected.version != logicalVersion3 || len(selected.tables) != 2 {
		t.Fatal("expected a v3 index manifest", err)
	}
	demo := selected.tables[0]
	if demo.Comment == nil || *demo.Comment != "O'Neil; -- exact" || demo.Columns[1].Comment == nil || *demo.Columns[1].Comment != "Money '€'" ||
		len(demo.Indexes) != 2 || demo.Indexes[0].Name != "by_data" || demo.Indexes[0].Unique ||
		demo.Indexes[0].Comment == nil || *demo.Indexes[0].Comment != "Binary" || !demo.Indexes[1].Unique ||
		!slices.Equal(demo.Indexes[1].Columns, []string{"label", "payload"}) ||
		selected.tables[1].Comment == nil || *selected.tables[1].Comment != "" {
		t.Fatal("missing or reordered ART definition or comment")
	}
	destination := filepath.Join(root, "indexed.duckdb")
	if err := restoreLogicalPackage(t.Context(), selected, destination); err != nil {
		t.Fatal(err)
	}
	if err := verifyLogicalRestoredCatalog(t.Context(), destination, selected.tables); err != nil {
		t.Fatal("lost an ART definition or comment", err)
	}
	manifestPath := filepath.Join(pkg, logicalRestoreManifestName)
	original, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"duplicate name", "expression", "invalid comment", "changed uniqueness", "empty table comment"} {
		t.Run(scenario, func(t *testing.T) {
			if err := os.WriteFile(manifestPath, original, 0600); err != nil {
				t.Fatal(err)
			}
			rewriteLogicalRestoreFixture(t, pkg, func(m *logicalPublishedManifest) {
				switch scenario {
				case "duplicate name":
					m.Tables[1].Indexes[0].Name = "by_data"
				case "expression":
					m.Tables[0].Indexes[0].Columns[0] = "lower(label)"
				case "invalid comment":
					*m.Tables[0].Comment = "a\x00b"
				case "changed uniqueness":
					m.Tables[0].Indexes[1].Unique = false
				case "empty table comment":
					m.Tables[1].Comment = nil
				}
			})
			current, err := reviewLogicalRestore(t.Context(), pkg)
			if scenario != "changed uniqueness" && scenario != "empty table comment" {
				if !errors.Is(err, errLogicalRestorePackage) {
					t.Fatal("accepted malformed index metadata", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			refused := filepath.Join(root, "refused.duckdb")
			if err := restoreLogicalPackage(t.Context(), current, refused); !errors.Is(err, errLogicalProof) {
				t.Fatal("changed metadata matched original proof", err)
			}
			if _, err := os.Lstat(refused); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("published changed metadata")
			}
		})
	}
}
