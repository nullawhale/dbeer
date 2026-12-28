//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

type enumReceiptProbe struct {
	duckDBEnumOwner
	loseAck func(reviewedTxCommand) bool
}

func (p enumReceiptProbe) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{p.applyEnum(ctx, base, plan, p.loseAck)}
}

func TestDuckDBEnumCreateBindsOrderedDictionariesAndRetainsAtomicReceipt(t *testing.T) {
	var fixture struct {
		Version                               int
		Purpose, Capability, SQL, Limit, Risk string
		Target                                tableedit.Target
		Draft                                 tableedit.Draft
	}
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-enum-create-v1.json")
	if err != nil || json.Unmarshal(data, &fixture) != nil || fixture.Version != 1 || fixture.Capability != protocol.DuckDBEnumCreateCapability ||
		fixture.Purpose != protocol.DuckDBEnumCreatePurpose || !tableedit.ValidDuckDBEnumCreate(fixture.Draft, fixture.Target) ||
		tableedit.ValidDuckDBCreateDraft(fixture.Draft) {
		t.Fatal("invalid enum draft fixture", err)
	}
	for _, scenario := range []string{"apply", "occupied", "stale type", "stale table", "rollback", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			ordinary, peer := reviewedCreateOwners(t)
			var store tableedit.Store
			loaded, err := store.Load(t.Context(), ordinary, fixture.Target)
			if err != nil || loaded.Baseline == nil {
				t.Fatal(err)
			}
			if _, err := store.PreviewContext(t.Context(), ordinary, loaded.Baseline.ID, fixture.Draft); err == nil {
				t.Fatal("ordinary CREATE accepted a named type")
			}
			ordinary.Close()
			settings := connection(peer.selected)
			settings.DuckDB.ReviewedWrites = true
			settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
			settings.SessionPurpose = fixture.Purpose
			open := func() duckDBEnumOwner {
				opened, err := Open(t.Context(), settings)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(opened.Close)
				return opened.(duckDBEnumOwner)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			owner := enumReceiptProbe{open(), func(cmd reviewedTxCommand) bool {
				if cmd == reviewedApplyCommand && scenario == "rollback" {
					cancel()
				}
				return cmd == reviewedCommitCommand && scenario == "unknown"
			}}
			if owner.SupportsReviewedStructureCreate() || owner.SupportsReviewedSequenceCreate() || !owner.SupportsRetainedStructureStatus() || !owner.SupportsReviewedEnumCreate() {
				t.Fatal("invalid owner")
			}
			loaded, err = store.Load(ctx, owner, fixture.Target)
			if err != nil || loaded.Baseline == nil || !slices.Equal(loaded.Baseline.Limitations, []string{fixture.Limit}) {
				t.Fatal("missing baseline", err)
			}
			base := *loaded.Baseline
			if scenario == "occupied" {
				managedFixtureSQL(t, peer.conn, `CREATE TYPE "Ticket_State" AS ENUM ('other')`)
			}
			preview, err := store.PreviewContext(ctx, owner, base.ID, fixture.Draft)
			if scenario == "occupied" {
				if err == nil || preview.Plan != nil {
					t.Fatal("case-insensitive type collision accepted")
				}
				return
			}
			if err != nil || preview.Plan == nil || !slices.Equal(preview.Plan.SQL, []string{fixture.SQL}) || !slices.Equal(preview.Plan.Risks, []string{fixture.Risk}) {
				t.Fatal("missing exact preview", err)
			}
			if scenario == "stale type" {
				managedFixtureSQL(t, peer.conn, `CREATE TYPE ticket_state AS ENUM ('other')`)
			}
			if scenario == "stale table" {
				managedFixtureSQL(t, peer.conn, `CREATE TABLE tickets(unrelated INTEGER)`)
			}
			plan := preview.Plan
			revised := *plan
			revised.SQL = []string{plan.SQL[0] + "\nDROP TABLE tickets;"}
			if owner.applyEnum(ctx, base, revised, nil).State != "notStarted" {
				t.Fatal("unreviewed SQL accepted")
			}
			apply := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "enum-create"}
			reply, err := store.Apply(ctx, owner, apply)
			out := reply.Outcome
			if err != nil || out == nil || len(out.Steps) != 1 || !reflect.DeepEqual(store.Status().Outcome, out) {
				t.Fatal("missing retained atomic outcome", err)
			}
			if _, err := store.Apply(t.Context(), owner, apply); err == nil {
				t.Fatal("replay accepted")
			}
			switch scenario {
			case "stale type", "stale table":
				if out.State != "failed" || out.Steps[0].State != "notStarted" || out.Observed != nil {
					t.Fatal("stale DDL dispatched", out.State)
				}
				return
			case "rollback":
				if out.Steps[0].State != "rolledBack" || !owner.enumMatches(t.Context(), *fixture.Draft.DuckDBEnum, false) {
					t.Fatal("partial pair survived cancellation", out.State)
				}
			case "unknown":
				if out.State != "outcomeUnknown" || out.Steps[0].State != "unknown" || out.Observed != nil || owner.TransactionStatus() != "unknown" {
					t.Fatal("lost commit acquired confirmation", out.State)
				}
			default:
				if out.State != "applied" || out.Observed == nil || !reflect.DeepEqual(out.Observed.DuckDBEnum, fixture.Draft.DuckDBEnum) || !reflect.DeepEqual(out.Observed.Columns, tableedit.DuckDBEnumColumns(fixture.Draft)) {
					t.Fatal("missing type or column observation", out.State)
				}
				managedFixtureSQL(t, peer.conn, `INSERT INTO tickets(id,state) VALUES (9, 'ready'),(10,'O''Brien')`)
			}
			owner.Close()
			peer.Close()
			inspector := open()
			req := tableedit.DuckDBInspection{PlanID: plan.ID, ExecutionID: apply.ExecutionID, Device: strconv.FormatUint(uint64(uint32(inspector.identity.device)), 10),
				Inode: strconv.FormatUint(inspector.identity.inode, 10), Tables: []string{fixture.Target.Table}, DuckDBEnum: fixture.Draft.DuckDBEnum}
			inspect := func(state string) {
				result, err := inspector.InspectDuckDBStructure(t.Context(), req)
				if err != nil || len(result.Objects) != 1 || result.Objects[0].State != state {
					t.Fatal("unexpected read-only inspection", state, err)
				}
				object := result.Objects[0]
				if state == "table" && (object.Definition == nil || !reflect.DeepEqual(object.Definition.DuckDBEnum, fixture.Draft.DuckDBEnum) ||
					!reflect.DeepEqual(object.Definition.Columns, tableedit.DuckDBEnumColumns(fixture.Draft))) {
					t.Fatal("dictionary mismatch")
				}
			}
			if scenario == "rollback" {
				inspect("absent")
				managedFixtureSQL(t, inspector.conn, `CREATE TYPE ticket_state AS ENUM ('other')`)
				inspect("unsupported")
				return
			}
			inspect("table")
			if scenario == "unknown" && store.Status().Outcome.State != "outcomeUnknown" {
				t.Fatal("sighting promoted unknown commit")
			}
			// The column retains its original standalone dictionary even
			// after the independently named type has changed.
			managedFixtureSQL(t, inspector.conn, `DROP TYPE ticket_state RESTRICT; CREATE TYPE ticket_state AS ENUM ('other')`)
			inspect("unsupported")
			revisedType := *req.DuckDBEnum
			revisedType.Labels = []string{"other"}
			req.DuckDBEnum = &revisedType
			inspect("unsupported")
		})
	}
}
