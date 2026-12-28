//go:build cgo && darwin && arm64

package datatransfer_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"dbeer/helper/internal/adapter"
	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/duckdb"
	"dbeer/helper/internal/mariadb"
	"dbeer/helper/internal/mysql"
	"dbeer/helper/internal/postgres"
	"dbeer/helper/internal/protocol"
	"github.com/jackc/pgx/v5"
)

func TestDuckDBTransferCopiesImmutableReviewedSourceToServerTargets(t *testing.T) {
	if os.Getenv("DBEER_TEST_DUCKDB_TRANSFER_TARGETS") != "1" {
		t.Skip("set with the disposable database runners")
	}
	pg, my := crossConnections(t)
	port, err := strconv.Atoi(os.Getenv("DBEER_TEST_MARIADB_PORT"))
	if err != nil || os.Getenv("DBEER_REQUIRE_MARIADB") != "1" {
		t.Fatal("disposable MariaDB transfer fixture is required")
	}
	maria := protocol.Connection{Engine: "mariadb", Host: os.Getenv("DBEER_TEST_MARIADB_HOST"), Port: port,
		Database: os.Getenv("DBEER_TEST_MARIADB_DATABASE"), User: os.Getenv("DBEER_TEST_MARIADB_USER"),
		Password: os.Getenv("DBEER_TEST_MARIADB_PASSWORD"), SSLMode: "disable"}
	opener := func(ctx context.Context, settings protocol.Connection) (adapter.Session, error) {
		switch settings.DatabaseEngine() {
		case "duckdb":
			return duckdb.Open(ctx, settings)
		case "postgresql":
			return postgres.Open(ctx, settings)
		case "mysql":
			return mysql.Open(ctx, settings)
		default:
			return mariadb.Open(ctx, settings)
		}
	}
	for _, server := range []protocol.Connection{pg, my, maria} {
		t.Run(server.DatabaseEngine(), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "transfer.duckdb")
			seed := func(statements ...string) {
				t.Helper()
				writer, err := sql.Open("duckdb", path)
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Close()
				for _, statement := range statements {
					if _, err := writer.ExecContext(t.Context(), statement); err != nil {
						t.Fatal(err)
					}
				}
			}
			seed(`CREATE TABLE source(id BIGINT, amount DECIMAL(38,18), payload BLOB, note VARCHAR, i8 TINYINT, i16 SMALLINT, i32 INTEGER, active BOOLEAN)`,
				`INSERT INTO source VALUES
				  (-9223372036854775808, '12345678901234567890.123456789012345678', from_hex('0000ff'), 'NULL', -128, -32768, -2147483648, TRUE),
				  (9223372036854775807, NULL, from_hex(''), '', 127, 32767, 2147483647, FALSE),
				  (NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL)`,
				`ALTER TABLE source ADD COLUMN u64 UBIGINT`, `ALTER TABLE source ADD COLUMN i128 HUGEINT`,
				`ALTER TABLE source ADD COLUMN u128 UHUGEINT`, `ALTER TABLE source ADD COLUMN token UUID`,
				`ALTER TABLE source ADD COLUMN clock_ns TIME_NS`, `ALTER TABLE source ADD COLUMN instant_ns TIMESTAMP_NS`,
				`ALTER TABLE source ADD COLUMN day_key DATE`, `ALTER TABLE source ADD COLUMN stamp TIMESTAMPTZ`,
				`UPDATE source SET u64='18446744073709551615', i128='-170141183460469231731687303715884105728',
				    u128='340282366920938463463374607431768211455', token='6d46f045-8231-4f4b-9cbd-04db6ec307c6',
				    clock_ns='12:34:56.123456789', instant_ns='1969-12-31 23:59:59.999999999',
				    day_key='2000-02-29', stamp='1970-01-01 05:44:59.999999+05:45' WHERE id < 0`)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			manager, err := dt.New(opener, dt.Options{Root: t.TempDir(), OpenDuckDBSource: duckdb.OpenTransferSource})
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			target := protocol.TransferEndpoint{Connection: server, Schema: server.Database, Table: fmt.Sprintf("duck_xfer_%d", time.Now().UnixNano())}
			if server.DatabaseEngine() == "postgresql" {
				target.Schema = "public"
			}
			source := protocol.TransferEndpoint{Connection: protocol.Connection{Engine: "duckdb", SSLMode: "disable",
				Policy: &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: true}, DuckDB: &protocol.DuckDBSettings{Path: path}},
				Schema: "main", Table: "source"}
			describe := protocol.TransferRequest{Mode: "table", Source: &source, Target: &target, DuckDBScalars: true}
			job := func(operation string, payload *protocol.TransferRequest) protocol.TransferReply {
				t.Helper()
				response := manager.Handle(protocol.Command{Type: "transfer." + operation, RequestID: operation, Transfer: payload})
				if response.Transfer == nil {
					t.Fatalf("transfer %s refused: %s", operation, response.Category)
				}
				return wait(t, manager, response.Transfer.JobID)
			}
			described := job("describe", &describe)
			if described.State != "described" || len(described.Columns) != 16 || described.Columns[7].Type != "boolean" ||
				described.Columns[8].Precision != 20 || described.Columns[9].Precision != 39 || described.Columns[10].Precision != 39 ||
				described.Columns[15].Type != "timestampTZ" || described.SourceDigest == "" {
				t.Fatalf("source description failed: %s %s", described.State, described.Message)
			}
			preview := describe
			preview.SourceDigest, preview.Columns = described.SourceDigest, described.Columns
			review := job("preview", &preview)
			if review.State != "ready" || review.RowsRead != 3 || review.PlanDigest == "" {
				t.Fatalf("transfer review failed: %s %s", review.State, review.Message)
			}
			after, err := os.ReadFile(path)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("source was changed by description or review")
			}
			quote := mysql.QuoteIdentifier
			if server.DatabaseEngine() == "mariadb" {
				quote = mariadb.QuoteIdentifier
			}
			name := quote(target.Schema) + "." + quote(target.Table)
			checkSQL := "SELECT CAST(id AS CHAR),CAST(amount AS CHAR),HEX(payload),note,CAST(i8 AS CHAR),CAST(i16 AS CHAR),CAST(i32 AS CHAR),CAST(active AS CHAR) FROM " + name + " ORDER BY id IS NULL,id"
			yes, no := "1", "0"
			firstBlob := "0000FF"
			if server.DatabaseEngine() == "postgresql" {
				name = pgx.Identifier{target.Schema, target.Table}.Sanitize()
				checkSQL = "SELECT id::text,amount::text,encode(payload,'hex'),note,i8::text,i16::text,i32::text,active::text FROM " + name + " AS dst ORDER BY dst.id NULLS LAST"
				yes, no = "true", "false"
				firstBlob = "0000ff"
			}
			observer, err := opener(t.Context(), server)
			if err != nil {
				t.Fatal("cannot inspect disposable destination")
			}
			defer observer.Close()
			defer execute(t, observer, "DROP TABLE IF EXISTS "+name)
			beforeApply := observer.Execute(t.Context(), protocol.Command{Type: "execute", SQL: checkSQL})
			if beforeApply.Type != "error" || (beforeApply.SQLState != "42P01" && beforeApply.SQLState != "42S02") {
				t.Fatal("preview did not preserve destination absence")
			}
			seed(`UPDATE source SET note='changed after preview' WHERE id IS NOT NULL`)
			applied := job("apply", &protocol.TransferRequest{JobID: review.JobID, PlanDigest: review.PlanDigest, Confirmed: true})
			if applied.State != "completed" || applied.RowsWritten != 3 || !applied.TableCreated || applied.OutcomeUnknown {
				t.Fatalf("transfer apply failed: %s %s", applied.State, applied.Message)
			}
			text := func(value string) *string { return &value }
			want := [][]*string{
				{text("-9223372036854775808"), text("12345678901234567890.123456789012345678"), text(firstBlob), text("NULL"), text("-128"), text("-32768"), text("-2147483648"), text(yes)},
				{text("9223372036854775807"), nil, text(""), text(""), text("127"), text("32767"), text("2147483647"), text(no)},
				{nil, nil, nil, nil, nil, nil, nil, nil},
			}
			result := execute(t, observer, checkSQL)
			if len(result.Rows) != len(want) {
				t.Fatalf("target returned %d rows for %d reviewed rows", len(result.Rows), len(want))
			}
			for i, row := range result.Rows {
				if len(row) != len(want[i]) {
					t.Fatalf("destination row %d did not contain every reviewed column", i+1)
				}
				for j, cell := range row {
					if !reflect.DeepEqual(cell, want[i][j]) {
						t.Errorf("target cell %d/%d differs from reviewed value (NULL=%t, expected NULL=%t)", i+1, j+1, cell == nil, want[i][j] == nil)
					}
				}
			}
			fields := "CAST(u64 AS CHAR),CAST(i128 AS CHAR),CAST(u128 AS CHAR),token,clock_ns,instant_ns,CAST(day_key AS CHAR),CAST(stamp AS CHAR)"
			if server.DatabaseEngine() == "postgresql" {
				fields = "u64::text,i128::text,u128::text,token,clock_ns,instant_ns,day_key::text,(stamp AT TIME ZONE 'UTC')::text"
			}
			extended := execute(t, observer, "SELECT "+fields+" FROM "+name+" WHERE id < 0")
			if !reflect.DeepEqual(extended.Rows, [][]*string{{
				text("18446744073709551615"), text("-170141183460469231731687303715884105728"),
				text("340282366920938463463374607431768211455"), text("6d46f045-8231-4f4b-9cbd-04db6ec307c6"),
				text("12:34:56.123456789"), text("1969-12-31 23:59:59.999999999"), text("2000-02-29"),
				text("1969-12-31 23:59:59.999999"),
			}}) {
				t.Fatal("a portable DuckDB scalar changed on the destination")
			}
		})
	}
}
