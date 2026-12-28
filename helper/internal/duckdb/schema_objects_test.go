//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dbeer/helper/internal/schemabundle"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/schemaimport"
	"dbeer/helper/internal/syncplan"
)

func schemaObjectsFixture(t *testing.T, change string) string {
	t.Helper()
	statements := []string{
		`CREATE TYPE status AS ENUM ('ready','closed','O''Brien')`,
		`CREATE SEQUENCE invoice_id START 5 INCREMENT BY 2`,
		`CREATE TABLE facts(id BIGINT PRIMARY KEY DEFAULT nextval('invoice_id'), qty INTEGER DEFAULT 2,
			state status DEFAULT 'ready', total BIGINT GENERATED ALWAYS AS (id*2), note VARCHAR DEFAULT 'quoted''value',
			lower_note VARCHAR GENERATED ALWAYS AS(lower(note)), flags BOOLEAN DEFAULT false,
			day DATE DEFAULT CURRENT_DATE, at_time TIMESTAMP DEFAULT now(), amount DECIMAL(8,3) DEFAULT 1.25)`,
		`CREATE VIEW orders AS SELECT id, state, total AS amount FROM facts`,
		`CREATE VIEW all_items AS SELECT * FROM facts`,
		`COMMENT ON VIEW orders IS 'read '' data'`,
		`COMMENT ON TYPE status IS 'ordered enum'`,
		`COMMENT ON SEQUENCE invoice_id IS 'ordered invoices'`,
	}
	switch change {
	case "labels":
		statements[0] = strings.Replace(statements[0], "'ready','closed'", "'closed','ready'", 1)
	case "sequence":
		statements[1] = strings.Replace(statements[1], "INCREMENT BY 2", "INCREMENT BY 3", 1)
	case "default":
		statements[2] = strings.Replace(statements[2], "DEFAULT 2", "DEFAULT 3", 1)
	case "generated":
		statements[2] = strings.Replace(statements[2], "id*2", "id+2", 1)
	case "view":
		statements[3] = strings.Replace(statements[3], "total AS amount", "qty AS amount", 1)
	}
	return schemaFixture(t, statements...)
}

func readSchemaObjects(t *testing.T, path string) sc.Capture {
	t.Helper()
	owner := open(t, path)
	limits := sc.DefaultLimits()
	sink := sc.NewCollector(t.Context(), limits)
	if err := owner.ReadSchema(t.Context(), sc.CaptureSpec{Schemas: []string{"main"}, Limits: limits, DuckDBObjects: true}, sink); err != nil {
		t.Fatal(err)
	}
	return sink.Capture
}

func TestDuckDBSchemaObjectsRenderCompareAndRecreate(t *testing.T) {
	file := schemaObjectsFixture(t, "")
	before := snapshotBytes(t, file)
	source := readSchemaObjects(t, file)
	if len(source.Issues) > 0 || !source.IncludesDuckDBObjects() || len(source.Types) != 1 || len(source.Sequences) != 1 || len(source.Tables) != 3 {
		t.Fatalf("typed capture facts missing: issues=%v", source.Issues)
	}
	dir := t.TempDir()
	bundle, err := schemabundle.Build(t.Context(), dir, source, []string{"main"}, RenderSchemaDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	if bundle.Manifest.FormatVersion != 3 || !bundle.Manifest.Complete || bundle.Summary.Included != 6 || slices.Contains(bundle.Manifest.ExcludedObjectKinds, "views") {
		t.Fatalf("extended bundle incomplete: %+v", bundle.Manifest.Objects)
	}
	verified, err := schemaimport.Read(t.Context(), schemabundle.Source{Path: dir}, t.TempDir(), RenderSchemaDefinition)
	if err != nil || !verified.Summary.Complete || !verified.Summary.Source.DuckDBObjects {
		t.Fatal("verified import failed", err)
	}
	if _, err := schemaimport.Read(t.Context(), verified.Summary.Source, t.TempDir(), RenderSchemaDefinition); err != nil {
		t.Fatal(err)
	}
	legacy := verified.Summary.Source
	legacy.DuckDBObjects = false
	if _, err := schemaimport.Read(t.Context(), legacy, t.TempDir(), RenderSchemaDefinition); !errors.Is(err, schemaimport.ErrChanged) {
		t.Fatal("unnegotiated source accepted", err)
	}
	var statements []string
	for _, kind := range []string{"type", "sequence", "table", "view"} {
		for _, object := range bundle.Manifest.Objects {
			if object.Ref.Kind != kind {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, object.File.Path))
			if err != nil {
				t.Fatal(err)
			}
			statements = append(statements, string(data))
		}
	}
	rebuilt := readSchemaObjects(t, schemaFixture(t, statements...))
	for _, left := range []sc.Capture{source, verified.Capture} {
		result := schemaPlanReport(t, left, rebuilt)
		if !result.Summary.Complete || !result.Summary.FullEquality || result.Summary.EqualObjects != 5 || slices.Contains(result.Summary.Scope.ExcludedObjectKinds, "views") {
			t.Fatalf("round trip differed: %+v", result.Differences)
		}
	}
	for _, change := range []string{"labels", "sequence", "default", "generated", "view"} {
		other := readSchemaObjects(t, schemaObjectsFixture(t, change))
		summary := schemaPlanReport(t, verified.Capture, other).Summary
		if summary.FullEquality || !summary.Complete || summary.DifferenceCount < 1 {
			t.Errorf("missing change %s", change)
		}
	}
	if !bytes.Equal(before, snapshotBytes(t, file)) {
		t.Fatal("read-only comparison modified source")
	}
}

func TestDuckDBSchemaObjectsRetainPartialGates(t *testing.T) {
	plain := readSchemaObjects(t, schemaFixture(t, `CREATE TABLE sample(id BIGINT)`))
	for _, ddl := range []string{
		`CREATE VIEW arbitrary AS SELECT * FROM sample WHERE id>0`,
		`CREATE TABLE special (value BIGINT DEFAULT abs(-7))`,
		`CREATE TABLE extra(id INTEGER, amount INTEGER GENERATED ALWAYS AS (id / 3))`,
		`CREATE TYPE unsupported AS VARCHAR`,
		`CREATE VIEW invalid AS SELECT id FROM sample; DROP TABLE sample`,
	} {
		unsupported := readSchemaObjects(t, schemaFixture(t, `CREATE TABLE sample(id BIGINT)`, ddl))
		report := schemaPlanReport(t, unsupported, plain)
		if report.Summary.Complete || report.Summary.FullEquality {
			t.Fatal("unsupported capture became complete")
		}
		if _, err := RenderSynchronizationSchema(t.Context(), report); !errors.Is(err, syncplan.ErrInvalid) {
			t.Fatal("unsupported capture produced a plan")
		}
	}
}

func TestDuckDBSchemaObjectsCreatePlanRebuildsDependencies(t *testing.T) {
	file := schemaFixture(t,
		`CREATE TYPE status AS ENUM ('ready','closed')`,
		`CREATE SEQUENCE invoice_id START 5 INCREMENT BY 2`,
		`CREATE TABLE facts(id BIGINT PRIMARY KEY DEFAULT nextval('invoice_id'), qty INTEGER DEFAULT 2, state status DEFAULT 'ready', total BIGINT GENERATED ALWAYS AS (id*2))`,
		`CREATE TABLE ordinary(id INTEGER PRIMARY KEY, label VARCHAR DEFAULT 'quoted''value',qty INTEGER DEFAULT 2, total INTEGER GENERATED ALWAYS AS(qty+2))`,
		`INSERT INTO facts(qty) VALUES(10),(20)`,
		`CREATE VIEW orders AS SELECT id,state,total AS amount FROM facts`)
	source := readSchemaObjects(t, file)
	destination := readSchemaObjects(t, schemaFixture(t, `CREATE TABLE existing(id INTEGER)`))
	dir := t.TempDir()
	bundle, err := schemabundle.Build(t.Context(), dir, source, []string{"main"}, RenderSchemaDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	imported, err := schemaimport.Read(t.Context(), schemabundle.Source{Path: dir}, t.TempDir(), RenderSchemaDefinition)
	if err != nil || !imported.Summary.Complete {
		t.Fatal("verified import failed", err)
	}
	for _, capture := range []sc.Capture{source, imported.Capture} {
		report := schemaPlanReport(t, capture, destination)
		plan, err := RenderSynchronizationSchema(t.Context(), report)
		if err != nil || len(plan.Steps) != 6 {
			t.Fatalf("missing typed CREATE objects (%d): %v, differences=%+v", len(plan.Steps), err, report.Differences)
		}
		var statements []string
		for i, step := range plan.Steps {
			if step.Manual {
				if i != 5 {
					t.Fatalf("unplanned object: %s (%s)", step.Title, step.Reason)
				}
				continue
			}
			if step.DuckDBCreate == nil && step.DuckDBObject == nil {
				t.Fatal("untyped SQL")
			}
			if step.DuckDBCreate != nil && step.DuckDBCreate.Target.Table != "ordinary" {
				t.Fatal("unsupported migration target")
			}
			statements = append(statements, step.SQL)
		}
		if len(statements) != 5 || !slices.Equal(plan.Steps[2].DependsOn, []string{plan.Steps[1].ID}) || !slices.Equal(plan.Steps[4].DependsOn, []string{plan.Steps[2].ID}) {
			t.Fatal("missing dependencies")
		}
		rebuilt := readSchemaObjects(t, schemaFixture(t, statements...))
		report = schemaPlanReport(t, capture, rebuilt)
		if !report.Summary.FullEquality {
			t.Fatalf("typed plan changed metadata: %+v", report.Differences)
		}
		plan.Steps[2].DependsOn = []string{}
		if plan.Validate() == nil {
			t.Fatal("omitted sequence prerequisite")
		}
	}
}

func TestDuckDBSchemaObjectsDiffIncludesSourceDefinitions(t *testing.T) {
	left := readSchemaObjects(t, schemaObjectsFixture(t, ""))
	right := readSchemaObjects(t, schemaFixture(t, `CREATE TABLE occupied(id INTEGER)`))
	report, err := sc.Build(t.Context(), t.TempDir(), left, right, sc.Mappings{
		Schemas: []sc.NamePair{{Source: "main", Target: "main"}}, Tables: []sc.TablePair{}, Types: []sc.ObjectPair{},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer report.Close()
	for _, difference := range report.Report.Differences {
		if difference.Kind != "sourceOnly" {
			continue
		}
		diff, err := report.TextDiff(t.Context(), difference.Index, RenderSchemaDefinition)
		if err != nil || diff.Status != "complete" || len(diff.Lines) == 0 || diff.Lines[0].Source == nil ||
			!strings.HasPrefix(diff.Lines[0].Source.Text, "CREATE ") {
			t.Fatalf("missing typed %s definition: %v", difference.SourceRef.Kind, err)
		}
	}
}

func TestDuckDBSchemaObjectsRejectForgedExpressionsAndMetadata(t *testing.T) {
	clean := readSchemaObjects(t, schemaObjectsFixture(t, ""))
	for _, change := range []string{"view projection", "view table", "sequence", "enum", "generated", "generated ref", "default", "default ref", "enum column", "column type"} {
		t.Run(change, func(t *testing.T) {
			c, err := schemabundle.Canonical(t.Context(), clean)
			if err != nil {
				t.Fatal(err)
			}
			facts := c.Tables[0]
			view := c.Tables[2]
			ref := facts.Ref
			const invalid = "id); DROP TABLE facts; --"
			switch change {
			case "view projection":
				view.DuckDBView.Columns[0].Column = invalid
				ref = view.Ref
			case "view table":
				view.DuckDBView.Source.Name = invalid
				ref = view.Ref
			case "sequence":
				*c.Sequences[0].Start.Value = invalid
				ref = c.Sequences[0].Ref
			case "enum":
				c.Types[0].Labels.Items[0] = c.Types[0].Labels.Items[1]
				ref = c.Types[0].Ref
			case "generated":
				facts.Columns.Items[3].Generated.Value.Expression.Text = invalid
			case "generated ref":
				facts.Columns.Items[3].Generated.Value.Expression.Dependencies.Items[0].Name = "qty"
			case "default":
				*facts.Columns.Items[1].Default.Value.Value = invalid
			case "default ref":
				facts.Columns.Items[0].Default.Value.Sequence.Name = invalid
			case "enum column":
				facts.Columns.Items[2].Type.Value.Labels.Items[0] = "changed"
			case "column type":
				facts.Columns.Items[0].Type.Value.Ref.Name = invalid
			}
			definition, err := RenderSchemaDefinition(t.Context(), c, ref)
			if err != nil || !definition.Limited || !strings.HasPrefix(definition.SQL, "-- ") || strings.Contains(definition.SQL, "DROP TABLE") {
				t.Fatal("unreviewed definition reached the renderer", err)
			}
		})
	}
}
