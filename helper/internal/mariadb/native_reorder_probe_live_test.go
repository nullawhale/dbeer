package mariadb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func TestMariaDBNativeReorderProbeLive(t *testing.T) {
	settings := dataIntegrationSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("requires the disposable full native metadata fixture")
	}
	ctx := context.Background()
	opened, err := Open(ctx, settings)
	if err != nil {
		t.Fatal("cannot open complete native metadata fixture")
	}
	s := opened.(*Session)
	defer s.Close()
	observer := dataIntegrationSession(t)
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("dbeer_reorder_probe_%d", time.Now().UnixNano())}
	qualified := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	dataRun(t, observer, "CREATE TABLE "+qualified+" (id INT NOT NULL, a BIGINT UNSIGNED NOT NULL DEFAULT 18446744073709551615, b INT DEFAULT NULL COMMENT 'keep b', c DECIMAL(40,12) NOT NULL DEFAULT 0, secret SMALLINT DEFAULT -7 INVISIBLE, PRIMARY KEY(id), KEY kept(b,a) COMMENT 'keep index') ENGINE=InnoDB ROW_FORMAT=DYNAMIC COMMENT='keep table'")
	defer dataRun(t, observer, "DROP TABLE "+qualified)
	dataRun(t, observer, "INSERT INTO "+qualified+" (id,a,b,c,secret) VALUES (1,18446744073709551615,NULL,12345678901234567890.123456789012,-7),(2,9007199254740993,-2147483648,0,NULL),(3,0,2147483647,-1.230000000000,32767)")
	dataRun(t, s, "SELECT LAST_INSERT_ID(9007199254740993)")

	dictionary := func() [][]*string {
		t.Helper()
		r, err := s.work.client.Execute(`SELECT t.TABLE_ID,t.SPACE,i.INDEX_ID,i.NAME,i.N_FIELDS FROM information_schema.INNODB_SYS_TABLES t JOIN information_schema.INNODB_SYS_INDEXES i ON i.TABLE_ID=t.TABLE_ID WHERE BINARY t.NAME=BINARY ? ORDER BY BINARY i.NAME`, target.Schema+"/"+target.Table)
		if err != nil || r == nil {
			t.Fatal("cannot observe native dictionary and index identities")
		}
		defer r.Close()
		if r.RowNumber() != 2 || r.ColumnNumber() != 5 {
			t.Fatal("unexpected native index identity shape")
		}
		return mustReorderProbeRows(t, r)
	}
	load := func() tableedit.Baseline {
		t.Helper()
		b, err := s.StructureLoad(ctx, target)
		if err != nil || b.Facts == nil || !b.Facts.Proof {
			t.Fatalf("native metadata lacks complete proof: %v", err)
		}
		return b
	}
	snapshot := func() *mariaDBStructureRows {
		t.Helper()
		rows, err := s.captureMariaDBStructureRows(load())
		if err != nil {
			t.Fatal("could not capture exact bounded rows")
		}
		return rows
	}
	assertWriteBlocked := func() {
		t.Helper()
		result, err := observer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR UPDATE " + qualified + " SET b=0 WHERE id=1")
		if result != nil {
			result.Close()
		}
		var native *wire.MyError
		if !errors.As(err, &native) || native.Code != 1205 {
			t.Fatal("the owning lock did not exclude concurrent writers")
		}
	}
	dataRun(t, s, "LOCK TABLES "+qualified+" WRITE WAIT 5")
	defer dataRun(t, s, "UNLOCK TABLES")
	before := load()
	retainedRows, retainedIDs := snapshot(), dictionary()
	assertWriteBlocked()
	for _, v := range []struct {
		position string
		order    []string
	}{
		{" FIRST", []string{"b", "id", "a", "c", "secret"}},
		{" AFTER `id`", []string{"id", "b", "a", "c", "secret"}},
	} {
		dataRun(t, s, mariaDBDDLPrefix+"ALTER TABLE "+qualified+" MODIFY COLUMN `b` int(11) DEFAULT NULL COMMENT 'keep b'"+v.position+", ALGORITHM=INSTANT, LOCK=NONE")
		after := load()
		condition := tableedit.Condition{Operation: tableedit.Operation{Kind: "reorder"}, ColumnOrder: v.order}
		if !tableedit.VerifyColumnOrder(before, after, v.order, false) || !mariaDBNativeStructurePreserved(before, after, condition) {
			t.Fatal("native ordinal or nonordinal schema proof did not match")
		}
		if !retainedRows.preserved(snapshot()) || !reflect.DeepEqual(retainedIDs, dictionary()) {
			t.Fatal("existing rows, native table or index identities changed")
		}
		if visible := dataRun(t, s, "SELECT * FROM "+qualified+" ORDER BY id").Columns; len(visible) != len(v.order)-1 || visible[0].Name != v.order[0] {
			t.Fatal("wildcard projection lost its native order or exposed the invisible column")
		}
		before = after
	}
	assertWriteBlocked()
	// FORCE is MariaDB's documented way to require INPLACE to rebuild rather
	// than choosing the INSTANT subalgorithm. Its dictionary identities change.
	dataRun(t, s, mariaDBDDLPrefix+"ALTER TABLE "+qualified+" MODIFY COLUMN `b` int(11) DEFAULT NULL COMMENT 'keep b' AFTER `a`, FORCE, ALGORITHM=INPLACE, LOCK=NONE")
	after := load()
	order := []string{"id", "a", "b", "c", "secret"}
	condition := tableedit.Condition{Operation: tableedit.Operation{Kind: "reorder"}, ColumnOrder: order}
	if !tableedit.VerifyColumnOrder(before, after, order, false) || !mariaDBNativeStructurePreserved(before, after, condition) || !retainedRows.preserved(snapshot()) {
		t.Fatal("forced native rebuild changed an unselected schema slot or exact rows")
	}
	rebuiltIDs := dictionary()
	if *retainedIDs[0][0] == *rebuiltIDs[0][0] || *retainedIDs[0][2] == *rebuiltIDs[0][2] || *retainedIDs[1][2] == *rebuiltIDs[1][2] {
		t.Fatal("FORCE did not rebuild the native table and both keys")
	}
	assertWriteBlocked()
	if r := dataRun(t, s, "CHECK TABLE "+qualified).Rows; len(r) != 1 || len(r[0]) != 4 || *r[0][2] != "status" || *r[0][3] != "OK" {
		t.Fatal("forced rebuild did not leave a normal valid InnoDB table")
	}
}

func mustReorderProbeRows(t *testing.T, r *wire.Result) [][]*string {
	t.Helper()
	rows := make([][]*string, r.RowNumber())
	for i := range rows {
		rows[i] = make([]*string, r.ColumnNumber())
		for j := range rows[i] {
			value, err := r.GetString(i, j)
			if err != nil || value == "" {
				t.Fatal("incomplete native identity")
			}
			owned := strings.Clone(value)
			rows[i][j] = &owned
		}
	}
	return rows
}

func TestMariaDBNativeReorderRestrictedAlgorithmLive(t *testing.T) {
	settings := dataIntegrationSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" || os.Getenv("DBEER_TEST_MARIADB_REORDER_DISPOSABLE") != "1" {
		t.Skip("requires the explicitly disposable admin fixture for temporary server setting changes")
	}
	opened, err := Open(context.Background(), settings)
	if err != nil {
		t.Fatal("cannot open disposable native metadata fixture")
	}
	s := opened.(*Session)
	defer s.Close()
	settingsBefore := dataRun(t, s, "SELECT @@GLOBAL.innodb_instant_alter_column_allowed").Rows
	if len(settingsBefore) != 1 || len(settingsBefore[0]) != 1 || settingsBefore[0][0] == nil || *settingsBefore[0][0] != "add_drop_reorder" {
		t.Fatal("disposable fixture did not start in the known native default mode")
	}
	table := QuoteIdentifier(settings.Database) + "." + QuoteIdentifier(fmt.Sprintf("dbeer_reorder_refusal_%d", time.Now().UnixNano()))
	dataRun(t, s, "CREATE TABLE "+table+" (id INT PRIMARY KEY, first_value INT DEFAULT NULL, other_value BIGINT NOT NULL DEFAULT 0) ENGINE=InnoDB ROW_FORMAT=DYNAMIC")
	defer dataRun(t, s, "DROP TABLE "+table)
	dataRun(t, s, "INSERT INTO "+table+" VALUES(1,NULL,9007199254740993)")
	before := dataRun(t, s, "SHOW CREATE TABLE "+table).Rows
	dataRun(t, s, "SET GLOBAL innodb_instant_alter_column_allowed='never'")
	defer dataRun(t, s, "SET GLOBAL innodb_instant_alter_column_allowed='add_drop_reorder'")
	for _, algorithm := range []string{"INSTANT", "NOCOPY"} {
		result, err := s.work.client.Execute(mariaDBDDLPrefix + "ALTER TABLE " + table + " MODIFY COLUMN `other_value` bigint(20) NOT NULL DEFAULT 0 FIRST, ALGORITHM=" + algorithm + ", LOCK=NONE")
		if result != nil {
			result.Close()
		}
		var native *wire.MyError
		if !errors.As(err, &native) || native.Code != 1846 && native.Code != 1845 {
			t.Fatalf("MariaDB did not refuse explicit %s with instant reordering disabled", algorithm)
		}
		if !reflect.DeepEqual(before, dataRun(t, s, "SHOW CREATE TABLE "+table).Rows) {
			t.Fatal("a refused algorithm changed native DDL")
		}
	}
}
