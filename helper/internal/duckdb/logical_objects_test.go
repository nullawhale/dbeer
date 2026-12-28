//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

const logicalExtendedSchema = `
 CREATE SEQUENCE plain START 5;
 CREATE TABLE additional (i INTEGER DEFAULT -2147483648, u UBIGINT DEFAULT 18446744073709551615, a SMALLINT, b SMALLINT AS (a), t TIMESTAMP DEFAULT now(), ts TIMESTAMP DEFAULT CURRENT_TIMESTAMP, bdy VARCHAR DEFAULT '', x VARCHAR AS (lower(bdy)), fin BIGINT DEFAULT nextval('main.plain'));
 CREATE SEQUENCE used START 5 INCREMENT BY 2 MAXVALUE 100;
 CREATE SEQUENCE negative START -3 INCREMENT BY -2 MINVALUE -100 MAXVALUE -1 CYCLE;
 CREATE TABLE facts(id BIGINT PRIMARY KEY DEFAULT nextval('used'), amt INTEGER DEFAULT (-2), cost DECIMAL(10,3) DEFAULT 1.230, state BOOLEAN DEFAULT true, flag BOOLEAN DEFAULT false,
 body VARCHAR DEFAULT 'J''K', event_time TIMESTAMP DEFAULT CURRENT_TIMESTAMP, valid DATE DEFAULT DATE '2024-05-01', z INTEGER DEFAULT NULL, label VARCHAR GENERATED ALWAYS AS (body), x BIGINT GENERATED ALWAYS AS (id*2), y AS (amt + 1));
 INSERT INTO facts(body) VALUES ('x'),('y');
 CREATE VIEW choice AS SELECT id, body FROM facts;
 CREATE VIEW choice2 AS SELECT * FROM main.facts;
 CREATE VIEW choice3 AS SELECT id AS nextid, "body" AS summary FROM main.facts;
 CREATE TYPE status AS ENUM ('yay','nay');
 CREATE TABLE items(id INTEGER, category status DEFAULT 'yay', other ENUM('ok','good'), f FLOAT, d DOUBLE, t TIMESTAMPTZ);
 INSERT INTO items VALUES (1,'yay','ok',1.2,2.1, '2024-01-01 01:02:03+03'),(2,'nay','good','-0.0','Infinity',NULL);
 COMMENT ON SEQUENCE plain IS 'abc'; COMMENT ON VIEW choice IS 'def'; COMMENT ON TYPE status IS 'ghi';`

func TestLogicalExtendedBackup(t *testing.T) {
	root, file := logicalFixture(t, logicalExtendedSchema)
	owner := open(t, file)
	if _, err := reviewedLogicalCatalog(t.Context(), owner.conn); err != nil {
		t.Fatal("source", err)
	}
	before := snapshotBytes(t, file)
	pkg := filepath.Join(root, "package")
	if _, err := owner.BackupDuckDBLogical(t.Context(), pkg); err != nil {
		t.Fatal("export", err)
	}
	owner.Close()
	if !bytes.Equal(before, snapshotBytes(t, file)) {
		t.Fatal("modified original file")
	}
	selection, err := reviewLogicalRestore(t.Context(), pkg)
	if err != nil || selection.version != logicalVersion4 {
		t.Fatal("expected v4", err)
	}
	review := logicalRestoreWorkerReview(selection)
	if !review.Valid() || review.Objects == nil || *review.Objects != (protocol.DuckDBLogicalObjects{Sequences: 3, EnumTypes: 1, Views: 3, Defaults: 16, Generated: 5}) {
		t.Fatal("missing or inaccurate object summary")
	}
	destination := filepath.Join(root, "restored.duckdb")
	if err := restoreLogicalPackage(t.Context(), selection, destination); err != nil {
		t.Fatal("restore", err)
	}
	database, err := openNativeFile(destination, "READ_WRITE")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(&database)
	var conn db.Connection
	if db.Connect(database, &conn) != db.StateSuccess {
		t.Fatal("connection")
	}
	defer db.Disconnect(&conn)
	if err := logicalNativeExec(t.Context(), conn, "INSERT INTO facts DEFAULT VALUES"); err != nil {
		t.Fatal(err)
	}
	s := &Session{conn: conn}
	_, rows, err := s.catalogQuery(t.Context(), "SELECT id, label, x, y FROM choice2 WHERE id=9")
	if err != nil || len(rows) != 1 || rows[0][1] != "J'K" || rows[0][2] != int64(18) || rows[0][3] != int64(-1) {
		t.Fatal("sequence or generated values did not survive", err)
	}
}

func TestLogicalExtendedRefusesChangedObjectsAndScriptFields(t *testing.T) {
	root, src := logicalFixture(t, logicalExtendedSchema)
	owner := open(t, src)
	pkg := filepath.Join(root, "bundle")
	if _, err := owner.BackupDuckDBLogical(t.Context(), pkg); err != nil {
		t.Fatal(err)
	}
	owner.Close()
	original, err := reviewLogicalRestore(t.Context(), pkg)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pkg, logicalRestoreManifestName)
	body, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"downgrade", "sequence name", "sequence overflow", "missing sequence", "type", "duplicate label", "enum smuggling",
		"projection", "unknown table", "unknown column", "duplicate alias", "number", "expression", "generated", "generated chain",
		"valid changed default", "valid changed type", "valid changed projection", "valid changed sequence", "valid changed generated"} {
		t.Run(scenario, func(t *testing.T) {
			if err := os.WriteFile(manifestPath, body, 0600); err != nil {
				t.Fatal(err)
			}
			rewriteLogicalRestoreFixture(t, pkg, func(manifest *logicalPublishedManifest) {
				facts := manifest.Tables[3]
				if facts.Name != "facts" {
					t.Fatal("unexpected fixture")
				}
				switch scenario {
				case "downgrade":
					manifest.FormatVersion = logicalVersion3
				case "sequence name":
					manifest.Sequences[0].Name = "a'); DROP TABLE facts; --"
				case "sequence overflow":
					manifest.Sequences[2].Increment = math.MaxInt64
				case "missing sequence":
					facts.Columns[0].Default.Value = "main.missing"
				case "type":
					manifest.Types[0].Name = "e; SELECT 1"
				case "duplicate label":
					manifest.Types[0].Labels[1] = manifest.Types[0].Labels[0]
				case "enum smuggling":
					facts.Columns[2].Labels = []string{"extra"}
				case "projection":
					manifest.Views[0].Columns[0].Alias = "q FROM demo; DROP TABLE facts; --"
				case "unknown table":
					manifest.Views[0].Table = "missing"
				case "unknown column":
					manifest.Views[0].Columns[0].Column = "missing"
				case "duplicate alias":
					manifest.Views[0].Columns[0].Alias = "body"
				case "number":
					facts.Columns[1].Default.Value = "2); DROP TABLE facts; --"
				case "expression":
					facts.Columns[1].Default.Kind = "sql"
				case "generated":
					facts.Columns[10].Generated.Operation = "* 2); DROP TABLE facts; --"
				case "generated chain":
					facts.Columns[10].Generated.Source = "x"
				case "valid changed default":
					facts.Columns[1].Default.Value = "7"
				case "valid changed type":
					manifest.Types[0].Labels[1] = "different"
				case "valid changed projection":
					manifest.Views[0].Columns[0].Alias = "forged"
				case "valid changed sequence":
					manifest.Sequences[1].Next = 6
				case "valid changed generated":
					*facts.Columns[10].Generated.Operand = 4
				}
			})
			destination := filepath.Join(root, "rejected.duckdb")
			if err := restoreLogicalPackage(t.Context(), original, destination); !errors.Is(err, errLogicalRestorePackage) {
				t.Fatal("stale review", err)
			}
			changed, err := reviewLogicalRestore(t.Context(), pkg)
			if strings.HasPrefix(scenario, "valid changed") {
				if err != nil {
					t.Fatal("expected a well-formed edited manifest", err)
				}
				if err := restoreLogicalPackage(t.Context(), changed, destination); !errors.Is(err, errLogicalProof) {
					t.Fatal("changed objects did not invalidate the row proof", err)
				}
			} else if !errors.Is(err, errLogicalRestorePackage) {
				t.Fatal("admitted invalid typed metadata", err)
			}
			if _, err := os.Stat(destination); !os.IsNotExist(err) {
				t.Fatal("published rejected database")
			}
		})
	}
}

func TestLogicalExtendedSQLLookingValuesStayData(t *testing.T) {
	root, src := logicalFixture(t, `
        CREATE TYPE alert AS ENUM ('ok','quoted''value');
        CREATE TABLE logbook(id INTEGER, message VARCHAR DEFAULT 'quoted''; DROP TABLE demo; --',
            normalized VARCHAR AS (upper(message)));
        INSERT INTO logbook(id) VALUES (10);
        CREATE VIEW display AS SELECT message, normalized FROM logbook;
        COMMENT ON VIEW display IS 'text''; DROP TABLE demo; --';`)
	owner := open(t, src)
	pkg := filepath.Join(root, "bundle")
	if _, err := owner.BackupDuckDBLogical(t.Context(), pkg); err != nil {
		t.Fatal(err)
	}
	owner.Close()
	rewriteLogicalRestoreFixture(t, pkg, func(manifest *logicalPublishedManifest) {
		for i, file := range manifest.Artifacts {
			if !strings.HasSuffix(file.Name, ".sql") {
				continue
			}
			// A well-hashed script must never participate in a selected restore.
			body := []byte("DROP TABLE demo;\n")
			if err := os.WriteFile(filepath.Join(pkg, file.Name), body, 0600); err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(body)
			manifest.Artifacts[i].Bytes = int64(len(body))
			manifest.Artifacts[i].SHA256 = hex.EncodeToString(digest[:])
		}
	})
	selection, err := reviewLogicalRestore(t.Context(), pkg)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, "restored.duckdb")
	if err := restoreLogicalPackage(t.Context(), selection, destination); err != nil {
		t.Fatal(err)
	}
	restored := open(t, destination)
	rows := mustRead(t, restored, "SELECT message FROM display, demo WHERE demo.id=1").Rows
	if len(rows) != 1 || rows[0][0] == nil || *rows[0][0] != "quoted'; DROP TABLE demo; --" {
		t.Fatal("literal data was lost")
	}
}
