//go:build cgo && darwin && arm64

package duckdb

import (
	"context"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

func (s *Session) DuckDBAtomicCreateMigrationOwner() bool { return s.managedAtomicCreate }

func (s *Session) SupportsReviewedAtomicCreateMigration() bool {
	return s.managedAtomicCreate && s.SupportsReviewedChanges()
}

func (s *Session) supportsDuckDBCreateReview() bool {
	return s.SupportsReviewedStructureCreate() || s.SupportsReviewedAtomicCreateMigration()
}

func (s *Session) StructureLoadAtomicCreate(ctx context.Context, targets [2]tableedit.Target) ([2]tableedit.Baseline, error) {
	var empty [2]tableedit.Baseline
	if !s.SupportsReviewedAtomicCreateMigration() || !s.sameFile() ||
		foldCatalogIdentifier(targets[0].Table) == foldCatalogIdentifier(targets[1].Table) {
		return empty, tableedit.ErrUnsupported
	}
	var bases [2]tableedit.Baseline
	var loadErr error
	reply := s.withReadOnlyTransaction(ctx, protocol.Command{}, func() protocol.Response {
		for i, target := range targets {
			bases[i], loadErr = s.StructureLoad(ctx, target)
			if loadErr != nil {
				return protocol.Response{Type: "error"}
			}
		}
		return protocol.Response{Type: "query.result"}
	})
	if loadErr != nil {
		return empty, loadErr
	}
	if reply.Type != "query.result" || ctx.Err() != nil || !s.sameFile() {
		return empty, tableedit.ErrStale
	}
	return bases, nil
}

func (s *Session) StructureApplyAtomicCreate(ctx context.Context, bases [2]tableedit.Baseline, plans [2]tableedit.Plan) [2]tableedit.Execution {
	return s.applyDuckDBAtomicCreate(ctx, bases, plans, nil)
}

func (s *Session) applyDuckDBAtomicCreate(ctx context.Context, bases [2]tableedit.Baseline, plans [2]tableedit.Plan,
	loseAck func(reviewedTxCommand) bool) [2]tableedit.Execution {
	refused := tableedit.Execution{State: "notStarted", Message: "A selected DuckDB target, catalog or file changed. Review both absent targets again."}
	notStarted := [2]tableedit.Execution{refused, refused}
	if !s.SupportsReviewedAtomicCreateMigration() || !s.sameFile() || bases[0].DuckDBCatalog != bases[1].DuckDBCatalog ||
		bases[0].Scope != bases[1].Scope || foldCatalogIdentifier(bases[0].Target.Table) == foldCatalogIdentifier(bases[1].Target.Table) {
		return notStarted
	}
	var drafts [2]tableedit.Draft
	var primary [2]int
	var statements [2]reviewedStatement
	for i, base := range bases {
		plan := plans[i]
		if plan.Target != base.Target || plan.BaselineID != base.ID || len(plan.SQL) != 1 || len(plan.Conditions) != 1 ||
			plan.Conditions[0].Operation.Kind != "create" || plan.Conditions[0].Operation.Key == nil {
			return notStarted
		}
		condition := plan.Conditions[0]
		drafts[i] = tableedit.Draft{Columns: condition.Columns, Keys: []tableedit.KeyEdit{*condition.Operation.Key}}
		sql, index, err := duckDBCreateSQL(base, drafts[i])
		if err != nil || plan.SQL[0] != sql {
			return notStarted
		}
		statements[i] = reviewedStatement{sql: sql, kind: db.StatementTypeCreate}
		primary[i] = index
	}
	defer func() {
		if s.conn.Ptr != nil && !s.sameFile() {
			s.Close()
		}
	}()
	tx := &reviewedTransaction{owner: s.conn, catalog: bases[0].DuckDBCatalog, plan: statements[:],
		receipt: reviewedTxReceipt{State: reviewedTxArmed}, loseAck: loseAck}
	if err := tx.Begin(ctx); err != nil {
		return s.finishDuckDBAtomicCreate(ctx, tx, refused)
	}
	for _, base := range bases {
		fresh, err := s.StructureLoad(ctx, base.Target)
		if err != nil || fresh.Fingerprint != base.Fingerprint || fresh.Scope != base.Scope || !s.sameFile() {
			return s.finishDuckDBAtomicCreate(ctx, tx, refused)
		}
	}
	var staged [2]reviewedChangeTable
	for i, base := range bases {
		if err := tx.ApplyNext(ctx); err != nil {
			return s.finishDuckDBAtomicCreate(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB refused a reviewed CREATE TABLE."})
		}
		proof, err := s.observeAtomicCreateTable(ctx, base, drafts[i], primary[i])
		if err != nil || !s.sameFile() {
			return s.finishDuckDBAtomicCreate(ctx, tx, tableedit.Execution{State: "failed", Message: "A created DuckDB table did not match its reviewed definition."})
		}
		staged[i] = proof
	}
	if !s.sameFile() {
		return s.finishDuckDBAtomicCreate(ctx, tx, tableedit.Execution{State: "failed", Message: "The selected DuckDB file changed before COMMIT."})
	}
	if err := tx.Commit(ctx); err != nil {
		return s.finishDuckDBAtomicCreate(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB could not confirm the reviewed CREATE group."})
	}
	applied := tableedit.Execution{State: "applied"}
	out := [2]tableedit.Execution{applied, applied}
	if !s.sameFile() || ctx.Err() != nil {
		applied.Message = "DuckDB confirmed both CREATE statements. Inspect the current tables separately."
		return [2]tableedit.Execution{applied, applied}
	}
	proven := s.withReadOnlyTransaction(ctx, protocol.Command{}, func() protocol.Response {
		for i, base := range bases {
			fresh, err := s.observeAtomicCreateTable(ctx, base, drafts[i], primary[i])
			if err != nil || fresh != staged[i] {
				return protocol.Response{Type: "error"}
			}
		}
		return protocol.Response{Type: "query.result"}
	})
	if proven.Type != "query.result" || ctx.Err() != nil || !s.sameFile() {
		applied.Message = "DuckDB confirmed both CREATE statements. Inspect the current tables separately."
		return [2]tableedit.Execution{applied, applied}
	}
	for i, base := range bases {
		observed := base
		observed.Target.Create = false
		observed.NativeTargetID = staged[i].identity
		observed.Fingerprint = tableedit.Fingerprint([]any{base.Scope, observed.Target, observed.NativeTargetID})
		observed.Columns = make([]tableedit.ObservedColumn, 0, 2)
		for _, column := range drafts[i].Columns {
			observed.Columns = append(observed.Columns, tableedit.ObservedColumn{Name: column.Name, NativeType: "BIGINT", Nullable: column.Nullable})
		}
		observed.Keys = []tableedit.Key{{Name: "PRIMARY", Kind: "primary", Columns: []string{staged[i].columns[primary[i]]}}}
		out[i].Observation = &observed
	}
	return out
}

func (s *Session) observeAtomicCreateTable(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft, primary int) (reviewedChangeTable, error) {
	target := base.Target
	proof, err := s.reviewedChangeTable(ctx, target.Schema, target.Table)
	if err != nil || proof.target.Catalog != base.DuckDBCatalog || proof.key != primary ||
		proof.columns != [2]string{draft.Columns[0].Name, draft.Columns[1].Name} {
		return reviewedChangeTable{}, tableedit.ErrStale
	}
	qualified := catalogRelation{database: proof.target.Catalog}.name(target.Schema, target.Table, true)
	_, rows, err := s.catalogQuery(ctx, "SELECT 1::BIGINT FROM "+qualified+" LIMIT 1")
	if err != nil || len(rows) != 0 {
		return reviewedChangeTable{}, tableedit.ErrStale
	}
	return proof, nil
}

func (s *Session) finishDuckDBAtomicCreate(ctx context.Context, tx *reviewedTransaction, result tableedit.Execution) [2]tableedit.Execution {
	settled := s.finishDuckDBStructureTransaction(ctx, tx, result)
	notStarted := tableedit.Execution{State: "notStarted", Message: result.Message}
	out := [2]tableedit.Execution{notStarted, notStarted}
	for i, step := range tx.Status().Steps {
		if !step.Dispatched {
			continue
		}
		switch {
		case settled.State == "unknown":
			out[i] = settled
		case step.Ack == reviewedAcknowledged:
			out[i] = tableedit.Execution{State: "rolledBack", Message: "DuckDB rolled back the staged CREATE on the original owner."}
		default:
			out[i] = tableedit.Execution{State: "failed", Message: result.Message}
		}
	}
	return out
}
