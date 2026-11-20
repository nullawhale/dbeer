package mariadb

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/resultsource"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func TestMariaDBSourceNativeOriginUsesEveryKeyAndColumn(t *testing.T) {
	selection, reason := resultsource.Parse("SELECT t.* FROM `fixture`.`items` t WHERE id=1", "mariadb")
	if reason != "" {
		t.Fatal("native provenance grammar rejected simple select")
	}
	for _, sql := range []string{"SELECT * FROM fixture.items /*M! UNION SELECT * FROM fixture.other */", "SELECT * FROM fixture.items JOIN fixture.other USING(id)", "SELECT id+1 FROM fixture.items"} {
		if _, reason := resultsource.Parse(sql, "mariadb"); reason == "" {
			t.Fatal("ambiguous or executable provenance accepted")
		}
	}
	fields := []*wire.Field{{Schema: []byte("fixture"), OrgTable: []byte("items"), OrgName: []byte("id"), Type: wire.MYSQL_TYPE_LONG, Charset: 63}, {Schema: []byte("fixture"), OrgTable: []byte("items"), OrgName: []byte("payload"), Type: wire.MYSQL_TYPE_VAR_STRING, Charset: 45}}
	schema, table, ok := mariadbResultOrigin(selection, fields)
	if !ok || schema != "fixture" || table != "items" {
		t.Fatal("native origin changed")
	}
	evidence := mariadbSourceMetadata{complete: true, columns: []mariadbSourceColumn{
		{name: "id", nativeType: "int(11)", dataType: "int", primaryKey: 1, selectable: true},
		{name: "payload", nativeType: "varchar(40)", dataType: "varchar", selectable: true, updatable: true},
	}}
	source := mariadbSourceForFields(schema, table, fields, evidence)
	if source.Schema != "fixture" || source.Table != "items" || len(source.Columns) != 2 || source.Columns[0].PrimaryKey != 1 || source.ReadOnlyReason != "" ||
		source.Columns[0].Editable || !source.Columns[1].Editable {
		t.Fatal("source provenance did not preserve the key and actual column update privileges")
	}
	projected := mariadbSourceForFields(schema, table, fields[:1], evidence)
	if projected.Table != table || len(projected.Columns) != 1 || projected.ReadOnlyReason == "" || projected.Columns[0].Editable {
		t.Fatal("projection cannot authorize whole-row comparison")
	}
	evidence.complete = false
	incomplete := mariadbSourceForFields(schema, table, fields, evidence)
	if incomplete.Table != table || len(incomplete.Columns) != 2 || incomplete.ReadOnlyReason == "" || incomplete.Columns[1].Editable {
		t.Fatal("unproven native column coverage cannot authorize editing")
	}
	evidence.complete = true
	fields[1].Type = wire.MYSQL_TYPE_FLOAT
	evidence.columns[1].dataType = "float"
	floatSource := mariadbSourceForFields(schema, table, fields, evidence)
	if floatSource.Table != table || len(floatSource.Columns) != 2 || floatSource.ReadOnlyReason == "" || floatSource.Columns[1].Editable {
		t.Fatal("float results cannot authorize editing without a storage witness")
	}
	fields[1].OrgName = []byte("id")
	if s := mariadbSourceForFields(schema, table, fields, evidence); len(s.Columns) != 0 || s.ReadOnlyReason == "" {
		t.Fatal("repeated wire origin accepted")
	}
}

func TestMariaDBSourceDDLDetectsUnobservedTrailingColumns(t *testing.T) {
	ddl := "CREATE TABLE `items` (`a` int NOT NULL, `b``c` varchar(40) DEFAULT '),x', `secret` int INVISIBLE, PRIMARY KEY (`a`), CHECK (length(`b``c`)>0)) ENGINE=InnoDB"
	columns := []mariadbSourceColumn{{name: "a"}, {name: "b`c"}, {name: "secret"}}
	if !mariadbSourceColumnsMatchDDL(ddl, "", columns) {
		t.Fatal("complete ordered SHOW CREATE proof rejected")
	}
	if mariadbSourceColumnsMatchDDL(ddl, "", columns[:2]) ||
		mariadbSourceColumnsMatchDDL("CREATE TABLE `items` (a int, PRIMARY KEY (a)) ENGINE=InnoDB", "", columns[:1]) {
		t.Fatal("omitted or unquoted columns did not fail closed")
	}
}

func TestMariaDBSourceNativeLiveRowsAndTemporaryShadow(t *testing.T) {
	s := dataIntegrationSession(t)
	writer := dataIntegrationSession(t)
	settings := dataIntegrationSettings(t)
	name := fmt.Sprintf("g1_origin_%d", time.Now().UnixNano())
	qualified := QuoteIdentifier(settings.Database) + "." + QuoteIdentifier(name)
	dataRun(t, s, "CREATE TABLE "+qualified+"(id INT PRIMARY KEY,payload VARCHAR(40),amount DECIMAL(65,38),j JSON,derived INT AS(id*2) PERSISTENT) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci")
	t.Cleanup(func() {
		dataRun(t, s, "DROP TEMPORARY TABLE IF EXISTS "+qualified)
		dataRun(t, s, "DROP TABLE IF EXISTS "+qualified)
	})
	dataRun(t, s, "INSERT INTO "+qualified+"(id,payload,amount,j) VALUES(1,'NULL',0.12345678901234567890123456789012345678,'{\"a\":1, \"a\":2}'),(2,'',NULL,NULL)")
	read := func(sql string) protocol.Response {
		t.Helper()
		r := s.Execute(context.Background(), protocol.Command{Type: "execute", SQL: sql, ResultValues: protocol.NativeResultValuesFormat})
		if r.Type != "query.result" {
			t.Fatalf("native provenance failed: %s/%s", r.Category, r.SQLState)
		}
		return r
	}
	observed := read("SELECT t.payload AS label,t.amount,t.j,t.derived,t.id AS k FROM " + qualified + " t ORDER BY id")
	if len(observed.Rows) != 2 || observed.Source == nil || observed.Source.Schema != settings.Database || observed.Source.Table != name ||
		len(observed.Source.Columns) != 5 || observed.Source.Columns[4].PrimaryKey != 1 || !observed.Source.Columns[3].Generated ||
		observed.Source.Columns[3].Editable || !observed.Source.Columns[0].Editable || observed.Source.ReadOnlyReason != "" ||
		observed.Source.SourceServerIdentity == "" || observed.Source.SourceServerIdentity != s.serverIdentity {
		t.Fatal("aliased native SQL result lost editable provenance or exposed a generated assignment")
	}
	request := protocol.ChangesRequest{Schema: settings.Database, Table: name, SourceServerIdentity: observed.Source.SourceServerIdentity,
		Columns: make([]protocol.SnapshotColumn, len(observed.Source.Columns)),
		Changes: []protocol.RowChange{{Kind: "update", Original: make([]protocol.CellValue, len(observed.Source.Columns)),
			Values: []protocol.ColumnAssignment{{Column: "payload", Value: rowCell("")}}}}}
	for i, column := range observed.Source.Columns {
		request.Columns[column.TableIndex] = protocol.SnapshotColumn{Name: column.Name, NativeType: column.NativeType, Engine: "mariadb"}
		cell := protocol.CellValue{Kind: "null"}
		if observed.Rows[0][i] != nil {
			cell.Kind = "text"
			cell.Value = observed.Rows[0][i]
			if observed.Columns[i].Encoding == "base64" {
				cell.Kind = "binary"
			}
		}
		request.Changes[0].Original[column.TableIndex] = cell
	}
	misdirected := request
	misdirected.SourceServerIdentity = strings.Repeat("f", 64)
	for _, command := range []string{"changes.preview", "changes.apply"} {
		refused := writer.ExecuteChanges(context.Background(), protocol.Command{Type: command, Changes: &misdirected})
		if refused.Type != "error" || refused.Category != "validation" || !strings.Contains(refused.Message, "different MariaDB server") {
			t.Fatal("row change did not reject a mismatched source server observation")
		}
	}
	preview := writer.ExecuteChanges(context.Background(), protocol.Command{Type: "changes.preview", Changes: &request})
	if preview.Type != "query.result" || len(preview.Rows) != 1 {
		t.Fatalf("native provenance original did not reach the row preview: %s/%s", preview.Category, preview.SQLState)
	}
	applied := writer.ExecuteChanges(context.Background(), protocol.Command{Type: "changes.apply", Changes: &request})
	if applied.Type != "query.result" {
		t.Fatalf("native provenance original did not reach reviewed row implementation: %s/%s", applied.Category, applied.SQLState)
	}
	retained := read("SELECT * FROM " + qualified + " ORDER BY id")
	if retained.Rows[0][1] == nil || *retained.Rows[0][1] != "" || retained.Rows[0][2] == nil || *retained.Rows[0][2] != "0.12345678901234567890123456789012345678" || retained.Rows[0][3] == nil || *retained.Rows[0][3] != "{\"a\":1, \"a\":2}" {
		t.Fatal("native source-row edit changed retained exact values")
	}
	projected := read("SELECT payload FROM " + qualified)
	if projected.Source == nil || projected.Source.Table != "" || projected.Source.ReadOnlyReason == "" {
		t.Fatal("incomplete key authorized source row")
	}
	for _, setting := range []string{"character_set_client", "character_set_connection", "character_set_results"} {
		dataRun(t, s, "SET SESSION "+setting+"=latin1")
		encoded := read("SELECT * FROM " + qualified)
		if encoded.Source == nil || encoded.Source.Table != "" || !strings.Contains(encoded.Source.ReadOnlyReason, "utf8mb4") {
			t.Fatal("changed source metadata encoding retained provenance authority")
		}
		dataRun(t, s, "SET SESSION "+setting+"=utf8mb4")
	}
	dataRun(t, s, "CREATE TEMPORARY TABLE "+qualified+"(id INT PRIMARY KEY,payload VARCHAR(40))")
	dataRun(t, s, "INSERT INTO "+qualified+" VALUES(99,'temporary')")
	shadow := read("SELECT * FROM " + qualified)
	if len(shadow.Rows) != 1 || shadow.Source == nil || shadow.Source.Table != "" || !strings.Contains(shadow.Source.ReadOnlyReason, "Temporary") {
		t.Fatal("permanent catalog authorized another session's temporary shadow")
	}
}
