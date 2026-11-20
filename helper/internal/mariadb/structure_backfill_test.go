package mariadb

import (
	"context"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

func mariaDBTestBackfillDraft(expression string) tableedit.Draft {
	return tableedit.Draft{AuthoringVersion: 5, AllowDestructive: true,
		Columns:   []tableedit.Column{{Name: "required", Type: tableedit.DataType{Kind: "bigint"}, Default: tableedit.Default{Kind: "none"}}},
		Backfills: []tableedit.Backfill{{Column: "required", Expression: expression}},
	}
}

func TestMariaDBBackfillWriteLockGuardsMetadataAcrossAlterLive(t *testing.T) {
	s, observer := dataIntegrationSession(t), dataIntegrationSession(t)
	settings := dataIntegrationSettings(t)
	name := "g1_backfill_lock_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	q := QuoteIdentifier(settings.Database) + "." + QuoteIdentifier(name)
	dataRun(t, s, "CREATE TABLE "+q+" (n INT) ENGINE=InnoDB")
	defer dataRun(t, s, "DROP TABLE IF EXISTS "+q)
	dataRun(t, s, "LOCK TABLES "+q+" WRITE WAIT 2")
	defer dataRun(t, s, "UNLOCK TABLES")
	rejectAlter := func() {
		t.Helper()
		response := observer.Execute(context.Background(), protocol.Command{Type: "execute", SQL: "ALTER TABLE " + q + " NOWAIT ADD COLUMN other INT"})
		if response.Type != "error" || !response.Connected {
			t.Fatalf("independent ALTER passed the owning metadata lock: %s %s", response.Type, response.SQLState)
		}
	}
	rejectAlter()
	dataRun(t, s, "SHOW CREATE TABLE "+q)
	dataRun(t, s, "SELECT COUNT(*) FROM information_schema.TRIGGERS WHERE EVENT_OBJECT_SCHEMA=DATABASE()")
	dataRun(t, s, "ALTER TABLE "+q+" ADD COLUMN guarded INT, ALGORITHM=NOCOPY")
	rejectAlter()
	dataRun(t, s, "ALTER TABLE "+q+" MODIFY COLUMN guarded INT NOT NULL, ALGORITHM=INPLACE, LOCK=EXCLUSIVE")
	rejectAlter()
	dataRun(t, s, "UNLOCK TABLES")
	dataRun(t, observer, "ALTER TABLE "+q+" NOWAIT ADD COLUMN other INT")
}

func TestMariaDBBackfillPlannerDisclosesExactPhases(t *testing.T) {
	b := mariaDBPartialStructureBaseline(t)
	b.Facts.EngineContext = []sc.Option{{Name: "sqlMode", Value: "STRICT_TRANS_TABLES"}, {Name: "ownedTriggerCount", Value: "0"}}
	var cold Session
	plan, err := cold.StructurePrepare(context.Background(), b, mariaDBTestBackfillDraft("(`n` * 2) - 1"))
	if err != nil || len(plan.SQL) != 3 || len(plan.Conditions) != 3 || plan.Reconstruction == nil || len(plan.ValidationChecks) != 1 || plan.ValidationChecks[0].SQL != nil {
		t.Fatalf("expected three reviewed statements with unevaluated validation: %v", err)
	}
	if !reflect.DeepEqual(plan.SQL, []string{
		mariaDBDDLPrefix + "ALTER TABLE `s`.`t` ADD COLUMN `required` BIGINT, ALGORITHM=NOCOPY;",
		mariaDBDDLPrefix + "UPDATE `s`.`t` SET `required` = ((`n` * 2) - 1) WHERE `required` IS NULL;",
		mariaDBDDLPrefix + "ALTER TABLE `s`.`t` MODIFY COLUMN `required` BIGINT NOT NULL, ALGORITHM=INPLACE, LOCK=EXCLUSIVE;",
	}) {
		t.Fatal("review did not bind the exact SQL and apply order")
	}
	for _, raw := range []string{"(SELECT 1)", "`n` + LAST_INSERT_ID(2)", "`required` + 1", "(`n`)/*M!+2*/", "n + 1", "`N` + 1", "@current", "4 / 0", "0x10", "2*", "(2)3"} {
		if p, err := cold.StructurePrepare(context.Background(), b, mariaDBTestBackfillDraft(raw)); err == nil || len(p.SQL) != 0 {
			t.Fatalf("unsupported expression reached reviewed SQL: %q", raw)
		}
	}
	b.Facts.EngineContext[1].Value = "1"
	if p, err := cold.StructurePrepare(context.Background(), b, mariaDBTestBackfillDraft("1 + 2")); err == nil || len(p.SQL) != 0 {
		t.Fatal("owned triggers were not refused before SQL")
	}
	b.Facts.EngineContext[1].Value = "0"
	b.Facts.Table.Columns.Items[0].OnUpdate = sc.Known(sc.Expression{Text: "current_timestamp()"})
	if p, err := cold.StructurePrepare(context.Background(), b, mariaDBTestBackfillDraft("1 + 2")); err == nil || len(p.SQL) != 0 {
		t.Fatal("automatic ON UPDATE was not refused before SQL")
	}
}

func TestMariaDBBackfillRechecksDirectTriggerVisibilityWithFreshActorLive(t *testing.T) {
	admin := schemaNativeAdmin(t)
	for _, change := range []string{"late-trigger", "revoked-visibility", "grant-after-login"} {
		t.Run(change, func(t *testing.T) {
			settings := dataIntegrationSettings(t)
			stamp := strconv.FormatInt(time.Now().UnixNano(), 10)
			settings.User, settings.Password = "g1_locked_"+stamp, "fixture_only_"+stamp
			account := "'" + settings.User + "'@'%'"
			name := "g1_locked_target_" + stamp
			q := QuoteIdentifier(settings.Database) + "." + QuoteIdentifier(name)
			dataRun(t, admin, "CREATE USER "+account+" IDENTIFIED BY '"+settings.Password+"'")
			defer dataRun(t, admin, "DROP USER IF EXISTS "+account)
			dataRun(t, admin, "GRANT ALL PRIVILEGES ON *.* TO "+account)
			dataRun(t, admin, "REVOKE TRIGGER ON *.* FROM "+account)
			dataRun(t, admin, "CREATE TABLE "+q+"(id BIGINT) ENGINE=InnoDB")
			defer dataRun(t, admin, "DROP TABLE IF EXISTS "+q)
			dataRun(t, admin, "INSERT INTO "+q+" VALUES(1),(2)")
			opened, err := Open(context.Background(), settings)
			if err != nil {
				t.Fatal("cannot open the fixture work owner")
			}
			owner := opened.(*Session)
			defer owner.Close()
			// The work owner authenticated before this global grant.
			dataRun(t, admin, "GRANT TRIGGER ON *.* TO "+account)
			var store tableedit.Store
			loaded, err := store.Load(context.Background(), owner, tableedit.Target{Schema: settings.Database, Table: name})
			if err != nil || loaded.Baseline == nil {
				t.Fatalf("load with a fresh metadata actor: %v", err)
			}
			preview, err := store.PreviewContext(context.Background(), owner, loaded.Baseline.ID, mariaDBTestBackfillDraft("`id` + 1"))
			if err != nil || preview.Plan == nil {
				t.Fatalf("preview with an older work owner: %v", err)
			}
			calls := 0
			openedWithoutGrant := false
			owner.structureExecuteOverride = func(execute func() error) error {
				calls++
				if calls == 2 {
					if change == "late-trigger" {
						trigger := QuoteIdentifier(settings.Database) + "." + QuoteIdentifier(name+"_guard")
						dataRun(t, admin, "CREATE TRIGGER "+trigger+" BEFORE UPDATE ON "+q+" FOR EACH ROW SET NEW.id=77")
					} else {
						dataRun(t, admin, "REVOKE TRIGGER ON *.* FROM "+account)
					}
					if change == "grant-after-login" {
						open := owner.openControl
						defer func() { owner.openControl = open }()
						owner.openControl = func(ctx context.Context) (*connection, error) {
							inspector, err := open(ctx)
							if err == nil {
								openedWithoutGrant = true
								dataRun(t, admin, "GRANT TRIGGER ON *.* TO "+account)
							}
							return inspector, err
						}
						return execute()
					}
				}
				return execute()
			}
			result, err := store.Apply(context.Background(), owner, tableedit.Apply{ExecutionID: tableedit.Token(), PlanID: preview.Plan.ID, Digest: preview.Plan.Digest})
			if openedWithoutGrant {
				t.Fatal("a new inspector was opened before direct TRIGGER visibility was established")
			}
			if err != nil || result.Outcome == nil || result.Outcome.State != "partiallyApplied" || calls != 2 {
				t.Fatalf("fresh visibility did not prevent a later phase: %v", err)
			}
			steps := result.Outcome.Steps
			if len(steps) != 3 || steps[0].State != "applied" || steps[1].State != "notStarted" || steps[2].State != "notStarted" {
				t.Fatalf("unproven trigger visibility reached UPDATE or NOT NULL: %+v", steps)
			}
			rows := dataRun(t, admin, "SELECT id,required FROM "+q+" ORDER BY id").Rows
			one, two := "1", "2"
			if !reflect.DeepEqual(rows, [][]*string{{&one, nil}, {&two, nil}}) {
				t.Fatal("original rows or the newly appended NULL values changed without a trigger-visibility proof")
			}
		})
	}
}

func TestMariaDBBackfillPreservesExactRowsAndStopsAtRemainingNullLive(t *testing.T) {
	settings := dataIntegrationSettings(t)
	settings.User = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER")
	settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("global visibility is required for the MariaDB backfill fixture")
	}
	opened, openErr := Open(context.Background(), settings)
	if openErr != nil {
		t.Fatal("cannot open owned metadata proof session")
	}
	s := opened.(*Session)
	defer s.Close()
	openObserver, observerErr := Open(context.Background(), settings)
	if observerErr != nil {
		t.Fatal("cannot open owned observer")
	}
	observer := openObserver.(*Session)
	defer observer.Close()
	for _, scenario := range []string{"success", "null", "before-add-trigger", "before-update-trigger", "before-final-trigger", "before-update-rename", "before-update-exact-swap", "before-update-prefilled", "before-final-value-drift"} {
		name := "g1_backfill_" + strconv.FormatInt(time.Now().UnixNano(), 10)
		q := QuoteIdentifier(settings.Database) + "." + QuoteIdentifier(name)
		defer dataRun(t, s, "DROP TABLE IF EXISTS "+q)
		dataRun(t, s, "CREATE TABLE "+q+"(id BIGINT, d DECIMAL(65,38), payload LONGBLOB) ENGINE=InnoDB")
		dataRun(t, s, "INSERT INTO "+q+" VALUES(4,0.12345678901234567890123456789012345678,X'00FF'),(4,0.12345678901234567890123456789012345678,X'00FF')")
		swap := scenario == "before-update-rename" || scenario == "before-update-exact-swap"
		if scenario == "null" || swap {
			dataRun(t, s, "INSERT INTO "+q+" VALUES(NULL,NULL,NULL)")
		}
		projection := "SELECT id,CAST(d AS CHAR),HEX(payload) FROM " + q + " ORDER BY id"
		before := dataRun(t, s, projection).Rows
		var store tableedit.Store
		loaded, err := store.Load(context.Background(), s, tableedit.Target{Schema: settings.Database, Table: name})
		if err != nil || loaded.Baseline == nil {
			t.Fatalf("load: %v", err)
		}
		expression := "`id` + 1"
		if swap {
			expression = "7"
		}
		preview, err := store.PreviewContext(context.Background(), s, loaded.Baseline.ID, mariaDBTestBackfillDraft(expression))
		if err != nil || preview.Plan == nil || len(preview.Plan.SQL) != 3 || !preview.Plan.Destructive {
			t.Fatalf("preview: %v", err)
		}
		p := preview.Plan
		injectTriggerAt := map[string]int{"before-add-trigger": 1, "before-update-trigger": 2, "before-final-trigger": 3}[scenario]
		if injectTriggerAt != 0 {
			calls := 0
			s.structureExecuteOverride = func(execute func() error) error {
				calls++
				if calls == injectTriggerAt {
					trigger := QuoteIdentifier(settings.Database) + "." + QuoteIdentifier(name+"_guard")
					dataRun(t, observer, "CREATE TRIGGER "+trigger+" BEFORE UPDATE ON "+q+" FOR EACH ROW SET NEW.id=77")
				}
				return execute()
			}
		}
		if swap || scenario == "before-update-prefilled" || scenario == "before-final-value-drift" {
			calls := 0
			s.structureExecuteOverride = func(execute func() error) error {
				calls++
				if calls == 2 && scenario == "before-update-rename" {
					dataRun(t, observer, "ALTER TABLE "+q+" RENAME COLUMN required TO moved")
					dataRun(t, observer, "ALTER TABLE "+q+" RENAME COLUMN id TO required")
				}
				if calls == 2 && scenario == "before-update-exact-swap" {
					definition := dataRun(t, observer, "SHOW CREATE TABLE "+q).Rows
					dataRun(t, observer, "ALTER TABLE "+q+" RENAME COLUMN required TO moved")
					dataRun(t, observer, "ALTER TABLE "+q+" CHANGE COLUMN id required BIGINT NULL AFTER payload")
					dataRun(t, observer, "ALTER TABLE "+q+" CHANGE COLUMN moved id BIGINT NULL FIRST")
					if !reflect.DeepEqual(definition, dataRun(t, observer, "SHOW CREATE TABLE "+q).Rows) {
						t.Error("the staged reproducer did not retain the exact native definition")
					}
				}
				if calls == 3 && scenario == "before-final-value-drift" {
					dataRun(t, observer, "UPDATE "+q+" SET required=99")
				}
				if calls == 2 && scenario == "before-update-prefilled" {
					dataRun(t, observer, "UPDATE "+q+" SET required=99 WHERE id=4 LIMIT 1")
				}
				return execute()
			}
		}
		result, err := store.Apply(context.Background(), s, tableedit.Apply{ExecutionID: tableedit.Token(), PlanID: p.ID, Digest: p.Digest})
		s.structureExecuteOverride = nil
		if err != nil || result.Outcome == nil {
			t.Fatalf("apply: %v", err)
		}
		steps := result.Outcome.Steps
		t.Logf("scenario=%s outcome=%s", scenario, result.Outcome.State)
		switch scenario {
		case "before-add-trigger":
			if len(steps) != 3 || steps[0].State != "notStarted" || steps[1].State != "notStarted" || steps[2].State != "notStarted" {
				t.Fatalf("trigger added before ADD did not stop the locked phase: %+v", steps)
			}
		case "null":
			if len(steps) != 3 || steps[0].State != "applied" || steps[1].State != "applied" || !strings.Contains(steps[1].Message, "NULL values remain") || steps[2].State != "notStarted" {
				t.Fatalf("NULL row was not preserved as an explicitly partial outcome: %+v", steps)
			}
		case "before-update-trigger", "before-update-rename", "before-update-exact-swap":
			if len(steps) != 3 || steps[0].State != "applied" || steps[1].State != "notStarted" || steps[2].State != "notStarted" {
				t.Fatalf("metadata changed before UPDATE did not stop the locked phase: %+v", steps)
			}
		case "before-update-prefilled":
			if len(steps) != 3 || steps[0].State != "applied" || steps[1].State != "notStarted" || steps[2].State != "notStarted" {
				t.Fatalf("a prefilled value did not stop UPDATE and NOT NULL: %+v", steps)
			}
		case "before-final-trigger", "before-final-value-drift":
			if len(steps) != 3 || steps[0].State != "applied" || steps[1].State != "applied" || steps[2].State != "notStarted" {
				t.Fatalf("trigger added before NOT NULL did not stop the locked phase: %+v", steps)
			}
		default:
			if result.Outcome.State != "applied" || len(steps) != 3 || steps[2].State != "applied" || steps[2].Message != "" {
				t.Fatalf("final enforced schema and retained rows were not proven: %+v", steps)
			}
		}
		if swap {
			projection = "SELECT required,CAST(d AS CHAR),HEX(payload) FROM " + q + " ORDER BY required"
		}
		if after := dataRun(t, s, projection).Rows; !reflect.DeepEqual(before, after) {
			t.Fatal("exact retained source rows, including duplicate and NULL rows, changed")
		}
		if scenario == "before-add-trigger" || swap {
			continue
		}
		generated := dataRun(t, s, "SELECT required FROM "+q+" WHERE id=4 ORDER BY required").Rows
		if scenario == "before-update-prefilled" {
			if len(generated) != 2 || generated[0][0] != nil || generated[1][0] == nil || *generated[1][0] != "99" {
				t.Fatal("the reviewed expression ran despite a prefilled value or the concurrent value was overwritten")
			}
		} else if scenario == "before-update-trigger" {
			if !reflect.DeepEqual(generated, [][]*string{{nil}, {nil}}) {
				t.Fatal("a trigger added after the predispatch recheck was allowed to run")
			}
		} else {
			want := "5"
			if scenario == "before-final-value-drift" {
				want = "99"
			}
			if len(generated) != 2 || generated[0][0] == nil || generated[1][0] == nil || *generated[0][0] != want || *generated[1][0] != want {
				t.Fatal("the retained backfilled values changed unexpectedly")
			}
		}
	}
}
