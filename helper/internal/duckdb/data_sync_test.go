//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/datacomparisonjob"
	"dbeer/helper/internal/protocol"
	tc "dbeer/helper/internal/tablecapture"
)

func TestDuckDBDataComparisonExtendedExactValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "extended.duckdb")
	seedTransferSource(t, path,
		`CREATE TABLE items(t TINYINT,s SMALLINT,u UTINYINT,us USMALLINT,ui UINTEGER,ub UBIGINT,h HUGEINT,uh UHUGEINT,
		id UUID PRIMARY KEY,d DATE,tm TIME,tn TIME_NS,ts TIMESTAMP_S,tms TIMESTAMP_MS,stamp TIMESTAMP,ns TIMESTAMP_NS)`,
		`INSERT INTO items VALUES (-128,32767,255,65535,4294967295,18446744073709551615,
		'-170141183460469231731687303715884105728','340282366920938463463374607431768211455',
		'12345678-9abc-4def-9abc-0123456789ab','2024-02-29','01:02:03.123456','01:02:03.123456789',
		'2024-02-29 01:02:03','2024-02-29 01:02:03.123','2024-02-29 01:02:03.123456','2024-02-29 01:02:03.123456789')`)
	s := openTransferSource(t, path)
	table := tc.Table{Schema: "main", Name: "items"}
	if _, err := s.DescribeTableScalarKeys(t.Context(), table); !errors.Is(err, tc.ErrUnsupported) {
		t.Fatal("old comparison admitted new scalar types", err)
	}
	d, err := s.DescribeTableExtended(t.Context(), table)
	if err != nil || len(d.Columns) != 16 {
		t.Fatal("new comparison descriptor failed", err)
	}
	spec := tc.Spec{Table: table, DescriptorDigest: d.Digest, ReadLimit: 2, Keys: []string{"id"}}
	for i, c := range d.Columns {
		if c.Numeric != (i < 8) {
			t.Fatal("incorrect numeric classification", i)
		}
		spec.Columns = append(spec.Columns, c.Name)
	}
	var got []string
	_, out, err := s.CaptureTableExtended(t.Context(), spec, comparisonRows(func(row []*string) error {
		for _, v := range row {
			got = append(got, *v)
		}
		return nil
	}))
	want := []string{"-128", "32767", "255", "65535", "4294967295", "18446744073709551615", "-170141183460469231731687303715884105728", "340282366920938463463374607431768211455",
		"12345678-9abc-4def-9abc-0123456789ab", "2024-02-29", "01:02:03.123456", "01:02:03.123456789", "2024-02-29 01:02:03", "2024-02-29 01:02:03.123", "2024-02-29 01:02:03.123456", "2024-02-29 01:02:03.123456789"}
	if err != nil || out.StoredRows != 1 || !reflect.DeepEqual(got, want) {
		t.Fatal("extended scalar rows did not round-trip", err, got)
	}
}

type testSyncReader struct {
	*Session
	hook func(reviewedTxCommand) bool
}

func (s testSyncReader) ReviewDuckDBData(ctx context.Context, op protocol.DuckDBDataOperation) (bool, error) {
	return s.reviewDuckDBData(ctx, op, s.hook)
}

func TestDuckDBDataSyncCompleteReview(t *testing.T) {
	for _, test := range []string{"applied", "stale source", "stale target", "source WAL", "target WAL", "target checkpoint", "rollback", "lost commit", "read only", "read limit", "index", "selected originals", "excluded column", "mapping", "write limit", "same inode"} {
		t.Run(test, func(t *testing.T) {
			dir := t.TempDir()
			src, dst := filepath.Join(dir, "left.duckdb"), filepath.Join(dir, "right.duckdb")
			const ddl = `CREATE TABLE items (stamp TIMESTAMP_NS, part UHUGEINT, note VARCHAR, raw BLOB, PRIMARY KEY(part,stamp))`
			const equal = `('2024-02-29 00:00:00',0,NULL,NULL)`
			seedTransferSource(t, src, ddl, `INSERT INTO items VALUES `+equal+`,('2024-02-29 00:00:00.123456789',1,'NULL',from_hex('00ff')),('2024-02-29 00:00:00.000000001','340282366920938463463374607431768211455','',from_hex(''))`)
			seedTransferSource(t, dst, ddl, `INSERT INTO items VALUES `+equal+`,('2024-02-29 00:00:00.123456789',1,NULL,NULL),('2024-02-29 00:00:00.000000001',2,'extra',NULL)`)
			if test == "write limit" {
				seedTransferSource(t, src, `INSERT INTO items SELECT '2024-02-29 12:00:00',i,NULL,NULL FROM system.main.range(10,45) r(i)`)
			}
			if test == "index" {
				seedTransferSource(t, dst, `CREATE INDEX idx ON items(note)`)
			}
			if test == "same inode" {
				dst = filepath.Join(dir, "alias.duckdb")
				if err := os.Symlink(src, dst); err != nil {
					t.Fatal(err)
				}
			}
			side := func(path string, managed bool) *protocol.DataReadSide {
				owner := openTransferSource(t, path)
				table := tc.Table{Schema: "main", Name: "items"}
				d, err := owner.DescribeTableExtended(t.Context(), table)
				owner.Close()
				if err != nil {
					t.Fatal(err)
				}
				cfg := connection(path)
				cfg.Policy = &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: !managed}
				cfg.DuckDB.ReviewedWrites = managed
				return &protocol.DataReadSide{Connection: cfg, Table: table, DescriptorDigest: d.Digest, Filters: &[]tc.Filter{}, ReadLimit: 4}
			}
			managed := test != "read only"
			req := &protocol.DataComparisonRequest{Source: side(src, false), Target: side(dst, managed), DuckDBScalarKeys: true, DuckDBExtended: true, DuckDBSync: managed,
				Originals: "allColumns", Columns: []tc.Mapping{{Source: "part", Target: "part", Key: true}, {Source: "stamp", Target: "stamp", Key: true}, {Source: "note", Target: "note"}, {Source: "raw", Target: "raw"}}}
			switch test {
			case "read limit":
				req.Source.ReadLimit = 1
			case "write limit":
				req.Source.ReadLimit = 100
			case "selected originals":
				req.Originals = "selectedColumns"
			case "excluded column":
				req.Columns = req.Columns[:3]
			case "mapping":
				req.Columns[2].Target, req.Columns[3].Target = req.Columns[3].Target, req.Columns[2].Target
			}
			open := func(ctx context.Context, c protocol.Connection) (adapter.Session, error) {
				if c.DuckDB.ReviewedWrites || !c.Policy.ReadOnly {
					t.Error("capture opened a managed database")
				}
				reader, err := OpenTransferSource(ctx, c)
				if err != nil {
					return nil, err
				}
				return testSyncReader{reader.(*Session), func(k reviewedTxCommand) bool {
					if test == "rollback" && k == reviewedApplyCommand {
						if err := os.Chtimes(src, time.Now(), time.Now()); err != nil {
							t.Fatal(err)
						}
					}
					return test == "lost commit" && k == reviewedCommitCommand
				}}, nil
			}
			m, err := datacomparisonjob.New(open, datacomparisonjob.Options{Root: dir})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			call := func(kind string, r *protocol.DataComparisonRequest) protocol.Response {
				return m.Handle(protocol.Command{Type: "data." + kind, RequestID: "request", DataComparison: r})
			}
			before := snapshotBytes(t, dst)
			start := call("start", req)
			if start.DataComparison == nil {
				t.Fatal("no job", start.Message)
			}
			r := &protocol.DataComparisonRequest{JobID: start.DataComparison.JobID}
			var status *protocol.DataComparisonResponse
			for until := time.Now().Add(10 * time.Second); time.Now().Before(until); {
				status = call("status", r).DataComparison
				if status.State != "running" && status.State != "pending" {
					break
				}
				time.Sleep(time.Millisecond)
			}
			if test == "same inode" {
				if status.State != "failed" {
					t.Fatal("admitted same-file comparison")
				}
				return
			}
			if status.Summary == nil {
				t.Fatal("capture failed", status.Code)
			}
			r.ModelDigest = status.Summary.ModelDigest
			preview := call("duckdbPreview", r)
			if !reflect.DeepEqual(before, snapshotBytes(t, dst)) {
				t.Fatal("preview mutated target")
			}
			switch test {
			case "read only", "read limit", "index", "write limit", "mapping", "selected originals", "excluded column":
				if preview.Type != "error" {
					t.Fatal("ineligible sync allowed")
				}
				return
			}
			if preview.DataComparison == nil || preview.DataComparison.DuckDBReview == nil {
				t.Fatal("no sync preview", preview.Message, status.Summary.Comparison)
			}
			review := preview.DataComparison.DuckDBReview
			if review.Outcome != "preview" || review.Changes == nil || len(review.Changes.Changes) != 3 {
				t.Fatal("wrong sync preview")
			}
			r.ReviewDigest = review.ReviewDigest
			if call("duckdbApply", r).Type != "error" {
				t.Fatal("applied without confirmation")
			}
			r.Confirmed = true
			tampered := *r
			tampered.ReviewDigest = tampered.ModelDigest
			if call("duckdbApply", &tampered).Type != "error" {
				t.Fatal("applied a review with mismatched bindings")
			}
			switch test {
			case "stale source", "stale target":
				path := src
				if test == "stale target" {
					path = dst
				}
				if err := os.Chtimes(path, time.Now(), time.Now()); err != nil {
					t.Fatal(err)
				}
			case "target checkpoint":
				if err := os.WriteFile(dst+backupCheckpoint, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "source WAL", "target WAL":
				path := src
				if test == "target WAL" {
					path = dst
				}
				if err := os.WriteFile(path+".wal", nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			applied := call("duckdbApply", r)
			if applied.DataComparison == nil || applied.DataComparison.DuckDBReview == nil {
				t.Fatal("no sync receipt", applied.Message)
			}
			got := applied.DataComparison.DuckDBReview
			want := "conflict"
			if test == "applied" {
				want = "applied"
			} else if test == "lost commit" {
				want = "unknown"
			}
			if got.Outcome != want || want == "applied" && got.AppliedCount != 3 {
				t.Fatal("incorrect receipt", got.Outcome, got.AppliedCount)
			}
			if call("duckdbApply", r).Type != "error" || call("duckdbPreview", &protocol.DataComparisonRequest{JobID: r.JobID, ModelDigest: r.ModelDigest}).Type != "error" {
				t.Fatal("replayed consumed comparison")
			}
			if want == "conflict" && test != "rollback" && test != "target WAL" && test != "target checkpoint" && !reflect.DeepEqual(before, snapshotBytes(t, dst)) {
				t.Fatal("stale comparison mutated target")
			}
			if want == "applied" || want == "unknown" || test == "rollback" {
				s := openTransferSource(t, dst)
				witness := status.Summary.Source
				if test == "rollback" {
					witness = status.Summary.Target
				}
				d, err := s.DescribeTableExtended(t.Context(), req.Target.Table)
				if err != nil {
					t.Fatal(err)
				}
				witness.DescriptorDigest = d.Digest
				if _, err := s.comparisonSnapshot(t.Context(), witness, false); err != nil {
					t.Fatal("persisted rows disagree", err)
				}
			}
		})
	}
}
