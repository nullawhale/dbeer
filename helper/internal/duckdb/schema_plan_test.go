//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"dbeer/helper/internal/schemabundle"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/schemaimport"
	"dbeer/helper/internal/syncplan"
)

func schemaPlanReport(t *testing.T, source, target sc.Capture) sc.Report {
	t.Helper()
	result, err := sc.Build(t.Context(), t.TempDir(), source, target, sc.Mappings{Schemas: []sc.NamePair{{Source: "main", Target: "main"}}, Tables: []sc.TablePair{}, Types: []sc.ObjectPair{}})
	if err != nil {
		t.Fatal(err)
	}
	defer result.Close()
	return result.Report
}

func TestDuckDBSchemaCreatePlanFromCaptureAndVerifiedBundle(t *testing.T) {
	sourceFile := schemaFixture(t, `CREATE TABLE zparent (id BIGINT, category INTEGER NOT NULL, label VARCHAR, PRIMARY KEY (category,id), UNIQUE(label))`,
		`CREATE TABLE achild (id BIGINT, category INTEGER, amount DECIMAL(38,4), FOREIGN KEY(category,id) REFERENCES zparent(category,id))`,
		`CREATE TABLE "t""; DROP TABLE x; --" (enabled BOOLEAN NOT NULL, value BLOB)`)
	targetFile := schemaFixture(t, `CREATE TABLE occupied(id INTEGER)`)
	sourceBefore, targetBefore := snapshotBytes(t, sourceFile), snapshotBytes(t, targetFile)
	source, target := readNativeSchema(t, sourceFile, "main"), readNativeSchema(t, targetFile, "main")
	dir := t.TempDir()
	bundle, err := schemabundle.Build(t.Context(), dir, source, []string{"main"}, RenderSchemaDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	imported, err := schemaimport.Read(t.Context(), schemabundle.Source{Path: dir}, t.TempDir(), RenderSchemaDefinition)
	if err != nil || !imported.Summary.Complete {
		t.Fatal("verified source", err)
	}
	for _, capture := range []sc.Capture{source, imported.Capture} {
		report := schemaPlanReport(t, capture, target)
		plan, err := RenderSynchronizationSchema(t.Context(), report)
		if err != nil || plan.Validate() != nil || plan.ModelDigest != report.Summary.ModelDigest || len(plan.Steps) != 4 {
			t.Fatalf("missing typed plan, complete=%v steps=%d err=%v", report.Summary.Complete, len(plan.Steps), err)
		}
		statements := []string{`CREATE TABLE occupied(id INTEGER)`}
		for i, step := range plan.Steps {
			if step.Manual {
				if i != 3 || step.SQL != "" || step.DuckDBCreate != nil {
					t.Fatal("unexpected manual operation")
				}
				continue
			}
			if step.DuckDBCreate == nil || !step.Selected || step.Destructive {
				t.Fatal("unbound SQL")
			}
			if i == 2 && (step.DuckDBCreate.Target.Table != "achild" || !reflect.DeepEqual(step.DependsOn, []string{plan.Steps[1].ID})) {
				t.Fatal("missing ordered parent")
			}
			statements = append(statements, step.SQL)
		}
		reconstructed := readNativeSchema(t, schemaFixture(t, statements...), "main")
		check := schemaPlanReport(t, capture, reconstructed)
		if !check.Summary.Complete || check.Summary.DifferenceCount != 1 || check.Summary.TargetOnlyObjects != 1 {
			t.Fatal("generated DDL did not reproduce the source structure")
		}
		plan.Steps[0].SQL += " DROP TABLE occupied;"
		if plan.Validate() == nil {
			t.Fatal("unbound statement passed validation")
		}
	}
	if !bytes.Equal(sourceBefore, snapshotBytes(t, sourceFile)) || !bytes.Equal(targetBefore, snapshotBytes(t, targetFile)) {
		t.Fatal("planning changed a selected database")
	}
}

func TestDuckDBSchemaCreatePlanKeepsAmbiguousAndPartialWorkManual(t *testing.T) {
	file := schemaFixture(t, `CREATE TABLE one(id BIGINT PRIMARY KEY)`, `CREATE TABLE two(id BIGINT REFERENCES one(id))`,
		`CREATE TABLE x(id VARCHAR)`, `CREATE INDEX by_value ON x(id)`, `CREATE TABLE amounts(value DOUBLE)`)
	source := readNativeSchema(t, file, "main")
	target := readNativeSchema(t, schemaFixture(t, `CREATE TABLE "ONE"(id INTEGER)`), "main")
	report := schemaPlanReport(t, source, target)
	plan, err := RenderSynchronizationSchema(t.Context(), report)
	if err != nil || len(plan.Steps) < 4 {
		t.Fatal("missing manual explanations", err)
	}
	for _, step := range plan.Steps {
		if !step.Manual || step.SQL != "" || step.DuckDBCreate != nil {
			t.Fatal("ambiguous create")
		}
	}
	report.Summary.Complete = false
	if _, err := RenderSynchronizationSchema(t.Context(), report); !errors.Is(err, syncplan.ErrInvalid) {
		t.Fatal("planned incomplete capture")
	}
	report.Summary.Complete = true
	report.Summary.Mappings.Schemas[0].Target = "other"
	if _, err := RenderSynchronizationSchema(t.Context(), report); !errors.Is(err, syncplan.ErrInvalid) {
		t.Fatal("accepted a remapped schema")
	}
	unsupported := readNativeSchema(t, schemaFixture(t, `CREATE TABLE user_data (value BIGINT DEFAULT 1)`), "main")
	if _, err := RenderSynchronizationSchema(t.Context(), schemaPlanReport(t, unsupported, target)); !errors.Is(err, syncplan.ErrInvalid) {
		t.Fatal("planned partial facts")
	}
}

func TestDuckDBSchemaCreatePlanForExtendedScalars(t *testing.T) {
	source := readNativeSchema(t, schemaFixture(t, `CREATE TABLE fields(
		a TINYINT, b SMALLINT, c UTINYINT, d USMALLINT, e UINTEGER, f UBIGINT, g HUGEINT, h UHUGEINT,
		i UUID, j DATE, k TIME, l TIME_NS, m TIMESTAMP_S, n TIMESTAMP_MS, o TIMESTAMP, p TIMESTAMP_NS)`), "main")
	target := readNativeSchema(t, schemaFixture(t, `CREATE TABLE occupied(id INTEGER)`), "main")
	plan, err := RenderSynchronizationSchema(t.Context(), schemaPlanReport(t, source, target))
	if err != nil || len(plan.Steps) != 2 || plan.Steps[0].DuckDBCreate == nil || len(plan.Steps[0].DuckDBCreate.Draft.Columns) != 16 {
		t.Fatal("missing extended scalar plan", err)
	}
	rendered := readNativeSchema(t, schemaFixture(t, plan.Steps[0].SQL), "main")
	if !schemaPlanReport(t, source, rendered).Summary.FullEquality {
		t.Fatal("extended scalar definitions did not round-trip")
	}
}

func TestDuckDBSchemaCreatePlanFixture(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-schema-create-plan-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Capability string
		Plan       syncplan.Plan
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Capability != syncplan.DuckDBSchemaCreateCapability || fixture.Plan.Validate() != nil || len(fixture.Plan.Steps) != 2 {
		t.Fatal("invalid reviewed plan")
	}
	fixture.Plan.Steps[1].DependsOn = []string{}
	fixture.Plan.Steps[1].DuckDBCreate.After = []string{}
	if fixture.Plan.Validate() == nil {
		t.Fatal("admitted missing parent edge")
	}
}
