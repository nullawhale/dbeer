package mariadb

import (
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/tableedit"
)

func TestMariaDBExplicitNativeCreateLive(t *testing.T) {
	settings := dataIntegrationSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("requires a disposable MariaDB fixture with catalog visibility")
	}
	ctx := context.Background()
	opened, err := Open(ctx, settings)
	if err != nil {
		t.Fatal("cannot open the fixture owner")
	}
	owner := opened.(*Session)
	defer owner.Close()
	for _, engine := range []string{"MyISAM", "Aria"} {
		t.Run(engine, func(t *testing.T) {
			target := tableedit.Target{Schema: settings.Database, Table: "scoped_create_" + strconv.FormatInt(time.Now().UnixNano(), 10), Create: true}
			q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
			defer dataRun(t, owner, "DROP TABLE IF EXISTS "+q)
			var store tableedit.Store
			loaded, err := store.Load(ctx, owner, target)
			if err != nil {
				t.Fatalf("missing Create target was refused: %v", err)
			}
			draft := tableedit.Draft{
				MariaDBCreateEngine: engine, AuthoringVersion: 2, Columns: []tableedit.Column{
					{Name: "z", Type: tableedit.DataType{Kind: "integer"}, Default: tableedit.Default{Kind: "none"}},
					{Name: "a`b", Type: tableedit.DataType{Kind: "bigint"}, Nullable: true, Default: tableedit.Default{Kind: "none"}},
				},
			}
			preview, err := store.PreviewContext(ctx, owner, loaded.Baseline.ID, draft)
			if err != nil || preview.Plan == nil || !preview.Plan.Destructive || len(preview.Plan.SQL) != 1 {
				t.Fatalf("native engine selection did not produce a reviewed plan: %v", err)
			}
			expected := mariaDBDDLPrefix + "CREATE TABLE " + q + " (`z` INT NOT NULL, `a``b` BIGINT) " + mariaDBExplicitCreateSuffix(engine) + ";"
			if preview.Plan.SQL[0] != expected {
				t.Fatal("preview SQL changed from the exact authored engine and column order")
			}
			if count := dataRun(t, owner, "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='"+target.Table+"'").Rows; len(count) != 1 || *count[0][0] != "0" {
				t.Fatal("Preview created the table")
			}
			invoke := tableedit.Apply{ExecutionID: tableedit.Token(), PlanID: preview.Plan.ID, Digest: preview.Plan.Digest}
			applied, err := store.Apply(ctx, owner, invoke)
			if err != nil || applied.Outcome == nil || applied.Outcome.State != "applied" || applied.Outcome.Steps[0].Message != "" {
				t.Fatalf("native create was not acknowledged and verified: %v %+v", err, applied.Outcome)
			}
			b := applied.Outcome.Observed
			if b == nil || !b.ObservedExplicitMariaDBCreate(engine) || !slices.Equal([]string{b.Columns[0].Name, b.Columns[1].Name}, []string{"z", "a`b"}) ||
				!strings.Contains(b.NativeDefinition, "ENGINE="+engine) || !strings.Contains(b.NativeDefinition, "`a``b` bigint(20) DEFAULT NULL") {
				t.Fatal("native metadata did not preserve the exact engine, order, defaults and nontransactional kind")
			}
			if retained := store.Status().Outcome; retained == nil || retained.ExecutionID != invoke.ExecutionID || retained.Steps[0].State != "applied" {
				t.Fatal("retained status lost the original owner acknowledgement")
			}
			if _, err := store.Apply(ctx, owner, invoke); err == nil {
				t.Fatal("acknowledged CREATE was replayed")
			}

			dataRun(t, owner, "START TRANSACTION")
			dataRun(t, owner, "INSERT INTO "+q+" (`z`) VALUES (17)")
			dataRun(t, owner, "ROLLBACK")
			rows := dataRun(t, owner, "SELECT `z`,`a``b` FROM "+q).Rows
			if len(rows) != 1 || rows[0][0] == nil || *rows[0][0] != "17" || rows[0][1] != nil {
				t.Fatal("the observed nontransactional engine or native NULL default changed")
			}
		})
	}
	t.Run("substitution", func(t *testing.T) {
		target := tableedit.Target{Schema: settings.Database, Table: "scoped_substitution_" + strconv.FormatInt(time.Now().UnixNano(), 10), Create: true}
		draft := tableedit.Draft{MariaDBCreateEngine: "MyISAM", AuthoringVersion: 2,
			Columns: []tableedit.Column{{Name: "n", Type: tableedit.DataType{Kind: "integer"}, Default: tableedit.Default{Kind: "none"}}}}
		b, err := owner.StructureLoad(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		var store tableedit.Store
		loaded, err := store.Load(ctx, owner, target)
		if err != nil {
			t.Fatal(err)
		}
		preview, err := store.PreviewContext(ctx, owner, loaded.Baseline.ID, draft)
		if err != nil || preview.Plan == nil {
			t.Fatalf("could not retain the plan before changing the allowed engine: %v", err)
		}
		dataRun(t, owner, "SET SESSION enforce_storage_engine=InnoDB")
		invoke := tableedit.Apply{ExecutionID: tableedit.Token(), PlanID: preview.Plan.ID, Digest: preview.Plan.Digest}
		applied, err := store.Apply(ctx, owner, invoke)
		if err != nil || applied.Outcome == nil || applied.Outcome.Steps[0].State != "notStarted" {
			t.Fatalf("changed engine constraint dispatched CREATE: %v", err)
		}
		if count := dataRun(t, owner, "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='"+target.Table+"'").Rows; len(count) != 1 || *count[0][0] != "0" {
			t.Fatal("engine constraint drift created a table")
		}
		if _, err = owner.StructurePrepare(ctx, b, draft); err == nil {
			t.Fatal("explicit Create allowed a forced engine substitution")
		}
		dataRun(t, owner, "SET SESSION enforce_storage_engine=NULL")
		dataRun(t, owner, "SET SESSION sql_mode='STRICT_TRANS_TABLES'")
		b, err = owner.StructureLoad(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = owner.StructurePrepare(ctx, b, draft); err == nil {
			t.Fatal("explicit Create accepted a session without NO_ENGINE_SUBSTITUTION")
		}
	})
}
