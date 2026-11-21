package mariadb

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBTimestampHistoryCreateReviewedLive(t *testing.T) {
	owner := schemaNativeAdmin(t)
	ctx := context.Background()
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: "history_create_" + strconv.FormatInt(time.Now().UnixNano(), 10), Create: true}
	qualified := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	observer := schemaNativeAdmin(t)
	defer dataRun(t, observer, "DROP TABLE IF EXISTS "+qualified)
	draft := tableedit.Draft{
		AuthoringVersion: 3, MariaDBTimestampHistory: true,
		Columns: []tableedit.Column{
			{Name: "id", Type: tableedit.DataType{Kind: "integer"}, Default: tableedit.Default{Kind: "none"}},
			{Name: "amount", Type: tableedit.DataType{Kind: "bigint"}, Nullable: true, Default: tableedit.Default{Kind: "null"}},
		},
		Keys: []tableedit.KeyEdit{{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: []string{"id"}}},
	}
	var store tableedit.Store
	loaded, err := store.Load(ctx, owner, target)
	if err != nil || loaded.Baseline == nil {
		t.Fatalf("could not load absent history table target: %v", err)
	}
	baseline := loaded.Baseline
	for _, edit := range []func(*tableedit.Draft){
		func(d *tableedit.Draft) { d.Keys = nil },
		func(d *tableedit.Draft) { d.Columns[0].Name = "row_end" },
		func(d *tableedit.Draft) { d.Columns[0].Nullable = true },
		func(d *tableedit.Draft) { d.MariaDBCreateEngine = "Aria" },
		func(d *tableedit.Draft) { d.AuthoringVersion = 2 },
	} {
		invalid := draft
		invalid.Columns = append([]tableedit.Column(nil), draft.Columns...)
		edit(&invalid)
		if reply, err := store.PreviewContext(ctx, owner, baseline.ID, invalid); err == nil || reply.Plan != nil {
			t.Fatal("mixed or ineligible versioning request generated a plan")
		}
	}
	review, err := store.PreviewContext(ctx, owner, baseline.ID, draft)
	const definition = " (`id` INT NOT NULL, `amount` BIGINT DEFAULT NULL, PRIMARY KEY (`id`)) ENGINE=InnoDB WITH SYSTEM VERSIONING;"
	if err != nil || review.Plan == nil || !review.Plan.Destructive || len(review.Plan.SQL) != 1 ||
		review.Plan.SQL[0] != mariaDBDDLPrefix+"CREATE TABLE "+qualified+definition ||
		len(review.Plan.Consequences) != 1 || review.Plan.Consequences[0].Kind != "timestampHistory" {
		t.Fatalf("exact versioned CREATE could not be reviewed: %v, %+v", err, review.Plan)
	}
	apply := tableedit.Apply{PlanID: review.Plan.ID, Digest: review.Plan.Digest, ExecutionID: tableedit.Token()}
	result, err := store.Apply(ctx, owner, apply)
	if err != nil || result.Outcome == nil || result.Outcome.State != "applied" || result.Outcome.Observed == nil ||
		!result.Outcome.Observed.ObservedMariaDBTimestampHistory() || result.Outcome.Steps[0].Message != "" ||
		!strings.HasSuffix(result.Outcome.Observed.NativeDefinition, " WITH SYSTEM VERSIONING") {
		t.Fatalf("native timestamp history and acknowledgement could not be verified: %v, %+v", err, result.Outcome)
	}
	observed := *result.Outcome.Observed
	condition := review.Plan.Conditions[0]
	if !mariaDBTimestampHistoryPreserved(*baseline, observed, condition) {
		t.Fatal("the exact retained creation evidence could not be rechecked")
	}
	for _, scenario := range []struct {
		name string
		edit func(*tableedit.Baseline)
	}{
		{"physical key missing implicit end", func(b *tableedit.Baseline) {
			b.Keys[0].Columns = []string{"id"}
		}},
		{"logical index includes hidden end", func(b *tableedit.Baseline) {
			b.Indexes[0].Columns = []string{"id", "row_end"}
		}},
		{"reordered visible columns", func(b *tableedit.Baseline) {
			b.Columns[0], b.Columns[1] = b.Columns[1], b.Columns[0]
		}},
		{"coalesced advanced kinds", func(b *tableedit.Baseline) {
			b.Advanced.Kinds = []string{"mariaDBSystemVersioned", "mariaDBPartitions"}
		}},
		{"duplicate period", func(b *tableedit.Baseline) {
			b.Facts.Table.Options.Items[1] = b.Facts.Table.Options.Items[0]
		}},
		{"explicit start", func(b *tableedit.Baseline) {
			b.Facts.Table.Options.Items[0].Value = strings.Replace(b.Facts.Table.Options.Items[0].Value, "true", "false", 1)
		}},
		{"transaction period", func(b *tableedit.Baseline) {
			b.Facts.Table.Options.Items[0].Value = strings.ReplaceAll(b.Facts.Table.Options.Items[0].Value, "timestamp", "bigint")
		}},
		{"extra native option", func(b *tableedit.Baseline) {
			b.Facts.Table.Options.Items = append(b.Facts.Table.Options.Items, sc.Option{Name: "unreviewed", Value: "1"})
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			mutated := observed
			mutated.Columns = slices.Clone(observed.Columns)
			mutated.Keys = slices.Clone(observed.Keys)
			mutated.Indexes = slices.Clone(observed.Indexes)
			advanced := *observed.Advanced
			facts := *observed.Facts
			facts.Table.Options.Items = slices.Clone(facts.Table.Options.Items)
			mutated.Advanced, mutated.Facts = &advanced, &facts
			scenario.edit(&mutated)
			if mariaDBTimestampHistoryPreserved(*baseline, mutated, condition) {
				t.Fatal("wrong versioned-table evidence passed the creation gate")
			}
		})
	}
	if _, err := owner.StructurePrepare(ctx, observed, draft); err == nil {
		t.Fatal("versioned creation intent enabled changes to an existing history table")
	}
	dataRun(t, owner, "INSERT INTO "+qualified+" (`id`,`amount`) VALUES (1,9223372036854775807)")
	dataRun(t, owner, "UPDATE "+qualified+" SET amount=NULL WHERE id=1")
	history := dataRun(t, owner, "SELECT CAST(amount AS CHAR), CAST(ROW_START AS CHAR), CAST(ROW_END AS CHAR) FROM "+qualified+" FOR SYSTEM_TIME ALL ORDER BY ROW_START").Rows
	if len(history) != 2 || history[0][0] == nil || *history[0][0] != "9223372036854775807" || history[1][0] != nil ||
		history[0][2] == nil || history[1][1] == nil || *history[0][2] != *history[1][1] {
		t.Fatal("native history did not retain the prior exact value and matching version timestamps")
	}
	if retained := store.Status().Outcome; retained == nil || retained.ExecutionID != apply.ExecutionID || retained.Steps[0].State != "applied" {
		t.Fatal("original store lost the known creation acknowledgement")
	}
	if _, err := store.Apply(ctx, owner, apply); err == nil {
		t.Fatal("native CREATE plan replayed")
	}

	lostTarget := target
	lostTarget.Table += "_lost"
	lostName := QuoteIdentifier(lostTarget.Schema) + "." + QuoteIdentifier(lostTarget.Table)
	defer dataRun(t, observer, "DROP TABLE IF EXISTS "+lostName)
	loaded, err = store.Load(ctx, owner, lostTarget)
	if err != nil || loaded.Baseline == nil {
		t.Fatalf("could not load lost-ack fixture: %v", err)
	}
	review, err = store.PreviewContext(ctx, owner, loaded.Baseline.ID, draft)
	if err != nil || review.Plan == nil {
		t.Fatalf("could not review lost-ack fixture: %v", err)
	}
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		return errors.New("simulated native CREATE acknowledgement loss")
	}
	apply = tableedit.Apply{PlanID: review.Plan.ID, Digest: review.Plan.Digest, ExecutionID: tableedit.Token()}
	result, err = store.Apply(ctx, owner, apply)
	owner.structureExecuteOverride = nil
	if err != nil || result.Outcome == nil || result.Outcome.State != "outcomeUnknown" || result.Outcome.Steps[0].State != "unknown" ||
		result.Outcome.Observed != nil || result.Outcome.RefreshError == "" || store.Status().Outcome.ExecutionID != apply.ExecutionID {
		t.Fatalf("lost CREATE acknowledgement became authoritative state: %v, %+v", err, result.Outcome)
	}
	if _, err := store.Apply(ctx, owner, apply); err == nil {
		t.Fatal("uncertain native CREATE plan replayed")
	}
	current, err := observer.StructureLoad(ctx, tableedit.StepTarget(lostTarget, review.Plan.Conditions[0]))
	if err != nil || !mariaDBTimestampHistoryPreserved(*loaded.Baseline, current, review.Plan.Conditions[0]) {
		t.Fatalf("an independent read did not find the actual versioned object after lost acknowledgement: %v", err)
	}
}
