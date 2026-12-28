package datatransfer

import (
	"context"
	"errors"
	"io"
	"os"
	"sync/atomic"
	"testing"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
)

type appendProbe struct {
	*fakeDatabase
	target     protocol.DuckDBTransferAppend
	dispatches atomic.Int64
}

func (p *appendProbe) TransferAppendPreview(context.Context, string, string) (AppendReview, error) {
	return AppendReview{Target: p.target, SQL: `INSERT INTO "db"."main"."ledger" ("id") VALUES (CAST(? AS INTEGER));`,
		CheckRow: func([]protocol.CellValue) error { return nil }}, nil
}

func (p *appendProbe) TransferAppendApply(_ context.Context, _, _, identity string, columns []protocol.TransferColumn, read RowReader, _ func(int64)) (Result, error) {
	if identity != p.target.Digest || !p.target.Matches(columns) {
		return Result{}, ErrAppendChanged
	}
	row, err := read()
	if err != nil || len(row) != 1 || row[0].Value == nil || *row[0].Value != "7" {
		return Result{}, ErrInvalid
	}
	if _, err := read(); err != io.EOF {
		return Result{}, ErrChanged
	}
	p.dispatches.Add(1)
	return Result{OutcomeUnknown: true}, errors.New("lost acknowledgement")
}

func TestDuckDBTransferAppendRetainsOnlyFrozenRowsAndNeverReplays(t *testing.T) {
	for _, scenario := range []string{"unknown", "mutated spool", "changed target", "empty"} {
		t.Run(scenario, func(t *testing.T) {
			target := protocol.DuckDBTransferAppend{Catalog: "db", Table: "ledger", Rows: 1, Digest: Digest("original target"),
				Columns: []protocol.TransferColumn{{Name: "id", Type: "integer"}}, NativeTypes: []string{"INTEGER"}, PrimaryKey: []int{0}}
			probe := &appendProbe{fakeDatabase: &fakeDatabase{}, target: target}
			var path string
			manager, err := New(func(context.Context, protocol.Connection) (adapter.Session, error) { return nil, ErrInvalid },
				Options{Root: t.TempDir(), OpenDuckDBTarget: func(_ context.Context, _ protocol.Connection, readonly bool) (adapter.Session, error) {
					if !readonly && scenario == "mutated spool" {
						// Replace bytes after the first integrity check. A valid
						// parsed row is insufficient to identify the reviewed file.
						if err := os.WriteFile(path, []byte("[{\"kind\":\"text\", \"value\":\"7\"}]\n"), 0600); err != nil {
							return nil, err
						}
					}
					return probe, nil
				}})
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			c := protocol.Connection{Engine: "duckdb", SSLMode: "disable", Policy: &protocol.ExecutionPolicy{Environment: "development"},
				DuckDB: &protocol.DuckDBSettings{Path: "/fixture/db.duckdb", ReviewedWrites: true}}
			r := protocol.TransferRequest{Mode: "csv", DuckDBAppend: true, TargetDigest: target.Digest,
				Target:  &protocol.TransferEndpoint{Connection: c, Schema: "main", Table: "ledger"},
				Headers: []string{"id"}, Rows: [][]protocol.CellValue{{text("7")}}, Columns: target.Columns}
			if scenario == "empty" {
				r.Rows = nil
			}
			if scenario == "changed target" {
				r.TargetDigest = Digest("different target")
			}
			preview := manager.Handle(protocol.Command{Type: "transfer.preview", RequestID: "review", Transfer: &r})
			if preview.Transfer == nil {
				t.Fatal("append refused before preview")
			}
			ready := waitTransfer(t, manager, preview.Transfer.JobID)
			if scenario == "changed target" || scenario == "empty" {
				if ready.State != "failed" || ready.PlanDigest != "" {
					t.Fatal("invalid source or destination gained a plan")
				}
				return
			}
			if !ready.Valid() || ready.State != "ready" || ready.DuckDBAppend == nil {
				t.Fatal("missing append preview")
			}
			j := manager.jobs[ready.JobID]
			j.mu.Lock()
			path = j.plan.path
			j.mu.Unlock()
			r.Rows[0][0] = text("9")
			ready.Columns[0].Name = "changed"
			ready.DuckDBAppend.Columns[0].Nullable = true
			ready.DuckDBAppend.NativeTypes[0] = "BIGINT"
			ready.DuckDBAppend.PrimaryKey[0] = 1
			apply := protocol.TransferRequest{JobID: ready.JobID, PlanDigest: Digest("wrong"), Confirmed: true}
			submit := func() protocol.Response {
				return manager.Handle(protocol.Command{Type: "transfer.apply", RequestID: "apply", Transfer: &apply})
			}
			if submit().Type != "error" {
				t.Fatal("changed digest authorized append")
			}
			apply.PlanDigest = ready.PlanDigest
			apply.Confirmed = false
			if submit().Type != "error" {
				t.Fatal("unconfirmed append dispatched")
			}
			apply.Confirmed = true
			if submit().Transfer == nil {
				t.Fatal("confirmed append refused")
			}
			done := waitTransfer(t, manager, ready.JobID)
			if !done.Valid() || done.TableCreated || done.RowsWritten != 0 || done.DuckDBAppend == nil || !done.DuckDBAppend.Matches(done.Columns) {
				t.Fatal("terminal receipt lost its append binding")
			}
			if scenario == "mutated spool" {
				if done.State != "failed" || probe.dispatches.Load() != 0 {
					t.Fatal("mutated spool was written")
				}
			} else if done.State != "outcomeUnknown" || !done.OutcomeUnknown || probe.dispatches.Load() != 1 {
				t.Fatal("lost append receipt gained a known outcome")
			}
			if submit().Type != "error" || probe.applies.Load() != 0 || probe.dispatches.Load() > 1 {
				t.Fatal("append replayed or fell back to CREATE")
			}
		})
	}
}

func TestDuckDBTransferAppendChecksSourceDeclarations(t *testing.T) {
	decimal := protocol.TransferColumn{Name: "amount", Type: "decimal", Precision: 38, Scale: 9, Nullable: true}
	for _, other := range []protocol.TransferColumn{
		{Name: "amount", Type: "text", Nullable: true},
		{Name: "amount", Type: "decimal", Precision: 37, Scale: 9, Nullable: true},
		{Name: "amount", Type: "decimal", Precision: 38, Scale: 8, Nullable: true},
		{Name: "amount", Type: "decimal", Precision: 38, Scale: 9},
	} {
		if validAppendSource("postgresql", []protocol.TransferColumn{decimal}, []protocol.TransferColumn{other}) ||
			validAppendSource("postgresql", []protocol.TransferColumn{other}, []protocol.TransferColumn{decimal}) {
			t.Fatal("database source gained an implicit coercion")
		}
	}
	integer := []protocol.TransferColumn{{Name: "active", Type: "integer"}}
	boolean := []protocol.TransferColumn{{Name: "active", Type: "boolean"}}
	if validAppendSource("postgresql", integer, boolean) || !validAppendSource("mysql", integer, boolean) || !validAppendSource("mariadb", integer, boolean) {
		t.Fatal("MySQL-family boolean scope changed")
	}
}
