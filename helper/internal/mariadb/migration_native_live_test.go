package mariadb

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/tableedit"
)

func TestMariaDBMigrationSelectedForeignKeyRepairLive(t *testing.T) {
	for _, stage := range []string{"reviewed", "stale before Apply", "drift after DROP", "source drift after DROP"} {
		t.Run(stage, func(t *testing.T) { testMariaDBMigrationSelectedForeignKeyRepair(t, stage) })
	}
}

func testMariaDBMigrationSelectedForeignKeyRepair(t *testing.T, stage string) {
	settings := dataIntegrationSettings(t)
	settings.User = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER")
	settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("requires a disposable full metadata fixture")
	}
	ctx := context.Background()
	opened, err := Open(ctx, settings)
	if err != nil {
		t.Fatal("cannot open MariaDB native migration session")
	}
	s := opened.(*Session)
	defer s.Close()
	observer := dataIntegrationSession(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	parent := tableedit.Target{Schema: settings.Database, Table: "g1_migrate_parent_" + suffix}
	child := tableedit.Target{Schema: settings.Database, Table: "g1_migrate_child_" + suffix}
	qualified := func(target tableedit.Target) string {
		return QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	}
	fk := "g1_migrate_fk_" + suffix
	dataRun(t, observer, "CREATE TABLE "+qualified(parent)+" (id INT PRIMARY KEY, payload VARBINARY(8)) ENGINE=InnoDB")
	t.Cleanup(func() { dataRun(t, observer, "DROP TABLE IF EXISTS "+qualified(parent)) })
	dataRun(t, observer, "CREATE TABLE "+qualified(child)+" (id INT PRIMARY KEY, parent_id INT, KEY known_child_support (parent_id), CONSTRAINT "+
		QuoteIdentifier(fk)+" FOREIGN KEY (parent_id) REFERENCES "+qualified(parent)+" (id)) ENGINE=InnoDB")
	t.Cleanup(func() { dataRun(t, observer, "DROP TABLE IF EXISTS "+qualified(child)) })
	dataRun(t, observer, "INSERT INTO "+qualified(parent)+" VALUES (1,X'00FF')")
	dataRun(t, observer, "INSERT INTO "+qualified(child)+" VALUES (2,1),(3,NULL)")

	newColumn := "renamed_id"
	draft := tableedit.MigrationDraft{Version: 1, Objects: []tableedit.MigrationObject{{
		ID: "rename", Target: parent, Draft: tableedit.Draft{AuthoringVersion: 2,
			Columns: []tableedit.Column{}, Changes: []tableedit.ColumnChange{{Name: "id", RenameTo: &newColumn}}},
	}}}
	var store tableedit.MigrationStore
	if _, err := store.Preview(ctx, s, draft); err == nil {
		t.Fatal("unselected referencing foreign key admitted")
	}
	draft.Repairs = []tableedit.MigrationRepair{{ID: "repair", Key: fk, Target: child, Action: "replace",
		Replacement: &tableedit.KeyEdit{Action: "add", Kind: "foreign", Name: fk, Columns: []string{"parent_id"},
			Reference: &parent, ReferenceColumns: []string{newColumn}, OnUpdate: "RESTRICT", OnDelete: "RESTRICT"}}}
	preview, err := store.Preview(ctx, s, draft)
	if err != nil || preview.Plan == nil || len(preview.Plan.Steps) != 3 || !preview.Plan.Destructive {
		t.Fatalf("explicit native repair preview failed: %v", err)
	}
	for i, word := range []string{" DROP FOREIGN KEY ", " RENAME COLUMN ", " ADD CONSTRAINT "} {
		step := preview.Plan.Steps[i]
		if len(step.SQL) != 1 || !strings.Contains(step.SQL[0], word) || !strings.HasPrefix(step.SQL[0], mariaDBDDLPrefix) || step.Atomic {
			t.Fatal("migration review changed native SQL scope or statement boundaries")
		}
	}
	baseline, err := s.StructureLoad(ctx, parent)
	if err != nil || len(baseline.Facts.Incoming) != 1 || baseline.Facts.Incoming[0].Columns[0] != "id" {
		t.Fatal("preview changed the original constraint")
	}
	plan := preview.Plan
	drift := func() { dataRun(t, observer, "ALTER TABLE "+qualified(parent)+" ADD COLUMN drift INT") }
	if stage == "stale before Apply" {
		drift()
	}
	if stage == "drift after DROP" || stage == "source drift after DROP" {
		s.afterStructureStep = func(_ int) {
			s.afterStructureStep = nil
			if stage == "source drift after DROP" {
				dataRun(t, observer, "ALTER TABLE "+qualified(child)+" ADD COLUMN drift INT")
			} else {
				drift()
			}
		}
	}
	reply, err := store.Apply(ctx, s, tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "migration"})
	if err != nil || reply.Outcome == nil {
		t.Fatalf("cannot apply reviewed native migration: %v", err)
	}
	if _, err := store.Apply(ctx, s, tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "replay"}); err == nil {
		t.Fatal("reviewed migration authority could be replayed")
	}
	if stage != "reviewed" {
		expectedOutcome, expectedFirst := "failed", "notStarted"
		if stage == "drift after DROP" || stage == "source drift after DROP" {
			expectedOutcome, expectedFirst = "partiallyApplied", "applied"
		}
		steps := reply.Outcome.Steps
		if reply.Outcome.State != expectedOutcome || len(steps) != 3 || steps[0].State != expectedFirst ||
			steps[1].State != "notStarted" || steps[2].State != "notStarted" {
			t.Fatalf("migration drift was not isolated to the completed units: %s %+v", reply.Outcome.State, steps)
		}
		if stage == "source drift after DROP" && !strings.Contains(steps[0].Message, "acknowledged source changed") {
			t.Fatal("the last native source checkpoint did not explain the refusal")
		}
		baseline, err := s.StructureLoad(ctx, parent)
		if err != nil {
			t.Fatal("cannot verify current native state after drift")
		}
		_, renamed := tableedit.FindColumn(baseline, newColumn)
		if renamed || (len(baseline.Facts.Incoming) != 0) != (stage == "stale before Apply") {
			t.Fatal("migration continued after drift or lost its acknowledged DROP")
		}
		return
	}
	if reply.Outcome.State != "applied" {
		t.Fatalf("migration outcome %s: %+v", reply.Outcome.State, reply.Outcome.Steps)
	}
	baseline, err = s.StructureLoad(ctx, parent)
	if err != nil || len(baseline.Facts.Incoming) != 1 || baseline.Facts.Incoming[0].Columns[0] != newColumn {
		t.Fatal("reviewed constraint did not reference the renamed parent column")
	}
	outbound, err := s.StructureLoad(ctx, child)
	if err != nil {
		t.Fatal("cannot verify outbound native metadata")
	}
	foundForeign, foundIndex := false, false
	for _, key := range outbound.Keys {
		foundForeign = foundForeign || (key.Kind == "foreign" && key.Name == fk && key.Supported && key.Reference != nil &&
			*key.Reference == parent && len(key.Columns) == 1 && key.Columns[0] == "parent_id" &&
			len(key.ReferenceColumns) == 1 && key.ReferenceColumns[0] == newColumn && key.OnUpdate == "RESTRICT" && key.OnDelete == "RESTRICT")
	}
	for _, index := range outbound.Indexes {
		foundIndex = foundIndex || (index.Name == "known_child_support" && !index.Unique && tableedit.SupportingIndex(index, []string{"parent_id"}))
	}
	if !foundForeign || !foundIndex {
		t.Fatal("reviewed outbound constraint mapping or existing supporting index was not preserved")
	}
	retained := dataRun(t, observer, "SELECT HEX(payload) FROM "+qualified(parent)+" WHERE renamed_id=1")
	if len(retained.Rows) != 1 || retained.Rows[0][0] == nil || *retained.Rows[0][0] != "00FF" {
		t.Fatal("migration did not retain the original parent row")
	}
}
