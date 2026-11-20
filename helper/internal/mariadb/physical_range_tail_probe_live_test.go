package mariadb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func TestMariaDBRangeTailNativeAlgorithmsLive(t *testing.T) {
	settings := dataIntegrationSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("requires disposable full native metadata fixture")
	}
	opened, err := Open(context.Background(), settings)
	if err != nil {
		t.Fatal("cannot open complete native metadata fixture")
	}
	s := opened.(*Session)
	defer s.Close()
	table := fmt.Sprintf("dbeer_probe_tail_%d", time.Now().UnixNano())
	qualified := QuoteIdentifier(settings.Database) + "." + QuoteIdentifier(table)
	dataRun(t, s, "CREATE TABLE "+qualified+" (id INT PRIMARY KEY, payload VARBINARY(8), KEY keep_payload(payload)) ENGINE=InnoDB PARTITION BY RANGE(id) (PARTITION p_low VALUES LESS THAN(10), PARTITION p_high VALUES LESS THAN(20))")
	defer dataRun(t, s, "DROP TABLE "+qualified)
	dataRun(t, s, "INSERT INTO "+qualified+" VALUES (0,X'00FF'),(10,X''),(19,NULL)")

	partitionTables := func() [][]*string {
		t.Helper()
		prefix := settings.Database + "/" + table + "#P#"
		return dataRun(t, s, "SELECT NAME, TABLE_ID, SPACE FROM information_schema.INNODB_SYS_TABLES WHERE BINARY LEFT(NAME,"+fmt.Sprint(len(prefix))+")=BINARY '"+prefix+"' ORDER BY NAME").Rows
	}
	beforeTables := partitionTables()
	if len(beforeTables) != 2 {
		t.Fatal("native InnoDB partition dictionaries could not be observed")
	}
	retainedRows := func() [][][]*string {
		t.Helper()
		return [][][]*string{
			dataRun(t, s, "SELECT id,HEX(payload) FROM "+qualified+" PARTITION (p_low) ORDER BY id").Rows,
			dataRun(t, s, "SELECT id,HEX(payload) FROM "+qualified+" PARTITION (p_high) ORDER BY id").Rows,
		}
	}
	beforeRows := retainedRows()
	const appendTail = " ADD PARTITION (PARTITION p_tail VALUES LESS THAN(30))"
	alter := "ALTER TABLE " + qualified
	reject := func(sql string, allowSyntax bool) {
		t.Helper()
		result, err := s.work.client.Execute(sql)
		if result != nil {
			result.Close()
		}
		var sqlErr *wire.MyError
		if !errors.As(err, &sqlErr) || sqlErr.Code != 1846 && sqlErr.Code != 1845 && !(allowSyntax && sqlErr.Code == 1064) {
			t.Fatalf("MariaDB did not refuse the explicit native qualifier: %v", err)
		}
		if !reflect.DeepEqual(beforeTables, partitionTables()) {
			t.Fatal("rejected attempt changed the InnoDB partition dictionaries")
		}
	}
	for _, qualifier := range []string{"ALGORITHM=INSTANT", "ALGORITHM=NOCOPY", "ALGORITHM=INPLACE", "ALGORITHM=COPY", "LOCK=NONE"} {
		reject(alter+" "+qualifier+","+appendTail, true)
		reject(alter+appendTail+", "+qualifier, true)
	}
	for _, algorithm := range []string{"INSTANT", "NOCOPY", "INPLACE", "COPY"} {
		reject("SET STATEMENT alter_algorithm='"+algorithm+"' FOR "+alter+appendTail, false)
	}
	observer := dataIntegrationSession(t)
	assertWriteBlocked := func() {
		t.Helper()
		result, err := observer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR INSERT INTO " + qualified + " VALUES (5,NULL)")
		if result != nil {
			result.Close()
		}
		var sqlErr *wire.MyError
		if !errors.As(err, &sqlErr) || sqlErr.Code != 1205 {
			t.Fatalf("the owning lock did not exclude concurrent writers: %v", err)
		}
	}
	dataRun(t, s, "LOCK TABLES "+qualified+" WRITE WAIT 5")
	defer dataRun(t, s, "UNLOCK TABLES")
	assertWriteBlocked()
	dataRun(t, s, "SET STATEMENT alter_algorithm='DEFAULT',lock_wait_timeout=5 FOR "+alter+appendTail)
	assertWriteBlocked()
	afterTables := partitionTables()
	if len(afterTables) != 3 || !reflect.DeepEqual(beforeTables, afterTables[:2]) {
		t.Fatal("the original native partition dictionaries or tablespaces changed")
	}
	if !reflect.DeepEqual(beforeRows, retainedRows()) || len(dataRun(t, s, "SELECT id FROM "+qualified+" PARTITION (p_tail)").Rows) != 0 {
		t.Fatal("the reviewed old partitions changed or the new tail contains rows")
	}
}
