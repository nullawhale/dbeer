//go:build cgo && darwin && arm64

package duckdb

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/protocol"
)

func TestDuckDBTransferScalarsSharedCSVCreateAndAppend(t *testing.T) {
	body, err := os.ReadFile("../../../protocol/fixtures/duckdb-transfer-scalars-v1.json")
	var fixture struct {
		Version       int
		Capability    string
		NativeTypes   []string
		InvalidValues []string
		Previews      []json.RawMessage
	}
	if err != nil || json.Unmarshal(body, &fixture) != nil || fixture.Version != protocol.Version ||
		fixture.Capability != protocol.DuckDBTransferScalarsCapability || len(fixture.NativeTypes) != 19 || len(fixture.InvalidValues) != 19 {
		t.Fatal("invalid scalar transfer fixture", err)
	}
	offset := 0
	for _, raw := range fixture.Previews {
		command, err := protocol.ParseCommand(raw)
		if err != nil || command.Transfer == nil {
			t.Fatal("scalar transfer command refused", err)
		}
		request := *command.Transfer
		request.DuckDBScalars = false
		if request.Valid("transfer.preview") {
			t.Fatal("extended mappings accepted without negotiation")
		}
		request.DuckDBScalars = true
		for i, column := range request.Columns {
			if column.DuckDBNativeType() != fixture.NativeTypes[offset+i] ||
				!column.ValidDuckDBTarget() || !column.DuckDBScalar() {
				t.Fatal("unexpected mapping for scalar", column.Type)
			}
			if _, err := dt.Normalize(appendText(fixture.InvalidValues[offset+i]), column, "duckdb"); err == nil {
				t.Fatal("lossy or malformed scalar accepted", column.Type)
			}
			if column.DuckDBOnly() {
				if _, err := dt.Normalize(request.Rows[0][i], column, "postgresql"); err == nil {
					t.Fatal("private type on server target", column.Type)
				}
			}
		}
		offset += len(request.Columns)
		t.Run(request.Target.Table, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "destination.duckdb")
			if err := Create(t.Context(), path); err != nil {
				t.Fatal(err)
			}
			request.Target.Connection.DuckDB.Path = path
			m, err := dt.New(Open, dt.Options{Root: t.TempDir(), OpenDuckDBTarget: OpenTransferTarget})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			run := runTransferFixture(t, m)
			create := run("preview", request)
			if create.State != "ready" || create.RowsRead != 2 || !reflect.DeepEqual(create.Columns, request.Columns) {
				t.Fatal("no scalar preview", create.Message, create.Diagnostics)
			}
			apply := func(plan protocol.TransferReply, created bool) {
				t.Helper()
				confirmed := protocol.TransferRequest{JobID: plan.JobID, PlanDigest: plan.PlanDigest, Confirmed: true}
				result := run("apply", confirmed)
				if result.State != "completed" || result.OutcomeUnknown || result.TableCreated != created || result.RowsWritten != 2 {
					t.Fatal("scalar receipt missing", result.State, result.Message)
				}
				if response := m.Handle(protocol.Command{Type: "transfer.apply", RequestID: "replay", Transfer: &confirmed}); response.Type != "error" {
					t.Fatal("scalar plan replayed")
				}
			}
			apply(create, true)
			describe := request
			describe.DuckDBAppend, describe.Columns = true, nil
			destination := run("describe", describe)
			if destination.State != "described" || destination.DuckDBAppend == nil || destination.DuckDBAppend.Rows != 2 ||
				!destination.DuckDBAppend.Matches(request.Columns) {
				t.Fatal("existing target lost its native shape", destination.Message)
			}
			request.DuckDBAppend, request.TargetDigest = true, destination.DuckDBAppend.Digest
			preview := run("preview", request)
			if preview.State != "ready" || preview.RowsRead != 2 {
				t.Fatal("append refused", preview.Message)
			}
			apply(preview, false)
			owner := open(t, path)
			rows := mustRead(t, owner, "SELECT * FROM main."+quoteCatalogIdentifier(request.Target.Table)).NativeValues
			if len(rows) != 4 {
				t.Fatal("wrong committed count")
			}
			for i, row := range rows {
				for j, cell := range row {
					expected := request.Rows[i%2][j]
					if expected.Kind == "null" {
						if cell.Kind != "null" {
							t.Fatal("NULL was changed", j)
						}
						continue
					}
					want := *expected.Value
					if request.Columns[j].Type == "timestampTZ" {
						want = "1969-12-31 23:59:59.999999+00"
					}
					if cell.Value == nil || *cell.Value != want || cell.NativeType != request.Columns[j].DuckDBNativeType() {
						t.Fatal("scalar changed on disk", j, cell.NativeType)
					}
				}
			}
		})
	}
	if offset != len(fixture.NativeTypes) {
		t.Fatal("missing scalar columns")
	}
}

func TestDuckDBTransferParquetScalarsRoundTrip(t *testing.T) {
	root := parquetFixtureDirectory(t)
	selection := seedImportParquet(t, filepath.Join(root, "typed.parquet"), `SELECT
		'-128'::TINYINT AS i8, '-32768'::SMALLINT AS i16, 255::UTINYINT AS u8, 65535::USMALLINT AS u16,
		4294967295::UINTEGER AS u32, '18446744073709551615'::UBIGINT AS u64, '-0'::FLOAT AS ratio, 'NaN'::DOUBLE AS score,
		TIMESTAMPTZ '1970-01-01 05:44:59.999999+05:45' AS stamp, TIME '23:59:59.123456' AS precise,
		TIMESTAMP_NS '1969-12-31 23:59:59.999999999' AS nanos, TIMESTAMP '1969-12-31 23:59:59.999999' AS micros,
		DATE '2000-02-29' AS day_key, UUID '6d46f045-8231-4f4b-9cbd-04db6ec307c6' AS token`)
	path := filepath.Join(t.TempDir(), "parquet_copy.duckdb")
	if err := Create(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	m, err := dt.New(Open, dt.Options{Root: root, OpenDuckDBTarget: OpenTransferTarget, ReadParquet: readImportFixture})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	run := runTransferFixture(t, m)
	settings := connection(path)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	request := protocol.TransferRequest{Mode: "parquet", DuckDBParquet: &selection,
		Target: &protocol.TransferEndpoint{Connection: settings, Schema: "main", Table: "exact_copy"}}
	if legacy := run("describe", request); legacy.State != "failed" || legacy.Columns != nil || legacy.PlanDigest != "" {
		t.Fatal("legacy reader admitted extended Parquet input")
	}
	request.DuckDBScalars = true
	description := run("describe", request)
	if description.State != "described" || len(description.Columns) != 14 || description.RowsRead != 1 {
		t.Fatal("missing exact Parquet mapping", description.Message)
	}
	request.Columns, request.SourceDigest = description.Columns, description.SourceDigest
	preview := run("preview", request)
	if preview.State != "ready" || !strings.Contains(preview.SQL, "TIMESTAMP WITH TIME ZONE") {
		t.Fatal("missing immutable scalar Parquet plan", preview.Message)
	}
	receipt := run("apply", protocol.TransferRequest{JobID: preview.JobID, PlanDigest: preview.PlanDigest, Confirmed: true})
	if !receipt.TableCreated || receipt.RowsWritten != 1 || receipt.State != "completed" {
		t.Fatal("missing exact Parquet receipt", receipt.Message)
	}
	actual := mustRead(t, open(t, path), "SELECT * FROM main.exact_copy")
	original, err := PreviewParquet(t.Context(), selection, root)
	if err != nil || !reflect.DeepEqual(actual.NativeValues, original.NativeValues) {
		t.Fatal("Parquet import changed an exact scalar", err)
	}
}
