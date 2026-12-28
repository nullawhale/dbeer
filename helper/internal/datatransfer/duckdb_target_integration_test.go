//go:build cgo && darwin && arm64

package datatransfer_test

import (
	"context"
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

func runDuckDBTarget(t *testing.T, request protocol.TransferRequest) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "chosen destination.duckdb")
	if err := duckdb.Create(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	settings := protocol.Connection{Engine: "duckdb", SSLMode: "disable",
		Policy: &protocol.ExecutionPolicy{Environment: "development"},
		DuckDB: &protocol.DuckDBSettings{Path: path, ReviewedWrites: true}}
	request.Target = &protocol.TransferEndpoint{Connection: settings, Schema: "main", Table: "reviewed"}
	manager, err := dt.New(openDuckDBTargetTestSource, dt.Options{Root: t.TempDir(), OpenDuckDBTarget: duckdb.OpenTransferTarget})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	job := func(operation string, payload protocol.TransferRequest) protocol.TransferReply {
		t.Helper()
		reply := manager.Handle(protocol.Command{Type: "transfer." + operation, RequestID: operation, Transfer: &payload})
		if reply.Transfer == nil {
			t.Fatalf("transfer %s refused (%s)", operation, reply.Category)
		}
		return wait(t, manager, reply.Transfer.JobID)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	description := job("describe", request)
	if description.State != "described" || len(description.Columns) != 5 {
		t.Fatalf("unexpected description: %s (%s)", description.State, description.Message)
	}
	if request.Mode == "csv" && description.Columns[4].Type != "text" ||
		request.Source != nil && request.Source.Connection.DatabaseEngine() == "postgresql" && description.Columns[4].Type != "boolean" {
		t.Fatal("CSV or native boolean source suggestion changed")
	}
	request.Columns = []protocol.TransferColumn{
		{Name: "id", SourceIndex: 0, Type: "integer"},
		{Name: "amount", SourceIndex: 1, Type: "decimal", Precision: 38, Scale: 9, Nullable: true},
		{Name: "payload", SourceIndex: 2, Type: "binary", Nullable: true},
		{Name: "note", SourceIndex: 3, Type: "text", Nullable: true},
		{Name: "active", SourceIndex: 4, Type: "boolean", Nullable: true},
	}
	request.SourceDigest = description.SourceDigest
	review := job("preview", request)
	if review.State != "ready" || review.RowsRead != 3 || review.TableCreated || review.SQL == "" {
		t.Fatalf("unexpected preview: %s (%s)", review.State, review.Message)
	}
	afterPreview, err := os.ReadFile(path)
	if err != nil || !reflect.DeepEqual(afterPreview, before) {
		t.Fatal("preview changed the managed file", err)
	}
	done := job("apply", protocol.TransferRequest{JobID: review.JobID, PlanDigest: review.PlanDigest, Confirmed: true})
	if done.State != "completed" || !done.TableCreated || done.RowsWritten != 3 || done.OutcomeUnknown {
		t.Fatalf("unexpected apply: %s (%s)", done.State, done.Message)
	}
	// Reuse the same source fixture, now explicitly appending to the
	// keyless destination. Exact duplicate multiplicities must be retained.
	request.DuckDBAppend = true
	request.Columns, request.SourceDigest = nil, ""
	description = job("describe", request)
	if description.State != "described" || description.DuckDBAppend == nil || description.DuckDBAppend.Rows != 3 {
		t.Fatalf("unexpected append description: %s (%s)", description.State, description.Message)
	}
	request.Columns = description.DuckDBAppend.Columns
	request.TargetDigest = description.DuckDBAppend.Digest
	request.SourceDigest = description.SourceDigest
	if request.Mode == "table" {
		// Swapping a numeric and text field must be rejected from the source
		// declarations even when their current values look convertible.
		request.Columns[1].SourceIndex, request.Columns[3].SourceIndex = 3, 1
		wrong := job("preview", request)
		if wrong.State != "failed" || wrong.Message != dt.ErrAppendMapping.Error() || wrong.PlanDigest != "" {
			t.Fatal("incompatible numeric and text declarations reached append review")
		}
		manager.Handle(protocol.Command{Type: "transfer.close", RequestID: "discard", Transfer: &protocol.TransferRequest{JobID: wrong.JobID}})
		request.Columns[1].SourceIndex, request.Columns[3].SourceIndex = 1, 3
	}
	review = job("preview", request)
	if review.State != "ready" || !review.Valid() || review.RowsRead != 3 || !reflect.DeepEqual(review.DuckDBAppend, description.DuckDBAppend) {
		t.Fatalf("unexpected append preview: %s (%s)", review.State, review.Message)
	}
	invocation := protocol.TransferRequest{JobID: review.JobID, PlanDigest: review.PlanDigest, Confirmed: true}
	done = job("apply", invocation)
	if done.State != "completed" || !done.Valid() || done.TableCreated || done.RowsWritten != 3 || done.OutcomeUnknown {
		t.Fatalf("unexpected append apply: %s (%s)", done.State, done.Message)
	}
	if replay := manager.Handle(protocol.Command{Type: "transfer.apply", RequestID: "replay", Transfer: &invocation}); replay.Transfer != nil {
		t.Fatal("a completed append replayed")
	}
	settings.DuckDB = &protocol.DuckDBSettings{Path: path}
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development", ReadOnly: true}
	observer, err := duckdb.Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	rows := observer.Execute(t.Context(), protocol.Command{Type: "execute",
		SQL: "SELECT id, amount, payload, note, active FROM main.reviewed ORDER BY id", ResultValues: protocol.NativeResultValuesFormat})
	text := func(value string) *string { return &value }
	expected := [][]*string{
		{text("-9223372036854775808"), text("12345678901234567890123456789.012345678"), text("AP8="), text("NULL"), text("true")},
		{text("0"), nil, text(""), text(""), text("false")},
		{text("9223372036854775807"), text("-1.120000000"), nil, nil, nil},
	}
	if rows.Type != "query.result" {
		t.Fatalf("fresh readonly verification refused (%s)", rows.Category)
	}
	if len(rows.Rows) != 2*len(expected) {
		t.Fatal("fresh native read did not retain the reviewed row count")
	}
	for i := range rows.Rows {
		for j := range expected[i/2] {
			if !reflect.DeepEqual(rows.Rows[i][j], expected[i/2][j]) {
				t.Errorf("native reopen differs at fixture row %d column %d", i+1, j+1)
			}
		}
	}
}

func openDuckDBTargetTestSource(ctx context.Context, connection protocol.Connection) (adapter.Session, error) {
	switch connection.DatabaseEngine() {
	case "postgresql":
		return postgres.Open(ctx, connection)
	case "mysql":
		return mysql.Open(ctx, connection)
	case "mariadb":
		return mariadb.Open(ctx, connection)
	default:
		return nil, dt.ErrInvalid
	}
}

func TestDuckDBTransferTargetCopiesCSVCells(t *testing.T) {
	cell := func(kind, value string) protocol.CellValue { return protocol.CellValue{Kind: kind, Value: &value} }
	null := protocol.CellValue{Kind: "null"}
	request := protocol.TransferRequest{Mode: "csv", Headers: []string{"id", "amount", "payload", "note", "active"},
		Rows: [][]protocol.CellValue{
			{cell("text", "-9223372036854775808"), cell("text", "12345678901234567890123456789.012345678"), cell("binary", "AP8="), cell("text", "NULL"), cell("text", "TRUE")},
			{cell("text", "0"), null, cell("binary", ""), cell("text", ""), cell("text", "false")},
			{cell("text", "9223372036854775807"), cell("text", "-1.12"), null, null, null},
		}}
	runDuckDBTarget(t, request)
}

func TestDuckDBTransferTargetCopiesPostgreSQL(t *testing.T) {
	dsn := os.Getenv("DBEER_TEST_DSN")
	if dsn == "" {
		t.Skip("requires the disposable PostgreSQL fixture")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid disposable PostgreSQL fixture")
	}
	conn, err := pgx.ConnectConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal("could not connect to disposable PostgreSQL")
	}
	defer conn.Close(context.Background())
	name := fmt.Sprintf("duck_target_%d", time.Now().UnixNano())
	qualified := pgx.Identifier{"public", name}.Sanitize()
	defer conn.Exec(context.Background(), "DROP TABLE IF EXISTS "+qualified)
	_, err = conn.Exec(t.Context(), "CREATE TABLE "+qualified+" (id bigint NOT NULL, amount numeric(38,9), payload bytea, note text, active boolean);\n"+
		"INSERT INTO "+qualified+" VALUES (-9223372036854775808,12345678901234567890123456789.012345678,decode('00ff','hex'),'NULL',true),"+
		"(0,NULL,decode('','hex'),'',false),(9223372036854775807,-1.12,NULL,NULL,NULL)")
	if err != nil {
		t.Fatal("could not seed disposable PostgreSQL")
	}
	request := protocol.TransferRequest{Mode: "table", Source: &protocol.TransferEndpoint{
		Connection: protocol.Connection{Engine: "postgresql", Host: cfg.Host, Port: int(cfg.Port), Database: cfg.Database,
			User: cfg.User, Password: cfg.Password, SSLMode: "disable"}, Schema: "public", Table: name}}
	runDuckDBTarget(t, request)
}

func TestDuckDBTransferTargetCopiesMySQLAndMariaDB(t *testing.T) {
	if os.Getenv("DBEER_TEST_DUCKDB_TRANSFER_TARGETS") != "1" {
		t.Skip("requires disposable MySQL and MariaDB fixtures")
	}
	_, my := crossConnections(t)
	port, err := strconv.Atoi(os.Getenv("DBEER_TEST_MARIADB_PORT"))
	if err != nil || os.Getenv("DBEER_REQUIRE_MARIADB") != "1" {
		t.Fatal("missing disposable MariaDB fixture")
	}
	maria := protocol.Connection{Engine: "mariadb", Host: os.Getenv("DBEER_TEST_MARIADB_HOST"), Port: port,
		Database: os.Getenv("DBEER_TEST_MARIADB_DATABASE"), User: os.Getenv("DBEER_TEST_MARIADB_USER"),
		Password: os.Getenv("DBEER_TEST_MARIADB_PASSWORD"), SSLMode: "disable"}
	for _, server := range []protocol.Connection{my, maria} {
		t.Run(server.DatabaseEngine(), func(t *testing.T) {
			owner, err := openDuckDBTargetTestSource(t.Context(), server)
			if err != nil {
				t.Fatal("could not connect to the disposable source")
			}
			defer owner.Close()
			name := fmt.Sprintf("duck_target_%d", time.Now().UnixNano())
			quote := mysql.QuoteIdentifier
			if server.DatabaseEngine() == "mariadb" {
				quote = mariadb.QuoteIdentifier
			}
			table := quote(server.Database) + "." + quote(name)
			execute(t, owner, "CREATE TABLE "+table+" (id BIGINT NOT NULL, amount DECIMAL(38,9), payload BLOB, note VARCHAR(16), active BOOLEAN) ENGINE=InnoDB")
			defer execute(t, owner, "DROP TABLE IF EXISTS "+table)
			execute(t, owner, "INSERT INTO "+table+" VALUES (-9223372036854775808,12345678901234567890123456789.012345678,UNHEX('00ff'),'NULL',TRUE),"+
				"(0,NULL,UNHEX(''),'',FALSE),(9223372036854775807,-1.12,NULL,NULL,NULL)")
			runDuckDBTarget(t, protocol.TransferRequest{Mode: "table", Source: &protocol.TransferEndpoint{
				Connection: server, Schema: server.Database, Table: name}})
		})
	}
}
