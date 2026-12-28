//go:build cgo && darwin && arm64

package duckdb

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBColumnDefinitionsAndGeneratedValues(t *testing.T) {
	var fixture struct {
		Version           int
		Capability, Table string
		Draft             tableedit.Draft
	}
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-column-definitions-v1.json")
	if err != nil || json.Unmarshal(raw, &fixture) != nil || fixture.Version != 1 || fixture.Capability != protocol.DuckDBColumnDefinitionsCapability {
		t.Fatal("invalid definitions fixture")
	}
	ctx := t.Context()
	actor, peer := reviewedCreateOwners(t)
	target := tableedit.Target{Schema: "main", Table: fixture.Table, Create: true}
	var store tableedit.Store
	loaded, err := store.Load(ctx, actor, target)
	if err != nil {
		t.Fatal(err)
	}
	d := fixture.Draft
	if !tableedit.ValidDuckDBCreateDraft(d) {
		t.Fatal("valid column definitions refused")
	}
	for _, change := range []func(*tableedit.Draft){
		func(d *tableedit.Draft) {
			d.Columns[12].Generated = &tableedit.Generation{Storage: "stored", Expression: `("qty" * 2)`}
		},
		func(d *tableedit.Draft) {
			d.Columns[12].Generated = &tableedit.Generation{Storage: "virtual", Expression: `("qty" * 2); DROP TABLE t`}
		},
		func(d *tableedit.Draft) {
			d.Columns[12].Generated = &tableedit.Generation{Storage: "virtual", Expression: `("name" * 2)`}
		},
		func(d *tableedit.Draft) {
			d.Columns[13].Generated = &tableedit.Generation{Storage: "virtual", Expression: `upper("duplicate")`}
		},
		func(d *tableedit.Draft) { d.Columns[13].Nullable = false },
		func(d *tableedit.Draft) {
			d.Keys = append(slices.Clone(d.Keys), tableedit.KeyEdit{Kind: "unique", Name: "UNIQUE", Columns: []string{"doubled"}, Action: "add"})
		},
		func(d *tableedit.Draft) { d.Columns[12].Default = d.Columns[1].Default },
		func(d *tableedit.Draft) { v := "CURRENT_DATE; SELECT 1"; d.Columns[7].Default.Value = &v },
		func(d *tableedit.Draft) { v := "1.00001"; d.Columns[4].Default.Value = &v },
		func(d *tableedit.Draft) { v := "1969-12-31 23:59:59.9999999991"; d.Columns[5].Default.Value = &v },
		func(d *tableedit.Draft) { d.Columns[2].Default.Kind = "expression" },
		func(d *tableedit.Draft) { d.AuthoringVersion = 0 },
	} {
		wrong := d
		wrong.Columns = slices.Clone(d.Columns)
		change(&wrong)
		if _, err := store.PreviewContext(ctx, actor, loaded.Baseline.ID, wrong); err == nil {
			t.Fatal("invalid generated column or default admitted")
		}
	}
	preview, err := store.PreviewContext(ctx, actor, loaded.Baseline.ID, d)
	if err != nil || preview.Plan == nil {
		t.Fatal("typed defaults refused", err)
	}
	plan := preview.Plan
	if len(plan.SQL) != 1 || !strings.Contains(plan.SQL[0], `"name" VARCHAR NOT NULL DEFAULT 'O''Brien'`) || !strings.Contains(plan.SQL[0], `GENERATED ALWAYS AS (("qty" * 2)) VIRTUAL`) {
		t.Fatal("missing exact preview")
	}
	if _, err := actor.StructureLoad(ctx, target); err != nil {
		t.Fatal("preview changed the original file")
	}
	out, err := store.Apply(ctx, actor, tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: plan.ID})
	if err != nil || out.Outcome == nil {
		t.Fatal("missing typed CREATE receipt", err)
	}
	if out.Outcome.State != "applied" || out.Outcome.Observed == nil {
		t.Fatal("CREATE was not observed", out.Outcome.State, out.Outcome.Steps[0].State, out.Outcome.Steps[0].Message)
	}
	observed := out.Outcome.Observed
	if !reflect.DeepEqual(observed.Columns, tableedit.DuckDBCreateColumns(d)) || !tableedit.ValidBaseline(*observed) {
		t.Fatal("inexact observation")
	}
	altered := d
	altered.Columns = slices.Clone(d.Columns)
	altered.Columns[12].Generated = &tableedit.Generation{Storage: "virtual", Expression: `("qty" * 3)`}
	if _, err := actor.observeDuckDBCreateIdentity(ctx, *loaded.Baseline, altered); err == nil {
		t.Fatal("tampered generated expression accepted")
	}
	altered.Columns = slices.Clone(d.Columns)
	changed := "unrelated"
	altered.Columns[2].Default.Value = &changed
	if _, err := actor.observeDuckDBCreateIdentity(ctx, *loaded.Baseline, altered); err == nil {
		t.Fatal("tampered default accepted")
	}
	managedFixtureSQL(t, peer.conn, "INSERT INTO defined_rows(id) VALUES (10)")
	_, rows, err := peer.catalogQuery(ctx, `SELECT qty = -4 AND doubled = -8 AND enabled AND amount = -34.1200 AND
        name = 'O''Brien' AND uppercase = 'O''BRIEN' AND duplicate = name AND missing IS NULL AND empty = '' AND label = 'NULL' AND
        recorded IS NOT NULL AND today IS NOT NULL AND when_seen = CAST('1969-12-31 23:59:59.999999999' AS TIMESTAMP_NS) AND
        maximum::VARCHAR = '340282366920938463463374607431768211455' AND uuid_value::VARCHAR = 'ee4856e0-1efc-4479-aea7-3bb6af352ae9'
        FROM defined_rows WHERE id = 10`)
	if err != nil || len(rows) != 1 || rows[0][0] != true {
		t.Fatal("stored defaults or generated values were lossy")
	}
}
