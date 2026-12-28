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

type sequenceReceiptProbe struct {
	duckDBSequenceOwner
	loseAck func(reviewedTxCommand) bool
}

func (p sequenceReceiptProbe) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{p.applySequence(ctx, base, plan, p.loseAck)}
}

func TestDuckDBSequenceCreateBindsBothObjectsAndRetainsAtomicReceipt(t *testing.T) {
	var fixture struct {
		Version                                           int
		Capability, Purpose, Expression, SQL, Limit, Risk string
		Target                                            tableedit.Target
		Draft                                             tableedit.Draft
	}
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-sequence-create-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != 1 ||
		fixture.Capability != protocol.DuckDBSequenceCreateCapability || fixture.Purpose != protocol.DuckDBSequenceCreatePurpose ||
		!tableedit.ValidDuckDBSequenceCreate(fixture.Draft, fixture.Target) || tableedit.ValidDuckDBCreateDraft(fixture.Draft) {
		t.Fatal("invalid sequence draft contract")
	}
	for _, scenario := range []string{"apply", "occupied", "stale sequence", "stale table", "rollback", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			ordinary, peer := reviewedCreateOwners(t)
			var store tableedit.Store
			loaded, err := store.Load(t.Context(), ordinary, fixture.Target)
			if err != nil || loaded.Baseline == nil {
				t.Fatal(err)
			}
			if _, err := store.PreviewContext(t.Context(), ordinary, loaded.Baseline.ID, fixture.Draft); err == nil {
				t.Fatal("ordinary CREATE accepted a sequence")
			}
			ordinary.Close()
			settings := connection(peer.selected)
			settings.DuckDB.ReviewedWrites = true
			settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
			settings.SessionPurpose = fixture.Purpose
			opened, err := Open(t.Context(), settings)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(opened.Close)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			owner := sequenceReceiptProbe{opened.(duckDBSequenceOwner), func(cmd reviewedTxCommand) bool {
				if cmd == reviewedApplyCommand && scenario == "rollback" {
					cancel()
				}
				return cmd == reviewedCommitCommand && scenario == "unknown"
			}}
			if owner.SupportsReviewedStructureCreate() || !owner.SupportsRetainedStructureStatus() || !owner.SupportsReviewedSequenceCreate() {
				t.Fatal("unexpected owner scope")
			}
			loaded, err = store.Load(ctx, owner, fixture.Target)
			if err != nil || loaded.Baseline == nil || !slices.Equal(loaded.Baseline.Limitations, []string{fixture.Limit}) {
				t.Fatal("load", err)
			}
			base := *loaded.Baseline
			if scenario == "occupied" {
				managedFixtureSQL(t, peer.conn, `CREATE SEQUENCE "Ticket_ID" START 8`)
			}
			preview, err := store.PreviewContext(ctx, owner, base.ID, fixture.Draft)
			if scenario == "occupied" {
				if err == nil || preview.Plan != nil {
					t.Fatal("case-insensitive sequence collision accepted")
				}
				return
			}
			if err != nil || preview.Plan == nil || !slices.Equal(preview.Plan.SQL, []string{fixture.SQL}) ||
				!slices.Equal(preview.Plan.Risks, []string{fixture.Risk}) {
				t.Fatal("missing exact preview", err)
			}
			if scenario == "stale sequence" {
				managedFixtureSQL(t, peer.conn, `CREATE SEQUENCE ticket_id START 9`)
			}
			if scenario == "stale table" {
				managedFixtureSQL(t, peer.conn, `CREATE TABLE tickets(unrelated INTEGER)`)
			}
			plan := preview.Plan
			apply := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "sequence-create"}
			reply, err := store.Apply(ctx, owner, apply)
			out := reply.Outcome
			if err != nil || out == nil || len(out.Steps) != 1 || !reflect.DeepEqual(store.Status().Outcome, out) {
				t.Fatal("missing retained atomic outcome", err)
			}
			switch scenario {
			case "stale table", "stale sequence":
				if out.State != "failed" || out.Steps[0].State != "notStarted" || out.Observed != nil {
					t.Fatal("stale DDL dispatched", out.State)
				}
			case "rollback":
				if out.Steps[0].State != "rolledBack" || !owner.sequenceMatches(t.Context(), base, "ticket_id", false) {
					t.Fatal("partial pair survived cancellation", out.State)
				}
				if _, err := owner.StructureLoad(t.Context(), fixture.Target); err != nil {
					t.Fatal("unexpected destination after rollback")
				}
			case "unknown":
				if out.State != "outcomeUnknown" || out.Steps[0].State != "unknown" || out.Observed != nil || owner.TransactionStatus() != "unknown" {
					t.Fatal("lost commit acquired an acknowledgement", out.State)
				}
			default:
				if out.State != "applied" || out.Observed == nil || out.Observed.Columns[1].DefaultExpression == nil ||
					*out.Observed.Columns[1].DefaultExpression != fixture.Expression {
					t.Fatal("sequence or bound column not observed", out.State, out.Steps[0].Message)
				}
				managedFixtureSQL(t, peer.conn, `INSERT INTO tickets(qty) VALUES (9),(10)`)
				_, rows, err := peer.catalogQuery(ctx, "SELECT id, label FROM tickets ORDER BY id")
				if err != nil || !reflect.DeepEqual(rows, [][]any{{int64(1), "O'Brien"}, {int64(2), "O'Brien"}}) {
					t.Fatal("sequence was advanced by observation or lost the default")
				}
			}
			if _, err := store.Apply(t.Context(), owner, apply); err == nil {
				t.Fatal("execution replay accepted")
			}
			if scenario == "unknown" || scenario == "rollback" {
				reopened, err := Open(t.Context(), settings)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				inspector := reopened.(duckDBSequenceOwner)
				request := tableedit.DuckDBInspection{PlanID: plan.ID, ExecutionID: apply.ExecutionID,
					Device: strconv.FormatUint(uint64(uint32(inspector.identity.device)), 10), Inode: strconv.FormatUint(inspector.identity.inode, 10),
					Tables: []string{fixture.Target.Table}, Sequence: fixture.Draft.DuckDBSequence}
				result, err := inspector.InspectDuckDBStructure(t.Context(), request)
				if err != nil || len(result.Objects) != 1 {
					t.Fatal("fresh inspection failed", err)
				}
				object := result.Objects[0]
				if scenario == "unknown" && (object.State != "table" || object.Definition == nil ||
					!reflect.DeepEqual(object.Definition.Columns, tableedit.DuckDBSequenceColumns(fixture.Draft)) || store.Status().Outcome.State != "outcomeUnknown") {
					t.Fatal("lost commit evidence", object.State)
				}
				if scenario == "rollback" {
					if object.State != "absent" {
						t.Fatal("rollback state was not observed")
					}
					managedFixtureSQL(t, peer.conn, `CREATE SEQUENCE ticket_id START 1`)
					result, err = inspector.InspectDuckDBStructure(t.Context(), request)
					if err != nil || result.Objects[0].State != "unsupported" {
						t.Fatal("an orphan sequence was called absent", err)
					}
				}
			}
		})
	}
}
