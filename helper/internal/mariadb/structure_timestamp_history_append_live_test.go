package mariadb

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

// A fresh regular connection uses the server's effective KEEP configuration;
// the reviewed backend never sends a SET of the session's history setting.
func TestMariaDBReviewedTimestampHistoryAppendLive(t *testing.T) {
	ctx := context.Background()
	config := schemaNativeAdmin(t)
	defaultMode := dataRun(t, config, "SELECT @@GLOBAL.system_versioning_alter_history").Rows
	if !reflect.DeepEqual(defaultMode, [][]*string{{text("ERROR")}}) {
		t.Fatal("fixture must start with MariaDB's default history refusal")
	}
	dataRun(t, config, "SET GLOBAL system_versioning_alter_history=KEEP")
	defer dataRun(t, config, "SET GLOBAL system_versioning_alter_history=ERROR")
	for _, scenario := range []string{"verified", "lostAcknowledgement", "sameNameReplacement", "changedMode", "newDependent", "defaultOwner"} {
		t.Run(scenario, func(t *testing.T) {
			owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
			target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("append_history_%d", owner.connectionID)}
			q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
			definition := "CREATE TABLE " + q + " (id INT PRIMARY KEY, raw VARBINARY(8), KEY keep_raw(raw)) ENGINE=InnoDB WITH SYSTEM VERSIONING"
			setup := func() {
				dataRun(t, peer, definition)
				dataRun(t, peer, "SET timestamp=1700000000.123456")
				dataRun(t, peer, "INSERT INTO "+q+" (id,raw) VALUES (1,X'00FF'),(2,X''),(3,NULL)")
				dataRun(t, peer, "SET timestamp=1700000001.234567")
				dataRun(t, peer, "UPDATE "+q+" SET raw=NULL WHERE id=1")
				dataRun(t, peer, "SET timestamp=1700000002.345678")
				dataRun(t, peer, "DELETE FROM "+q+" WHERE id=2")
				dataRun(t, peer, "SET timestamp=DEFAULT")
			}
			setup()
			defer dataRun(t, peer, "DROP TABLE "+q)
			dataRun(t, peer, "SET SESSION lock_wait_timeout=1")
			witness := "SELECT CAST(id AS CHAR),HEX(raw),CAST(UNIX_TIMESTAMP(ROW_START) AS CHAR),CAST(UNIX_TIMESTAMP(ROW_END) AS CHAR) FROM " + q
			historical := witness + " FOR SYSTEM_TIME ALL ORDER BY id,ROW_START"
			current := witness + " ORDER BY id"
			before, visible := dataRun(t, peer, historical).Rows, dataRun(t, peer, current).Rows
			if len(before) != 4 || len(visible) != 2 ||
				!reflect.DeepEqual(before[0], []*string{text("1"), text("00FF"), text("1700000000.123456"), text("1700000001.234567")}) ||
				!reflect.DeepEqual(before[2], []*string{text("2"), text(""), text("1700000000.123456"), text("1700000002.345678")}) {
				t.Fatal("fixture did not create prior, deleted and current versions with exact endpoints")
			}
			if scenario == "defaultOwner" {
				owner = config // The already connected owner retains effective ERROR after SET GLOBAL.
			}
			mode := dataRun(t, owner, "SELECT @@SESSION.system_versioning_alter_history").Rows
			if len(mode) != 1 || len(mode[0]) != 1 || mode[0][0] == nil {
				t.Fatal("effective owner mode unavailable")
			}
			expectMode := "KEEP"
			if scenario == "defaultOwner" {
				expectMode = "ERROR"
			}
			if *mode[0][0] != expectMode {
				t.Fatal("normal owner did not retain the server's configured effective mode")
			}
			var store tableedit.Store
			loaded, err := store.Load(ctx, owner, target)
			if err != nil || loaded.Baseline == nil || !loaded.Baseline.ObservedMariaDBTimestampHistory() {
				t.Fatalf("implicit timestamp history metadata unavailable: %v", err)
			}
			draft := tableedit.Draft{AuthoringVersion: 2, MariaDBTimestampHistoryAppend: true, Columns: []tableedit.Column{{
				Name: "extra", Type: tableedit.DataType{Kind: "integer"}, Nullable: true, Default: tableedit.Default{Kind: "null"},
			}}}
			if scenario == "defaultOwner" {
				if loaded.Baseline.MariaDBTimestampHistoryAppendID != "" {
					t.Fatal("default mode acquired history append identity authority")
				}
				if p, err := store.PreviewContext(ctx, owner, loaded.Baseline.ID, draft); err == nil || p.Plan != nil {
					t.Fatal("default mode acquired a native history append plan")
				}
				return
			}
			if loaded.Baseline.MariaDBTimestampHistoryAppendID == "" {
				t.Fatal("the normal protected owner did not establish the original native identity")
			}
			for _, mutate := range []func(*tableedit.Draft){
				func(d *tableedit.Draft) { d.MariaDBTimestampHistoryAppend = false },
				func(d *tableedit.Draft) { d.AuthoringVersion = 0 },
				func(d *tableedit.Draft) { d.Columns[0].Name = "ROW_END" },
				func(d *tableedit.Draft) { d.Columns[0].Nullable = false },
				func(d *tableedit.Draft) { d.Columns[0].Default = tableedit.Default{Kind: "none"} },
				func(d *tableedit.Draft) { d.Columns = append(d.Columns, d.Columns[0]) },
				func(d *tableedit.Draft) { d.MariaDBTimestampHistory = true },
				func(d *tableedit.Draft) { d.AllowDestructive = true },
			} {
				probe := draft
				probe.Columns = append([]tableedit.Column(nil), draft.Columns...)
				mutate(&probe)
				if p, err := store.PreviewContext(ctx, owner, loaded.Baseline.ID, probe); err == nil || p.Plan != nil {
					t.Fatal("unreviewed, mixed or broad history append produced SQL")
				}
			}
			review, err := store.PreviewContext(ctx, owner, loaded.Baseline.ID, draft)
			expected := mariaDBDDLPrefix + "ALTER TABLE " + q + " ADD COLUMN `extra` INT DEFAULT NULL, ALGORITHM=INSTANT, LOCK=NONE;"
			if err != nil || review.Plan == nil || !review.Plan.Destructive || !reflect.DeepEqual(review.Plan.SQL, []string{expected}) ||
				len(review.Plan.Consequences) != 1 || !strings.Contains(review.Plan.Consequences[0].Message, "Queries for past versions expose the new column") {
				t.Fatalf("the exact reviewed statement or historical schema consequence is unavailable: %v", err)
			}
			if !reflect.DeepEqual(dataRun(t, peer, historical).Rows, before) {
				t.Fatal("Preview changed native history")
			}
			switch scenario {
			case "sameNameReplacement":
				dataRun(t, peer, "DROP TABLE "+q)
				setup()
				replacement, err := peer.StructureLoad(ctx, target)
				if err != nil || replacement.MariaDBTimestampHistoryAppendID == loaded.Baseline.MariaDBTimestampHistoryAppendID ||
					replacement.Fingerprint != loaded.Baseline.Fingerprint {
					t.Fatal("fixture did not install a different native table with the same reviewed definition")
				}
			case "changedMode":
				dataRun(t, owner, "SET SESSION system_versioning_alter_history=ERROR")
				expectMode = "ERROR"
			case "newDependent":
				view := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table+"_view")
				dataRun(t, peer, "CREATE VIEW "+view+" AS SELECT id FROM "+q)
				defer dataRun(t, peer, "DROP VIEW "+view)
			}
			calls := 0
			owner.structureExecuteOverride = func(run func() error) error {
				calls++
				if err := run(); err != nil {
					return err
				}
				if result, err := peer.work.client.Execute("UPDATE " + q + " SET raw=X'BA' WHERE id=3"); err == nil {
					result.Close()
					return errors.New("peer was not excluded after ALTER")
				} else {
					var native *wire.MyError
					if !errors.As(err, &native) || native.Code != 1205 {
						return errors.New("peer did not observe the expected lock timeout")
					}
				}
				if scenario == "lostAcknowledgement" {
					return errors.New("simulated transport loss after actual native ALTER")
				}
				return nil
			}
			binding := tableedit.Apply{PlanID: review.Plan.ID, Digest: review.Plan.Digest, ExecutionID: tableedit.Token()}
			finished, err := store.Apply(ctx, owner, binding)
			owner.structureExecuteOverride = nil
			if err != nil || finished.Outcome == nil || finished.Outcome.ExecutionID != binding.ExecutionID {
				t.Fatalf("the original history append receipt was lost: %v", err)
			}
			out := finished.Outcome
			switch scenario {
			case "verified":
				if calls != 1 || out.State != "applied" || out.Steps[0].Message != "" || out.Observed == nil ||
					out.Observed.MariaDBTimestampHistoryAppendID != loaded.Baseline.MariaDBTimestampHistoryAppendID || !out.Observed.ObservedMariaDBTimestampHistory() {
					t.Fatalf("the native acknowledgement lacks complete retained history evidence: %+v", out.Steps)
				}
			case "lostAcknowledgement":
				if calls != 1 || out.State != "outcomeUnknown" || out.Observed != nil || out.RefreshError == "" {
					t.Fatal("the lost acknowledgement gained refresh authority")
				}
			default:
				if calls != 0 || out.State != "failed" || out.Steps[0].State != "notStarted" || out.Observed != nil {
					t.Fatal("stale identity, mode or dependencies reached native dispatch")
				}
			}
			if !reflect.DeepEqual(store.Status().Outcome, out) {
				t.Fatal("Status did not retain the exact original acknowledgement")
			}
			if _, err := store.Apply(ctx, owner, binding); err == nil {
				t.Fatal("the original history append receipt could be replayed")
			}
			if !reflect.DeepEqual(dataRun(t, peer, historical).Rows, before) ||
				!reflect.DeepEqual(dataRun(t, peer, current).Rows, visible) {
				t.Fatalf("prior/current rows or period endpoints changed in %s", scenario)
			}
			if scenario == "verified" || scenario == "lostAcknowledgement" {
				if got := dataRun(t, peer, "SELECT CAST(COUNT(extra) AS CHAR) FROM "+q+" FOR SYSTEM_TIME ALL").Rows; !reflect.DeepEqual(got, [][]*string{{text("0")}}) {
					t.Fatal("the native result exposed a non-NULL historical value for the new column")
				}
			}
			if scenario == "lostAcknowledgement" {
				if !owner.closed.Load() {
					t.Fatal("a transport failure left the uncertain owner reusable")
				}
			} else if mode := dataRun(t, owner, "SELECT @@SESSION.system_versioning_alter_history").Rows; !reflect.DeepEqual(mode, [][]*string{{text(expectMode)}}) {
				t.Fatal("the backend changed the effective owner setting")
			}
		})
	}
}
