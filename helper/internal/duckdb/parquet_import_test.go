//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

func seedImportParquet(t *testing.T, path, sql string) protocol.DuckDBParquetPreviewRequest {
	t.Helper()
	err := withLogicalNativeOwner(t.Context(), nil, []string{path}, func(conn db.Connection) error {
		return logicalNativeExec(t.Context(), conn, "COPY ("+sql+") TO "+logicalLiteral(path)+" (FORMAT parquet)")
	})
	if err != nil {
		t.Fatal(err)
	}
	id := parquetPick(t, path).Identity
	return protocol.DuckDBParquetPreviewRequest{Path: path, FileIdentity: protocol.DuckDBAgentFileIdentity{
		Device: strconv.FormatUint(uint64(uint32(id.device)), 10), Inode: strconv.FormatUint(id.inode, 10)}}
}

func readImportFixture(ctx context.Context, request protocol.DuckDBParquetPreviewRequest) (dt.ParquetCapture, error) {
	var captured dt.ParquetCapture
	var out bytes.Buffer
	raw, _ := json.Marshal(request)
	if err := RunParquetImportWorker(ctx, bytes.NewReader(raw), &out); err != nil {
		return captured, err
	}
	err := json.Unmarshal(out.Bytes(), &captured)
	return captured, err
}

const typedParquetRows = `SELECT (i+2)::INTEGER AS id, (12345678901234567890123456789.012345600)::DECIMAL(38,9) AS amount,
	CASE WHEN i=0 THEN from_hex('00ff') WHEN i=1 THEN from_hex('') ELSE NULL END AS payload,
	CASE WHEN i=0 THEN 'NULL' WHEN i=1 THEN '' ELSE NULL END AS note,
	CASE WHEN i=0 THEN true WHEN i=1 THEN false ELSE NULL END AS active
	FROM system.main.range(123) t(i)`

func TestDuckDBParquetImportCompleteTypedValuesAndSourceRevision(t *testing.T) {
	root := parquetFixtureDirectory(t)
	path := filepath.Join(root, "selected '[?]'.parquet")
	request := seedImportParquet(t, path, typedParquetRows)
	capture, err := readImportFixture(t.Context(), request)
	if err != nil || len(capture.Rows) != 123 || len(capture.Columns) != 5 || capture.Columns[0].DuckDBNativeType() != "INTEGER" ||
		capture.Columns[1].DuckDBNativeType() != "DECIMAL(38,9)" || *capture.Rows[0][1].Value != "12345678901234567890123456789.012345600" ||
		*capture.Rows[0][2].Value != "AP8=" || *capture.Rows[1][2].Value != "" || *capture.Rows[0][3].Value != "NULL" ||
		*capture.Rows[1][3].Value != "" || capture.Rows[2][3].Kind != "null" || *capture.Rows[1][4].Value != "false" || capture.Rows[2][4].Kind != "null" {
		t.Fatal("Parquet reader did not preserve the complete typed source", err)
	}
	stable, err := readImportFixture(t.Context(), request)
	if err != nil || stable.Revision != capture.Revision {
		t.Fatal("unchanged source was not stable", err)
	}
	if err := os.Chtimes(path, time.Unix(1, 0), time.Unix(2, 0)); err != nil {
		t.Fatal(err)
	}
	changed, err := readImportFixture(t.Context(), request)
	if err != nil || changed.Revision == capture.Revision {
		t.Fatal("changed source revision was reused", err)
	}
	for i, sql := range []string{"SELECT TIMESTAMPTZ 'infinity' AS unbounded", "SELECT [1,2] AS nested", "SELECT i FROM system.main.range(10001) t(i)"} {
		bad := seedImportParquet(t, filepath.Join(root, "invalid"+strconv.Itoa(i)+".parquet"), sql)
		if partial, err := readImportFixture(t.Context(), bad); err == nil || partial.Rows != nil {
			t.Fatal("invalid source yielded partial values")
		}
	}
}

func TestParquetPreviewExtendedScalarsRemainExact(t *testing.T) {
	root := parquetFixtureDirectory(t)
	source := seedImportParquet(t, filepath.Join(root, "typed.parquet"), `SELECT
		'18446744073709551615'::UBIGINT AS big, '1.5'::FLOAT AS ratio, '-2.25'::DOUBLE AS score,
		TIMESTAMPTZ '1970-01-01 05:44:59.999999+05:45' AS stamp, TIME '23:59:59.123456' AS precise,
		UUID '6d46f045-8231-4f4b-9cbd-04db6ec307c6' AS token`)
	preview, err := PreviewParquet(t.Context(), source, root)
	if err != nil || !preview.Valid() || preview.HasMore || len(preview.Rows) != 1 || len(preview.Columns) != 6 {
		t.Fatal("extended scalar preview unavailable", err)
	}
	for i, expected := range [][2]string{
		{"UBIGINT", "18446744073709551615"}, {"FLOAT", "3fc00000"}, {"DOUBLE", "c002000000000000"},
		{"TIMESTAMP WITH TIME ZONE", "1969-12-31 23:59:59.999999+00"}, {"TIME", "23:59:59.123456"},
		{"UUID", "6d46f045-8231-4f4b-9cbd-04db6ec307c6"},
	} {
		value := preview.NativeValues[0][i]
		if value.NativeType != expected[0] || value.Value == nil || *value.Value != expected[1] {
			t.Fatalf("preview lost exact %s value", expected[0])
		}
	}
}

func TestDuckDBParquetImportFrozenCreateAppendAndStaleApply(t *testing.T) {
	for _, scenario := range []string{"create", "append", "stale", "replace before append", "stale preview", "conflict"} {
		t.Run(scenario, func(t *testing.T) {
			root := parquetFixtureDirectory(t)
			selection := seedImportParquet(t, filepath.Join(root, "input.parquet"), typedParquetRows)
			target := filepath.Join(root, "output.duckdb")
			initial := "INSERT INTO ledger VALUES (1,1.25,NULL,'prior',true)"
			if scenario == "conflict" {
				initial = "INSERT INTO ledger VALUES (2,1.25,NULL,'prior',true)"
			}
			seedTransferSource(t, target, "CREATE TABLE ledger(id INTEGER PRIMARY KEY,amount DECIMAL(38,9) NOT NULL,payload BLOB,note VARCHAR,active BOOLEAN)", initial)
			before, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			m, err := dt.New(Open, dt.Options{Root: root, OpenDuckDBTarget: OpenTransferTarget, ReadParquet: readImportFixture})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			run := runTransferFixture(t, m)
			settings := connection(target)
			settings.DuckDB.ReviewedWrites = true
			settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
			req := protocol.TransferRequest{Mode: "parquet", DuckDBParquet: &selection, DuckDBAppend: scenario == "append" || scenario == "conflict" || scenario == "replace before append",
				Target: &protocol.TransferEndpoint{Connection: settings, Schema: "main", Table: "imported"}}
			if req.DuckDBAppend {
				req.Target.Table = "ledger"
			}
			description := run("describe", req)
			if description.State != "described" || description.SourceDigest == "" || description.RowsRead != 123 {
				t.Fatal("no Parquet description", description.Message)
			}
			req.Columns, req.SourceDigest = description.Columns, description.SourceDigest
			if req.DuckDBAppend {
				req.Columns = description.DuckDBAppend.Columns
				req.TargetDigest = description.DuckDBAppend.Digest
			}
			touch := func() {
				if err := os.Chtimes(selection.Path, time.Unix(1, 0), time.Unix(2, 0)); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "stale preview" {
				touch()
			}
			preview := run("preview", req)
			if scenario == "conflict" || scenario == "stale preview" {
				if preview.State != "failed" || preview.PlanDigest != "" {
					t.Fatal("invalid Parquet import gained a plan")
				}
				return
			}
			if preview.State != "ready" || preview.RowsRead != 123 || !strings.Contains(preview.SQL, "INTEGER") || preview.SourceDigest != description.SourceDigest {
				t.Fatal("missing exact preview", preview.Message)
			}
			if scenario == "stale" {
				touch()
			} else if scenario == "replace before append" {
				if err := os.Rename(selection.Path, selection.Path+".original"); err != nil {
					t.Fatal(err)
				}
				// Even an identical replacement with the same filename cannot
				// take over the explicitly selected inode after approval.
				seedImportParquet(t, selection.Path, typedParquetRows)
			}
			commit := protocol.TransferRequest{JobID: preview.JobID, PlanDigest: preview.PlanDigest, Confirmed: true}
			final := run("apply", commit)
			if scenario == "stale" || scenario == "replace before append" {
				after, err := os.ReadFile(target)
				if err != nil || final.State != "failed" || final.RowsWritten != 0 || final.TableCreated || !bytes.Equal(before, after) {
					t.Fatal("stale source changed destination", err, final.State)
				}
			} else if final.State != "completed" || final.RowsWritten != 123 || final.TableCreated == req.DuckDBAppend {
				t.Fatal("missing exact apply receipt", final.State, final.Message)
			}
			if again := m.Handle(protocol.Command{Type: "transfer.apply", RequestID: "again", Transfer: &commit}); again.Type != "error" {
				t.Fatal("Parquet plan replayed")
			}
		})
	}
}

func runTransferFixture(t *testing.T, m *dt.Manager) func(string, protocol.TransferRequest) protocol.TransferReply {
	return func(action string, req protocol.TransferRequest) protocol.TransferReply {
		t.Helper()
		response := m.Handle(protocol.Command{Type: "transfer." + action, RequestID: "request", Transfer: &req})
		for i := 0; i < 12000 && response.Transfer != nil && (response.Transfer.State == "pending" || response.Transfer.State == "running"); i++ {
			time.Sleep(5 * time.Millisecond)
			response = m.Handle(protocol.Command{Type: "transfer.status", RequestID: "status", Transfer: &protocol.TransferRequest{JobID: response.Transfer.JobID}})
		}
		if response.Transfer == nil || !response.Transfer.Valid() {
			t.Fatal("transfer command or reply refused", action, response.Category)
		}
		return *response.Transfer
	}
}
