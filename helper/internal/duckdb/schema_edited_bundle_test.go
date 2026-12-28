//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dbeer/helper/internal/schemabundle"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/schemaimport"
)

func TestDuckDBSchemaEditedBundleRebuildsTypedFactsAndRechecksAllFiles(t *testing.T) {
	file := schemaObjectsFixture(t, "")
	source := readSchemaObjects(t, file)
	before := snapshotBytes(t, file)
	dir := t.TempDir()
	bundle, err := schemabundle.Build(t.Context(), dir, source, []string{"main"}, RenderSchemaDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	var edited string
	for _, obj := range bundle.Manifest.Objects {
		path := filepath.Join(dir, obj.File.Path)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sql := string(data)
		switch obj.Ref.Name {
		case "status":
			sql = strings.Replace(sql, "'ready', 'closed'", "'closed', 'ready'", 1)
		case "invoice_id":
			sql = strings.Replace(sql, "INCREMENT BY 2", "INCREMENT BY 3", 1)
		case "orders":
			sql = strings.Replace(sql, `"total" AS "amount"`, `"qty" AS "amount"`, 1)
		case "facts":
			edited = path
			sql = strings.Replace(sql, "DEFAULT 2", "DEFAULT 3", 1)
			sql = strings.Replace(sql, `("id" * 2)`, `("id" + 2)`, 1)
			sql = strings.Replace(sql, `  PRIMARY KEY`, "  \"optional\" UUID,\n  PRIMARY KEY", 1)
			sql += "CREATE INDEX \"lookup\" ON \"main\".\"facts\" ((system.main.lower(\"note\")), \"qty\");\n"
		default:
			continue
		}
		if string(data) == sql {
			t.Fatal("missing fixture edit", obj.Ref.Name)
		}
		if err := os.WriteFile(path, []byte(sql), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := schemaimport.Read(t.Context(), schemabundle.Source{Path: dir}, t.TempDir(), RenderSchemaDefinition); err == nil {
		t.Fatal("unreviewed SQL edits accepted")
	}
	probe := schemabundle.Source{Path: dir, AllowSQLChanges: true}
	imported, err := schemaimport.Read(t.Context(), probe, t.TempDir(), RenderSchemaDefinition)
	if err != nil || !imported.Summary.Complete || imported.Summary.ModifiedSQL != 4 || !imported.Summary.Source.Valid(false) {
		t.Fatal("strict DuckDB edited import failed", err)
	}
	retained, err := schemaimport.Read(t.Context(), imported.Summary.Source, t.TempDir(), RenderSchemaDefinition)
	if err != nil {
		t.Fatal("reimport", err)
	}
	expected := readSchemaObjects(t, schemaFixture(t,
		`CREATE TYPE status AS ENUM ('closed','ready','O''Brien')`,
		`CREATE SEQUENCE invoice_id START 5 INCREMENT BY 3`,
		`CREATE TABLE facts(id BIGINT PRIMARY KEY DEFAULT nextval('invoice_id'), qty INTEGER DEFAULT 3,
			state ENUM('ready','closed','O''Brien') DEFAULT 'ready', total BIGINT GENERATED ALWAYS AS (id+2), note VARCHAR DEFAULT 'quoted''value',
			lower_note VARCHAR GENERATED ALWAYS AS(lower(note)), flags BOOLEAN DEFAULT false,
			day DATE DEFAULT CURRENT_DATE, at_time TIMESTAMP DEFAULT now(), amount DECIMAL(8,3) DEFAULT 1.25, optional UUID)`,
		`CREATE INDEX lookup ON facts((system.main.lower(note)),qty)`,
		`CREATE VIEW orders AS SELECT id,state,qty AS amount FROM facts`,
		`CREATE VIEW all_items AS SELECT * FROM facts`,
		`COMMENT ON VIEW orders IS 'read '' data'`,
		`COMMENT ON TYPE status IS 'ordered enum'`,
		`COMMENT ON SEQUENCE invoice_id IS 'ordered invoices'`))
	if report := schemaPlanReport(t, retained.Capture, expected); !report.Summary.FullEquality {
		for _, diff := range report.Differences {
			t.Log(diff.Property)
		}
		t.Fatal("edited bundle does not reproduce independently captured native facts", len(expected.Issues))
	}
	if !bytes.Equal(before, snapshotBytes(t, file)) {
		t.Fatal("offline import changed live file")
	}
	original, err := os.ReadFile(edited)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(original), "DEFAULT 3", "DEFAULT 4", 1)
	if err := os.WriteFile(edited, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := schemaimport.Read(t.Context(), imported.Summary.Source, t.TempDir(), RenderSchemaDefinition); !errors.Is(err, schemaimport.ErrChanged) {
		t.Fatal("changed SQL escaped content binding", err)
	}
	for i, attack := range []string{
		changed + "DROP TABLE facts;\n", changed + "-- trailing comment\n", strings.Replace(changed, "DEFAULT 4", "DEFAULT random()", 1),
		strings.Replace(changed, `("id" + 2)`, `read_csv('/synthetic')`, 1),
		strings.Replace(changed, "system.main.lower", "system.main.uppercase", 1),
		strings.Replace(changed, "system.main.lower", "lower", 1),
		strings.Replace(changed, `"optional" UUID`, `"ID" UUID`, 1),
		strings.Replace(changed, `"optional" UUID`, `"optional" UUID CHECK (false)`, 1),
		strings.Replace(changed, `PRIMARY KEY ("id")`, `UNIQUE ("id")`, 1),
		strings.Replace(changed, "nextval('invoice_id')", "nextval('other')", 1),
	} {
		if attack == changed {
			t.Fatal("missing edit", i)
		}
		if err := os.WriteFile(edited, []byte(attack), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := schemaimport.Read(t.Context(), probe, t.TempDir(), RenderSchemaDefinition); err == nil {
			t.Fatal("unsafe SQL accepted", i)
		}
	}
	if err := os.Remove(edited); err != nil {
		t.Fatal(err)
	}
	if _, err := schemaimport.Read(t.Context(), probe, t.TempDir(), RenderSchemaDefinition); err == nil {
		t.Fatal("missing definition accepted")
	}
}

func TestDuckDBSchemaEditedBundleKeepsExactCompositeForeignKeys(t *testing.T) {
	file := schemaFixture(t, `CREATE TABLE zparent (id BIGINT, category INTEGER NOT NULL, label VARCHAR, PRIMARY KEY (category,id), UNIQUE(label), UNIQUE(id))`,
		`CREATE TABLE achild (id BIGINT, category INTEGER, amount DECIMAL(38,4), other BIGINT, FOREIGN KEY(category,id) REFERENCES zparent(category,id), FOREIGN KEY(other) REFERENCES zparent(id))`)
	dir := t.TempDir()
	bundle, err := schemabundle.Build(t.Context(), dir, readSchemaObjects(t, file), []string{"main"}, RenderSchemaDefinition)
	if err != nil || !bundle.Manifest.Complete {
		t.Fatal("missing complete keys", err)
	}
	defer bundle.Close()
	for _, obj := range bundle.Manifest.Objects {
		if obj.Ref.Name != "achild" {
			continue
		}
		path := filepath.Join(dir, obj.File.Path)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		edited := strings.Replace(string(data), "DECIMAL(38,4)", "UHUGEINT", 1)
		if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
			t.Fatal(err)
		}
		src := schemabundle.Source{Path: dir, AllowSQLChanges: true}
		imported, err := schemaimport.Read(t.Context(), src, t.TempDir(), RenderSchemaDefinition)
		if err != nil || !imported.Summary.Complete || imported.Summary.ModifiedSQL != 1 {
			t.Fatal("editable scalar", err)
		}
		s := imported.Summary
		imported.Capture.Context.Origin = &sc.HistoricalOrigin{Kind: "editedBundle", Label: s.Label, ManifestSHA256: s.Source.ManifestSHA256, ContentSHA256: s.Source.ContentSHA256, ModifiedSQL: 1}
		target := readSchemaObjects(t, schemaFixture(t, `CREATE TABLE unrelated(n INTEGER)`))
		plan, err := RenderSynchronizationSchema(t.Context(), schemaPlanReport(t, imported.Capture, target))
		if err != nil || len(plan.Steps) != 3 || plan.Steps[1].DuckDBCreate == nil || len(plan.Steps[1].DependsOn) != 1 ||
			strings.Count(plan.Steps[1].SQL, "FOREIGN KEY") != 2 || !strings.Contains(plan.Steps[1].SQL, "UHUGEINT") {
			t.Fatal("lost typed reviewed dependency", err)
		}
		if err := os.WriteFile(path, []byte(strings.Replace(edited, "BIGINT", "INTEGER", 1)), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := schemaimport.Read(t.Context(), src, t.TempDir(), RenderSchemaDefinition); err == nil {
			t.Fatal("foreign-key type drift accepted")
		}
		return
	}
	t.Fatal("missing child")
}

func TestDuckDBSchemaEditedBundleBindsCommentsToReorderedColumnsAndObjects(t *testing.T) {
	before := readSchemaObjects(t, schemaFixture(t,
		`CREATE TYPE state AS ENUM ('ready','closed')`,
		`CREATE SEQUENCE ticket START 5`,
		`CREATE TABLE facts(id BIGINT PRIMARY KEY, expired VARCHAR, label VARCHAR)`,
		`CREATE INDEX lookup ON facts(label)`,
		`CREATE VIEW labels AS SELECT id,label FROM facts`,
		`COMMENT ON SEQUENCE ticket IS 'remove'`,
		`COMMENT ON TABLE facts IS 'old table'`,
		`COMMENT ON COLUMN facts.id IS 'remove'`,
		`COMMENT ON COLUMN facts.expired IS 'remove'`,
		`COMMENT ON INDEX lookup IS 'old index'`))
	after := readSchemaObjects(t, schemaFixture(t,
		`CREATE TYPE state AS ENUM ('ready','closed')`,
		`CREATE SEQUENCE ticket START 5`,
		`CREATE TABLE facts(label VARCHAR, id BIGINT PRIMARY KEY)`,
		`CREATE INDEX lookup ON facts(label)`,
		`CREATE VIEW labels AS SELECT id,label FROM facts`,
		`COMMENT ON TYPE state IS 'exact '' type'`,
		`COMMENT ON VIEW labels IS 'NULL'`,
		`COMMENT ON TABLE facts IS 'quoted ''; DROP TABLE facts; --'`,
		`COMMENT ON COLUMN facts.label IS ''`,
		`COMMENT ON INDEX lookup IS 'new index'`))
	dir := t.TempDir()
	bundle, err := schemabundle.Build(t.Context(), dir, before, []string{"main"}, RenderSchemaDefinition)
	if err != nil || !bundle.Manifest.Complete {
		t.Fatal("incomplete original bundle", err)
	}
	defer bundle.Close()
	var table, definition string
	for _, obj := range bundle.Manifest.Objects {
		path := filepath.Join(dir, obj.File.Path)
		def, err := RenderSchemaDefinition(t.Context(), after, obj.Ref)
		if err != nil || def.Limited || def.SQL == "" {
			t.Fatal("missing revised definition", err)
		}
		if obj.Ref.Kind == "table" {
			table, definition = path, def.SQL
		}
		if err := os.WriteFile(path, []byte(def.SQL), 0600); err != nil {
			t.Fatal(err)
		}
	}
	source := schemabundle.Source{Path: dir, AllowSQLChanges: true}
	imported, err := schemaimport.Read(t.Context(), source, t.TempDir(), RenderSchemaDefinition)
	if err != nil || !imported.Summary.Complete || imported.Summary.ModifiedSQL != 4 {
		t.Fatal("edited comments or column order rejected", err)
	}
	if report := schemaPlanReport(t, imported.Capture, after); !report.Summary.FullEquality {
		t.Fatal("stale fields after replacing comments, reordering and removing a column", len(report.Differences))
	}
	target := readSchemaObjects(t, schemaFixture(t, `CREATE TABLE occupied(id INTEGER)`))
	plan, err := RenderSynchronizationSchema(t.Context(), schemaPlanReport(t, imported.Capture, target))
	if err != nil || len(plan.Steps) != 6 {
		t.Fatal("missing typed comment plan", err)
	}
	var statements []string
	for _, step := range plan.Steps {
		if !step.Manual {
			if step.DuckDBObject == nil || step.DuckDBCreate != nil {
				t.Fatal("SQL-only comments escaped into a managed draft")
			}
			statements = append(statements, step.SQL)
		}
	}
	if len(statements) != 5 {
		t.Fatal("missing comment dependencies")
	}
	rebuilt := readSchemaObjects(t, schemaFixture(t, statements...))
	if report := schemaPlanReport(t, rebuilt, after); !report.Summary.FullEquality {
		t.Fatal("reviewed comment SQL changed the object definitions", len(report.Differences))
	}
	plan.Steps[0].SQL += "\nDROP TABLE occupied;"
	if plan.Validate() == nil {
		t.Fatal("extra SQL following a comment was accepted")
	}
	for i, attack := range []string{
		strings.Replace(definition, `"facts"."label" IS`, `"other"."label" IS`, 1),
		strings.Replace(definition, `"lookup" IS`, `"other" IS`, 1),
		strings.Replace(definition, `IS 'new index'`, `IS 'new'; DROP TABLE facts`, 1),
		strings.Replace(definition, `"id" BIGINT`, `"other" BIGINT`, 1),
		strings.Replace(definition, `"label" VARCHAR`, `"other" VARCHAR`, 1),
		definition + "COMMENT ON TABLE \"main\".\"facts\" IS 'second';\n",
	} {
		if attack == definition {
			t.Fatal("missing attack fixture", i)
		}
		if err := os.WriteFile(table, []byte(attack), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := schemaimport.Read(t.Context(), source, t.TempDir(), RenderSchemaDefinition); err == nil {
			t.Fatal("edited file escaped owner or dependency validation", i)
		}
	}
}

func TestDuckDBSchemaEditedBundleRetainsIndexedCreateDependencies(t *testing.T) {
	source := readSchemaObjects(t, schemaFixture(t,
		`CREATE TABLE parent (id BIGINT, category INTEGER NOT NULL, label VARCHAR, PRIMARY KEY (category,id), UNIQUE(label), UNIQUE(id))`,
		`CREATE TABLE child (id BIGINT, category INTEGER, amount DECIMAL(38,4), other BIGINT, FOREIGN KEY(category,id) REFERENCES parent(category,id), FOREIGN KEY(other) REFERENCES parent(id))`,
		`CREATE TABLE dates ("date value" TIMESTAMP_NS, "label ""raw""" VARCHAR, bytes BLOB)`,
		`CREATE INDEX by_category ON parent(category,id)`,
		`CREATE INDEX by_label ON parent((system.main.lower(label)),id)`,
		`CREATE UNIQUE INDEX by_date ON dates((system.main.year("date value")),(system.main.length("label ""raw""")))`,
		`CREATE VIEW ids AS SELECT id FROM parent`))
	target := readSchemaObjects(t, schemaFixture(t, `CREATE TABLE existing(id INTEGER)`))
	report := schemaPlanReport(t, source, target)
	plan, err := RenderSynchronizationSchema(t.Context(), report)
	if err != nil || !report.Summary.Complete {
		t.Fatal("incomplete indexed plan", err, len(source.Issues))
	}
	var statements []string
	var indexSteps []int
	for i, step := range plan.Steps {
		if step.Manual {
			continue
		}
		if step.DuckDBObject != nil && step.DuckDBObject.Index != nil {
			indexSteps = append(indexSteps, i)
			if len(step.DependsOn) != 1 {
				t.Fatal("unbound index")
			}
		}
		statements = append(statements, step.SQL)
	}
	if len(statements) != 7 || len(indexSteps) != 3 {
		t.Fatal("missing indexes", len(statements), len(indexSteps))
	}
	if !schemaPlanReport(t, source, readSchemaObjects(t, schemaFixture(t, statements...))).Summary.FullEquality {
		t.Fatal("typed indexed plan lost metadata")
	}
	step := &plan.Steps[indexSteps[0]]
	step.DependsOn = nil
	if plan.Validate() == nil {
		t.Fatal("index missing table dependency")
	}
}

func TestDuckDBSchemaEditedBundleTypedDefaultsAndQuotedGeneratedColumns(t *testing.T) {
	original := schemaFixture(t, `CREATE TABLE types(
		a TINYINT DEFAULT -128, b SMALLINT DEFAULT 32767, c UTINYINT DEFAULT 255, d USMALLINT DEFAULT 65535,
		e UINTEGER DEFAULT 4294967295, f UBIGINT DEFAULT 18446744073709551615,
		g HUGEINT DEFAULT CAST('-170141183460469231731687303715884105728' AS HUGEINT),
		h UHUGEINT DEFAULT CAST('340282366920938463463374607431768211455' AS UHUGEINT),
		i UUID DEFAULT CAST('ee4856e0-1efc-4479-aea7-3bb6af352ae9' AS UUID), j DATE DEFAULT CURRENT_DATE, k TIME, l TIME_NS,
		m TIMESTAMP_S, n TIMESTAMP_MS, o TIMESTAMP, p TIMESTAMP_NS DEFAULT CAST('1969-12-31 23:59:59.999999999' AS TIMESTAMP_NS))`,
		`CREATE TABLE labels("note ""raw""" VARCHAR DEFAULT 'quoted''value', "counted id" INTEGER,
			normalized VARCHAR GENERATED ALWAYS AS(upper("note ""raw""")), next_id INTEGER GENERATED ALWAYS AS("counted id"+1))`)
	source := readSchemaObjects(t, original)
	target := readSchemaObjects(t, schemaFixture(t, `CREATE TABLE unrelated(n INTEGER)`))
	report := schemaPlanReport(t, source, target)
	plan, err := RenderSynchronizationSchema(t.Context(), report)
	if err != nil || !report.Summary.Complete || len(plan.Steps) != 3 || plan.Steps[0].DuckDBCreate == nil || plan.Steps[1].DuckDBCreate == nil {
		t.Fatal("typed scalar defaults or quoted expressions missing", err, len(source.Issues))
	}
	rebuilt := readSchemaObjects(t, schemaFixture(t, plan.Steps[0].SQL, plan.Steps[1].SQL))
	if !schemaPlanReport(t, source, rebuilt).Summary.FullEquality {
		t.Fatal("typed defaults differ after render")
	}
}

func TestDuckDBSchemaMixedSequenceEnumAndForeignKeysReview(t *testing.T) {
	source := readSchemaObjects(t, schemaFixture(t,
		`CREATE SEQUENCE ticket_number INCREMENT BY 2 START 5`,
		`CREATE TABLE teams (id INTEGER, team_no INTEGER, PRIMARY KEY (id, team_no), UNIQUE(team_no))`,
		`CREATE TABLE tickets (id BIGINT PRIMARY KEY DEFAULT nextval('main.ticket_number'), team INTEGER, num INTEGER,
			status ENUM('open','done') DEFAULT 'open', FOREIGN KEY (team,num) REFERENCES teams(id,team_no),
			FOREIGN KEY (num) REFERENCES teams(team_no))`,
		`CREATE INDEX ticket_teams ON tickets(team,num)`,
		`CREATE TABLE history (id BIGINT PRIMARY KEY, ref BIGINT REFERENCES tickets(id))`))
	target := readSchemaObjects(t, schemaFixture(t, `CREATE TABLE unrelated(n INTEGER)`))
	plan, err := RenderSynchronizationSchema(t.Context(), schemaPlanReport(t, source, target))
	if err != nil {
		t.Fatal("missing mixed plan", err)
	}
	var statements []string
	for _, step := range plan.Steps {
		if !step.Manual {
			statements = append(statements, step.SQL)
		}
	}
	if len(statements) != 5 || plan.Steps[2].DuckDBObject == nil || plan.Steps[2].DuckDBObject.Table == nil ||
		len(plan.Steps[2].DependsOn) != 2 || plan.Steps[2].DependsOn[0] != plan.Steps[0].ID || plan.Steps[2].DependsOn[1] != plan.Steps[1].ID ||
		len(plan.Steps[3].DependsOn) != 1 || plan.Steps[3].DependsOn[0] != plan.Steps[2].ID {
		t.Fatal("omitted or reordered sequence or foreign key dependency", len(statements))
	}
	rebuilt := readSchemaObjects(t, schemaFixture(t, statements...))
	if !schemaPlanReport(t, source, rebuilt).Summary.FullEquality {
		t.Fatal("mixed plan did not preserve the source")
	}
	plan.Steps[2].DependsOn = plan.Steps[2].DependsOn[:1]
	if plan.Validate() == nil {
		t.Fatal("mixed child lost its parent dependency")
	}
}
