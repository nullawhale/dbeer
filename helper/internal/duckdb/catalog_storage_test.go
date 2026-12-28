//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
)

func createStorageFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "odd db.duckdb")
	writer, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	columns := make([]string, 101)
	for i := range columns {
		columns[i] = "1 AS c" + strconv.Itoa(i)
	}
	backupFixtureExec(t, writer,
		`CREATE SCHEMA "ODD DB"`,
		`CREATE TABLE "odd db"."ODD DB"."storage. '""target""" ("before ""quoted""" BIGINT, marker VARCHAR)`,
		`INSERT INTO "odd db"."ODD DB"."storage. '""target""" SELECT i/8::BIGINT, 'bounded' FROM range(250000) AS source(i)`,
		`CREATE TABLE main."storage. '""target"""(wrong INTEGER)`,
		`INSERT INTO main."storage. '""target""" VALUES (42)`,
		`CREATE TABLE main.empty_table (id BIGINT)`,
		`CREATE VIEW main.storage_view AS SELECT * FROM main.empty_table`,
		`CREATE MACRO main.pragma_storage_info(input_name) AS TABLE SELECT 903 AS row_group_id`,
		"CREATE TABLE main.wide_table AS SELECT "+strings.Join(columns, ", "),
		"CHECKPOINT")
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func storageCommand(schema, table string) protocol.Command {
	return protocol.Command{Type: "catalog", SessionID: "owner", QueryID: "inspect", RequestID: "storage",
		Catalog: &protocol.CatalogRequest{Kind: protocol.DuckDBStorageInfoCatalogKind, Schema: schema, Object: table, ObjectKind: "table"}}
}

func verifyStorageResult(t *testing.T, reply protocol.Response, count int, partial bool) {
	t.Helper()
	want := []string{"rowGroup", "column", "columnId", "columnPath", "segment", "segmentType", "rowOffset",
		"entryCount", "compression", "hasUpdates", "persistent"}
	if reply.Type != "query.result" || !reply.Connected || reply.TransactionStatus != "idle" ||
		reply.SessionID != "owner" || reply.QueryID != "inspect" || reply.RequestID != "storage" ||
		reply.RowCount != int64(count) || reply.DisplayedRowCount != count || len(reply.Rows) != count ||
		len(reply.Columns) != len(want) || reply.Truncated != partial || (reply.DisplayNotice != "") != partial ||
		reply.NativeValues != nil || reply.Source != nil {
		t.Fatalf("unexpected storage receipt: %s %s %s, %d rows", reply.Type, reply.Category, reply.Message, len(reply.Rows))
	}
	for i, name := range want {
		if column := reply.Columns[i]; column.Index != i || column.Name != name || column.Engine != "duckdb" || column.NativeType != "VARCHAR" {
			t.Fatal("storage result column drift", i, column)
		}
	}
}

func TestDuckDBNativeStorageInfoKeepsExactOriginalTable(t *testing.T) {
	path := createStorageFixture(t)
	original := snapshotBytes(t, path)
	alias := filepath.Join(t.TempDir(), "alias.duckdb")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	owner := open(t, alias)
	command := storageCommand("ODD DB", `storage. '"target"`)
	reply := owner.Catalog(t.Context(), command)
	verifyStorageResult(t, reply, 12, false)
	var groups []string
	for _, row := range reply.Rows {
		if *row[6] != "0" || *row[9] != "false" || *row[10] != "true" {
			t.Fatal("the checkpointed segment had another native offset, updates or persistence")
		}
		if *row[1] != `before "quoted"` && *row[1] != "marker" {
			t.Fatal("an alternate table or user macro supplied the output")
		}
		if *row[5] == "BIGINT" {
			if *row[2] != "0" || *row[3] != "[0]" || *row[8] != "BitPacking" {
				t.Fatal("native data path or compression changed")
			}
			index := len(groups)
			if *row[0] != strconv.Itoa(index) || *row[7] != []string{"122880", "122880", "4240"}[index] {
				t.Fatal("row group counts or exact order changed")
			}
			groups = append(groups, *row[0])
		}
		if *row[5] == "VARCHAR" && *row[8] != "DICT_FSST" {
			t.Fatal("compressed text lost its exact native codec")
		}
	}
	if !reflect.DeepEqual(groups, []string{"0", "1", "2"}) || !proveRawReadOnly(owner.conn) {
		t.Fatal("read-only storage inspection lost native row groups or owner")
	}
	verifyStorageResult(t, owner.Catalog(t.Context(), storageCommand("main", "empty_table")), 0, false)
	verifyStorageResult(t, owner.Catalog(t.Context(), storageCommand("main", "wide_table")), protocol.DuckDBStorageInfoLimit, true)
	invalid := storageCommand("main", "storage_view")
	if response := owner.Catalog(t.Context(), invalid); response.Type != "error" {
		t.Fatal("storage selector accepted a view", response.Type)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if response := owner.Catalog(cancelled, command); response.Category != "cancelled" || !response.SQLNotExecuted {
		t.Fatal("pre-dispatch Stop did not keep the original owner", response.Type, response.Category)
	}
	peer := open(t, path)
	defer peer.Close()
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(createStorageFixture(t), alias); err != nil {
		t.Fatal(err)
	}
	if response := owner.Catalog(t.Context(), command); response.Type != "error" || response.Category != "conflict" ||
		response.Connected || !response.SQLNotExecuted {
		t.Fatal("a replaced alias observed the new same-name table", response.Type, response.Category)
	}
	verifyStorageResult(t, peer.Catalog(t.Context(), command), 12, false)
	if !bytes.Equal(original, snapshotBytes(t, path)) {
		t.Fatal("storage inspection changed the original file")
	}
	mustNotExist(t, path+backupWAL)
}

func TestDuckDBNativeStorageInfoDistinguishesCommittedWALSegments(t *testing.T) {
	path := backupFixture(t, true)
	main, wal := snapshotBytes(t, path), snapshotBytes(t, path+backupWAL)
	owner := open(t, path)
	defer owner.Close()
	reply := owner.Catalog(t.Context(), storageCommand("main", "items"))
	verifyStorageResult(t, reply, 12, false)
	if !slices.ContainsFunc(reply.Rows, func(row []*string) bool {
		return *row[1] == "id" && *row[5] == "INTEGER" && *row[6] == "0" && *row[7] == "1" && *row[10] == "true"
	}) || !slices.ContainsFunc(reply.Rows, func(row []*string) bool {
		return *row[1] == "id" && *row[5] == "INTEGER" && *row[6] == "1" && *row[7] == "1" && *row[8] == "Uncompressed" && *row[10] == "false"
	}) {
		t.Fatal("checkpointed and committed uncheckpointed segments were confused")
	}
	owner.Close()
	if !bytes.Equal(main, snapshotBytes(t, path)) || !bytes.Equal(wal, snapshotBytes(t, path+backupWAL)) {
		t.Fatal("storage inspection checkpointed or changed the original file")
	}
}

func TestDuckDBManagedStorageInfoBeforeAndAfterCheckpoint(t *testing.T) {
	s, _ := checkpointFixture(t)
	managedFixtureSQL(t, s.conn, "CREATE TABLE profile_storage(i BIGINT)")
	managedFixtureSQL(t, s.conn, "INSERT INTO profile_storage VALUES(42)")
	c := storageCommand("main", "profile_storage")
	verify := func(persistent string) {
		t.Helper()
		main, wal, err := s.transferRevision()
		if err != nil {
			t.Fatal(err)
		}
		reply := s.Catalog(t.Context(), c)
		if reply.Type != "query.result" || reply.Truncated || len(reply.Rows) == 0 ||
			!slices.ContainsFunc(reply.Rows, func(row []*string) bool {
				return len(row) == 11 && *row[1] == "i" && *row[5] == "BIGINT" && *row[7] == "1" && *row[10] == persistent
			}) {
			t.Fatal("storage observation does not match the current physical state", reply.Type, len(reply.Rows), reply.Message)
		}
		after, log, err := s.transferRevision()
		if err != nil || main != after || wal != log || s.TransactionStatus() != "idle" {
			t.Fatal("storage observation changed the managed file or WAL")
		}
	}
	verify("false")
	preview := s.DuckDBCheckpoint(t.Context(), checkpointCommand(""))
	if preview.DuckDBCheckpoint == nil {
		t.Fatal("missing checkpoint review", preview.Message)
	}
	result := s.DuckDBCheckpoint(t.Context(), checkpointCommand(preview.DuckDBCheckpoint.ReviewID))
	if result.DuckDBCheckpoint == nil {
		t.Fatal("missing receipt", result.Message)
	}
	verify("true")
}
