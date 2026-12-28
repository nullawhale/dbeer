//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"dbeer/helper/internal/adapter"
	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/protocol"
)

func transferPairFixture(t *testing.T, source, target string) protocol.TransferRequest {
	t.Helper()
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-transfer-file-pair-v1.json")
	var fixture struct {
		Version    int
		Capability string
		Describe   json.RawMessage
	}
	if err != nil || json.Unmarshal(data, &fixture) != nil || fixture.Version != protocol.Version || fixture.Capability != protocol.DuckDBTransferFilePairCapability {
		t.Fatal("invalid reviewed pair fixture")
	}
	c, err := protocol.ParseCommand(fixture.Describe)
	if err != nil || c.Transfer == nil || !c.Transfer.DuckDBScalars || !c.Transfer.DuckDBFilePair {
		t.Fatal("invalid reviewed pair command", err)
	}
	request := *c.Transfer
	request.Source.Connection.DuckDB.Path = source
	request.Target.Connection.DuckDB.Path = target
	return request
}

const transferPairFields = "(id INTEGER NOT NULL, seq UHUGEINT, label VARCHAR, payload BLOB, token UUID, instant TIMESTAMP_NS, ratio DOUBLE, stamp TIMESTAMPTZ)"
const transferPairData = `INSERT INTO reviewed_rows VALUES
(1,'340282366920938463463374607431768211455','NULL',from_hex('00ff'),'6d46f045-8231-4f4b-9cbd-04db6ec307c6','1969-12-31 23:59:59.999999999','-0','1970-01-01 05:44:59.999999+05:45'),
(2,NULL,'',from_hex(''),NULL,NULL,'NaN',NULL),(3,NULL,NULL,NULL,NULL,NULL,NULL,NULL)`

func TestDuckDBTransferFilePairExactCreateAppendAndRefusals(t *testing.T) {
	for _, scenario := range []string{"create", "append", "different order", "different width", "collated", "source changed", "target changed", "source moved before commit", "source wal", "target wal", "target checkpoint", "same inode"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			source, target := filepath.Join(root, "original.duckdb"), filepath.Join(root, "destination.duckdb")
			seedTransferSource(t, source, "CREATE TABLE reviewed_rows "+transferPairFields, transferPairData)
			switch scenario {
			case "append":
				seedTransferSource(t, target, "CREATE TABLE copied_rows "+transferPairFields, "INSERT INTO copied_rows(id) VALUES(0)")
			case "different width":
				seedTransferSource(t, target, "CREATE TABLE copied_rows "+transferPairFields, "ALTER TABLE copied_rows ALTER COLUMN id TYPE BIGINT")
			case "same inode":
				if err := os.Symlink(source, target); err != nil {
					t.Fatal(err)
				}
			default:
				if err := Create(t.Context(), target); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "source wal" {
				source = backupFixture(t, true)
			}
			if scenario == "target wal" {
				target = backupFixture(t, true)
			}
			if scenario == "target checkpoint" {
				if err := os.WriteFile(target+backupCheckpoint, []byte("preserve"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			request := transferPairFixture(t, source, target)
			if scenario == "collated" {
				seedTransferSource(t, source, "CREATE TABLE collated(label VARCHAR COLLATE NOCASE)")
				request.Source.Table = "collated"
			}
			request.DuckDBAppend = scenario == "append" || scenario == "different width"
			openTarget := func(ctx context.Context, c protocol.Connection, ro bool) (adapter.Session, error) {
				if !ro && scenario == "source moved before commit" {
					if err := os.Rename(source, source+".preserved"); err != nil {
						return nil, err
					}
				}
				return OpenTransferTarget(ctx, c, ro)
			}
			m, err := dt.New(Open, dt.Options{Root: root, OpenDuckDBSource: OpenTransferSource, OpenDuckDBTarget: openTarget})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			run := runTransferFixture(t, m)
			before, original := snapshotBytes(t, target), snapshotBytes(t, source)
			description := run("describe", request)
			switch scenario {
			case "same inode", "source wal", "target wal", "target checkpoint", "different width", "collated":
				if description.State != "failed" || description.PlanDigest != "" || !bytes.Equal(before, snapshotBytes(t, target)) || !bytes.Equal(original, snapshotBytes(t, source)) {
					t.Fatal("an unsafe pair gained a description or changed a file")
				}
				return
			}
			if description.State != "described" || len(description.Columns) != 8 || !description.Columns[0].DuckDBInteger32 {
				t.Fatal("missing source shape", description.Message)
			}
			request.SourceDigest, request.Columns = description.SourceDigest, description.Columns
			if request.DuckDBAppend {
				if description.DuckDBAppend == nil {
					t.Fatal("missing target shape")
				}
				request.Columns, request.TargetDigest = description.DuckDBAppend.Columns, description.DuckDBAppend.Digest
			}
			if scenario == "different order" {
				request.Columns[1], request.Columns[2] = request.Columns[2], request.Columns[1]
				if request.Valid("transfer.preview") {
					t.Fatal("source positions could be reordered")
				}
				request.Columns[1].SourceIndex, request.Columns[2].SourceIndex = 1, 2
			}
			preview := run("preview", request)
			if scenario == "different order" {
				if preview.State != "failed" || preview.PlanDigest != "" {
					t.Fatal("reordered source gained a plan")
				}
				return
			}
			if preview.State != "ready" || preview.RowsRead != 3 || !bytes.Equal(before, snapshotBytes(t, target)) || !bytes.Equal(original, snapshotBytes(t, source)) {
				t.Fatal("missing immutable pair preview", preview.State, preview.Message)
			}
			switch scenario {
			case "source changed":
				seedTransferSource(t, source, "UPDATE reviewed_rows SET label='changed' WHERE id=2")
			case "target changed":
				seedTransferSource(t, target, "CREATE TABLE unrelated(n INTEGER)")
				before = snapshotBytes(t, target)
			}
			confirm := protocol.TransferRequest{JobID: preview.JobID, PlanDigest: preview.PlanDigest, Confirmed: true}
			final := run("apply", confirm)
			if replay := m.Handle(protocol.Command{Type: "transfer.apply", RequestID: "replayed", Transfer: &confirm}); replay.Type != "error" {
				t.Fatal("pair was replayed")
			}
			if scenario != "create" && scenario != "append" {
				if final.State != "failed" || final.RowsWritten != 0 || final.TableCreated || final.OutcomeUnknown || !bytes.Equal(before, snapshotBytes(t, target)) {
					t.Fatal("stale pair changed destination", final.State)
				}
				return
			}
			if final.State != "completed" || final.RowsWritten != 3 || final.TableCreated == request.DuckDBAppend || final.OutcomeUnknown ||
				!bytes.Equal(original, snapshotBytes(t, source)) {
				t.Fatal("pair receipt missing", final.Message)
			}
			first := mustRead(t, open(t, source), "SELECT * FROM reviewed_rows ORDER BY id")
			second := mustRead(t, open(t, target), "SELECT * FROM copied_rows WHERE id>0 ORDER BY id")
			if !reflect.DeepEqual(first.NativeValues, second.NativeValues) {
				t.Fatal("target changed reviewed cell representations")
			}
		})
	}
}

func TestDuckDBTransferFilePairRejectsUnboundEndpoints(t *testing.T) {
	r := transferPairFixture(t, "/examples/one.duckdb", "/examples/two.duckdb")
	r.DuckDBFilePair = false
	if r.Valid("transfer.describe") {
		t.Fatal("two native endpoints permitted without opt-in")
	}
	r.DuckDBFilePair, r.DuckDBScalars = true, false
	if r.Valid("transfer.describe") {
		t.Fatal("file pair without native scalar codecs")
	}
	r.DuckDBScalars = true
	r.Target.Connection.DuckDB.Path = r.Source.Connection.DuckDB.Path
	if r.Valid("transfer.describe") {
		t.Fatal("same native path accepted")
	}
}
