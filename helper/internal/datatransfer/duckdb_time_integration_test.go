//go:build cgo && darwin && arm64

package datatransfer_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/duckdb"
	"dbeer/helper/internal/protocol"
	"github.com/jackc/pgx/v5"
)

func TestDuckDBTransferPostgreSQLZonedScalarBounds(t *testing.T) {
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
	name := fmt.Sprintf("duck_time_%d", time.Now().UnixNano())
	qualified := pgx.Identifier{"public", name}.Sanitize()
	defer conn.Exec(context.Background(), "DROP TABLE IF EXISTS "+qualified)
	if _, err := conn.Exec(t.Context(), "CREATE TABLE "+qualified+" (id integer NOT NULL, stamp timestamptz)"); err != nil {
		t.Fatal("could not seed timestamp fixture")
	}
	source := protocol.TransferEndpoint{Connection: protocol.Connection{Engine: "postgresql", Host: cfg.Host, Port: int(cfg.Port), Database: cfg.Database,
		User: cfg.User, Password: cfg.Password, SSLMode: "disable"}, Schema: "public", Table: name}
	for _, test := range []struct{ name, invalid string }{
		{"BC", "0001-01-01 00:00:00+00 BC"}, {"inf", "infinity"}, {"negative inf", "-infinity"},
		{"offset before minimum", "0001-01-01 00:00:00+01"},
		{"offset after maximum", "9999-12-31 23:59:59.999999-01"}, {"exact UTC and NULL", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := conn.Exec(t.Context(), "TRUNCATE "+qualified+"; INSERT INTO "+qualified+
				" VALUES (1,'0001-01-01 05:45:00+05:45'),(2,'9999-12-31 18:59:59.999999-05'),(3,NULL)"); err != nil {
				t.Fatal("could not seed UTC limits")
			}
			if test.invalid != "" {
				if _, err := conn.Exec(t.Context(), "INSERT INTO "+qualified+" VALUES (4,$1::text::timestamptz)", test.invalid); err != nil {
					t.Fatal("could not seed incomparable instant")
				}
			}
			path := filepath.Join(t.TempDir(), "zoned.duckdb")
			if err := duckdb.Create(t.Context(), path); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			settings := protocol.Connection{Engine: "duckdb", SSLMode: "disable", Policy: &protocol.ExecutionPolicy{Environment: "development"},
				DuckDB: &protocol.DuckDBSettings{Path: path, ReviewedWrites: true}}
			manager, err := dt.New(openDuckDBTargetTestSource, dt.Options{Root: t.TempDir(), OpenDuckDBTarget: duckdb.OpenTransferTarget})
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			job := func(operation string, payload protocol.TransferRequest) protocol.TransferReply {
				t.Helper()
				response := manager.Handle(protocol.Command{Type: "transfer." + operation, RequestID: operation, Transfer: &payload})
				if response.Transfer == nil {
					t.Fatal("transfer refused", operation, response.Category)
				}
				return wait(t, manager, response.Transfer.JobID)
			}
			request := protocol.TransferRequest{Mode: "table", DuckDBScalars: true, Source: &source, Target: &protocol.TransferEndpoint{Connection: settings, Schema: "main", Table: "moments"}}
			desc := job("describe", request)
			if desc.State != "described" || len(desc.Columns) != 2 || desc.Columns[1].Type != "timestampTZ" {
				t.Fatal("missing timestamp mapping", desc.Message)
			}
			request.SourceDigest, request.Columns = desc.SourceDigest, desc.Columns
			preview := job("preview", request)
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("preview changed the destination")
			}
			if test.invalid != "" {
				if preview.State != "failed" || preview.PlanDigest != "" || preview.TableCreated {
					t.Fatal("an incomparable instant was treated as UTC or SQL NULL")
				}
				return
			}
			if preview.State != "ready" || preview.RowsRead != 3 {
				t.Fatal("UTC bounds did not round-trip", preview.Message)
			}
			receipt := job("apply", protocol.TransferRequest{JobID: preview.JobID, PlanDigest: preview.PlanDigest, Confirmed: true})
			if receipt.State != "completed" || receipt.RowsWritten != 3 || !receipt.TableCreated {
				t.Fatal("incorrect UTC receipt", receipt.Message)
			}
			settings.DuckDB = &protocol.DuckDBSettings{Path: path}
			settings.Policy = &protocol.ExecutionPolicy{Environment: "development", ReadOnly: true}
			observer, err := duckdb.Open(t.Context(), settings)
			if err != nil {
				t.Fatal(err)
			}
			defer observer.Close()
			reply := observer.Execute(t.Context(), protocol.Command{Type: "execute", SQL: "SELECT stamp FROM main.moments ORDER BY id", ResultValues: protocol.NativeResultValuesFormat})
			minimum, maximum := "0001-01-01 00:00:00+00", "9999-12-31 23:59:59.999999+00"
			if reply.Type != "query.result" || !reflect.DeepEqual(reply.Rows, [][]*string{{&minimum}, {&maximum}, {nil}}) {
				t.Fatal("UTC limits or NULL changed")
			}
		})
	}
}
