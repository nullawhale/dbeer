//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"slices"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

func (s *Session) DuckDBAtomicCreateMigrationOwner() bool { return s.managedAtomicCreate }

func (s *Session) SupportsReviewedAtomicCreateMigration() bool {
	return s.managedAtomicCreate && s.SupportsReviewedChanges()
}

func (s *Session) SupportsReviewedAtomicCreateAppend() bool {
	return AtomicCreateAppendAvailable() && s.SupportsReviewedAtomicCreateMigration()
}

func (s *Session) SupportsDuckDBAtomicCreateAppend() bool {
	return AtomicCreateAppendAvailable() && s.SupportsReviewedChanges() && !s.SupportsRetainedStructureStatus()
}

func (s *Session) supportsDuckDBCreateReview() bool {
	return s.SupportsReviewedStructureCreate() || s.SupportsReviewedAtomicCreateMigration()
}

func (s *Session) StructureLoadAtomicCreate(ctx context.Context, targets []tableedit.Target) ([]tableedit.Baseline, error) {
	return s.loadDuckDBAtomicCreate(ctx, targets, false)
}

func (s *Session) StructureLoadAtomicCreateAppend(ctx context.Context, targets []tableedit.Target) ([]tableedit.Baseline, error) {
	return s.loadDuckDBAtomicCreate(ctx, targets, true)
}

// An append baseline is bound to the existing table. Compare its containing
// catalog and schema with every other target, including in append-only groups.
func (s *Session) atomicTarget(ctx context.Context, target tableedit.Target) (tableedit.Baseline, string, reviewedPayloadState, error) {
	if target.Create {
		base, err := s.StructureLoad(ctx, target)
		return base, base.Scope, reviewedPayloadState{}, err
	}
	state, err := s.observeReviewedPayload(ctx, target, "BIGINT")
	if err != nil {
		return tableedit.Baseline{}, "", reviewedPayloadState{}, err
	}
	table := state.table
	scope := s.duckDBCreateScope(table.target.Catalog, table.databaseOID, table.schemaOID)
	return s.columnAppendBaseline(target, state, reviewedAppendedColumn{}), scope, state, nil
}

func (s *Session) loadDuckDBAtomicCreate(ctx context.Context, targets []tableedit.Target, mixed bool) ([]tableedit.Baseline, error) {
	if !s.SupportsReviewedAtomicCreateMigration() || !s.sameFile() || len(targets) < 1 || !mixed && len(targets) < 2 || len(targets) > tableedit.DuckDBAtomicCreateMaxTables {
		return nil, tableedit.ErrUnsupported
	}
	if mixed && !s.SupportsReviewedAtomicCreateAppend() {
		return nil, tableedit.ErrUnsupported
	}
	names := make(map[string]bool, len(targets))
	hasAppend := false
	for _, target := range targets {
		name := foldCatalogIdentifier(target.Table)
		if names[name] {
			return nil, tableedit.ErrUnsupported
		}
		names[name] = true
		hasAppend = hasAppend || !target.Create
	}
	if !mixed && hasAppend {
		return nil, tableedit.ErrUnsupported
	}
	bases := make([]tableedit.Baseline, len(targets))
	var loadErr error
	reply := s.withReadOnlyTransaction(ctx, protocol.Command{}, func() protocol.Response {
		var groupScope string
		for i, target := range targets {
			var scope string
			bases[i], scope, _, loadErr = s.atomicTarget(ctx, target)
			if loadErr != nil || i > 0 && scope != groupScope {
				return protocol.Response{Type: "error"}
			}
			groupScope = scope
		}
		return protocol.Response{Type: "query.result"}
	})
	if loadErr != nil {
		return nil, loadErr
	}
	if reply.Type != "query.result" || ctx.Err() != nil || !s.sameFile() {
		return nil, tableedit.ErrStale
	}
	return bases, nil
}

func (s *Session) StructurePrepareAtomicColumns(base tableedit.Baseline, columns []tableedit.Column) (tableedit.Prepared, error) {
	var prepared tableedit.Prepared
	if !s.SupportsReviewedAtomicCreateAppend() || len(columns) == 0 || len(columns) > tableedit.DuckDBAtomicMaxStatements ||
		base.Engine != "duckdb" || !tableedit.ValidBaseline(base) {
		return prepared, tableedit.ErrUnsupported
	}
	for _, column := range columns {
		if !tableedit.ValidDuckDBColumnAppendDraft(tableedit.Draft{Columns: []tableedit.Column{column}}) {
			return tableedit.Prepared{}, tableedit.ErrUnsupported
		}
		native := reviewedAppendedColumn{column.Name, tableedit.DuckDBScalarNativeType(column.Type)}
		var sql string
		if base.Target.Create {
			qualified := catalogRelation{database: base.DuckDBCatalog}.name(base.Target.Schema, base.Target.Table, true)
			sql = "ALTER TABLE " + qualified + " ADD COLUMN " + quoteCatalogIdentifier(native.name) + " " + native.nativeType + ";"
		} else {
			var err error
			sql, err = duckDBAppendSQL(base, native)
			if err != nil {
				return tableedit.Prepared{}, err
			}
		}
		prepared.SQL = append(prepared.SQL, sql)
		prepared.Conditions = append(prepared.Conditions, tableedit.Condition{Operation: tableedit.Operation{Kind: "add", Column: &column}})
	}
	return prepared, nil
}

func (s *Session) StructureApplyAtomicCreate(ctx context.Context, bases []tableedit.Baseline, plans []tableedit.Plan) []tableedit.Execution {
	return s.applyDuckDBAtomicCreate(ctx, bases, plans, nil)
}

func (s *Session) StructureApplyAtomicCreateAppend(ctx context.Context, bases []tableedit.Baseline, plans []tableedit.Plan) []tableedit.Execution {
	return s.applyDuckDBAtomicCreateGroup(ctx, bases, plans, true, nil)
}

func (s *Session) applyDuckDBAtomicCreate(ctx context.Context, bases []tableedit.Baseline, plans []tableedit.Plan,
	loseAck func(reviewedTxCommand) bool) []tableedit.Execution {
	return s.applyDuckDBAtomicCreateGroup(ctx, bases, plans, false, loseAck)
}

func (s *Session) applyDuckDBAtomicCreateGroup(ctx context.Context, bases []tableedit.Baseline, plans []tableedit.Plan,
	mixed bool, loseAck func(reviewedTxCommand) bool) []tableedit.Execution {
	if len(bases) == 0 || len(bases) > tableedit.DuckDBAtomicCreateMaxTables || len(plans) != len(bases) {
		return nil
	}
	total := 0
	for _, plan := range plans {
		total += len(plan.SQL)
	}
	if total < 2 || total > tableedit.DuckDBAtomicMaxStatements {
		return nil
	}
	refused := tableedit.Execution{State: "notStarted", Message: "A selected DuckDB target, catalog or file changed. Review the absent targets again."}
	if mixed {
		refused.Message = "A selected DuckDB target, file or original value changed. Preview the migration again."
	}
	notStarted := slices.Repeat([]tableedit.Execution{refused}, total)
	if !s.SupportsReviewedAtomicCreateMigration() || !s.sameFile() {
		return notStarted
	}
	if mixed && !s.SupportsReviewedAtomicCreateAppend() {
		return notStarted
	}
	drafts := make([]tableedit.Draft, len(bases))
	statements := make([]reviewedStatement, 0, total)
	names := make(map[string]bool, len(bases))
	appended := make([][]reviewedAppendedColumn, len(bases))
	hasAppend := false
	for i, base := range bases {
		name := foldCatalogIdentifier(base.Target.Table)
		if base.DuckDBCatalog != bases[0].DuckDBCatalog || !mixed && base.Scope != bases[0].Scope || names[name] {
			return notStarted
		}
		names[name] = true
		plan := plans[i]
		if plan.Target != base.Target || plan.BaselineID != base.ID || len(plan.SQL) == 0 || len(plan.Conditions) != len(plan.SQL) {
			return notStarted
		}
		offset := 0
		seen := map[string]bool{}
		if base.Target.Create {
			condition := plan.Conditions[0]
			create, ok := tableedit.DuckDBCreateIntent(condition)
			if !ok {
				return notStarted
			}
			drafts[i] = create
			sql, err := duckDBCreateSQL(base, drafts[i])
			if err != nil || plan.SQL[0] != sql || len(condition.Columns)+len(plan.SQL)-1 > tableedit.DuckDBCreateMaxColumns {
				return notStarted
			}
			for _, column := range condition.Columns {
				seen[foldCatalogIdentifier(column.Name)] = true
			}
			statements = append(statements, reviewedStatement{sql: sql, kind: db.StatementTypeCreate})
			offset++
		}
		for j := offset; j < len(plan.Conditions); j++ {
			operation := plan.Conditions[j].Operation
			column := operation.Column
			if !mixed || operation.Kind != "add" || column == nil || seen[foldCatalogIdentifier(column.Name)] {
				return notStarted
			}
			seen[foldCatalogIdentifier(column.Name)] = true
			prepared, err := s.StructurePrepareAtomicColumns(base, []tableedit.Column{*column})
			if err != nil || prepared.SQL[0] != plan.SQL[j] {
				return notStarted
			}
			hasAppend = true
			appended[i] = append(appended[i], reviewedAppendedColumn{column.Name, tableedit.DuckDBScalarNativeType(column.Type)})
			statements = append(statements, reviewedStatement{sql: prepared.SQL[0], kind: db.StatementTypeAlter})
		}
	}
	if mixed != hasAppend {
		return notStarted
	}
	release, err := s.reserveManagedWriter(ctx)
	if err != nil {
		return notStarted
	}
	defer release()
	defer func() {
		if s.conn.Ptr != nil && !s.sameFile() {
			s.Close()
		}
	}()
	tx := &reviewedTransaction{owner: s.conn, catalog: bases[0].DuckDBCatalog, plan: statements,
		receipt: reviewedTxReceipt{State: reviewedTxArmed}, loseAck: loseAck}
	if err := tx.Begin(ctx); err != nil {
		return s.finishDuckDBAtomicCreate(ctx, tx, refused)
	}
	var groupScope string
	parents := make(map[string]tableedit.Draft)
	payloads := make([]reviewedPayloadState, len(bases))
	for i, base := range bases {
		fresh, scope, original, err := s.atomicTarget(ctx, base.Target)
		if err != nil || i > 0 && scope != groupScope || !s.sameFile() || fresh.Fingerprint != base.Fingerprint ||
			fresh.NativeTargetID != base.NativeTargetID || fresh.Scope != base.Scope || fresh.DuckDBCatalog != base.DuckDBCatalog ||
			base.Target.Create && !s.matchesDuckDBCreateEvidence(ctx, base, drafts[i], plans[i].Conditions[0].DuckDBCreate, parents) {
			return s.finishDuckDBAtomicCreate(ctx, tx, refused)
		}
		if base.Target.Create {
			parents[base.Target.Table] = drafts[i]
		}
		groupScope, payloads[i] = scope, original
	}
	staged := make([]tableedit.Baseline, len(bases))
	for i, base := range bases {
		if base.Target.Create && drafts[i].AuthoringVersion == 2 {
			// Prior steps have now been observed inside this transaction.
			// Verify every reference against the actual native key before DDL.
			if _, err := s.duckDBCreateEvidence(ctx, base, drafts[i], nil); err != nil {
				return s.finishDuckDBAtomicCreate(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB could not verify a reviewed parent key."})
			}
		}
		for j, condition := range plans[i].Conditions {
			if err := tx.ApplyNext(ctx); err != nil {
				return s.finishDuckDBAtomicCreate(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB refused a reviewed migration statement."})
			}
			if !base.Target.Create {
				columns := appended[i][:j+1]
				after, err := s.observeReviewedPayloadWithAppends(ctx, base.Target, "BIGINT", columns)
				if err != nil || !sameReviewedPayload(payloads[i], after) || !s.sameFile() {
					return s.finishDuckDBAtomicCreate(ctx, tx, tableedit.Execution{State: "failed", Message: "The appended columns and exact original rows could not be verified."})
				}
				staged[i] = s.columnAppendBaseline(base.Target, after, columns[0])
				for _, column := range columns[1:] {
					staged[i].Columns = append(staged[i].Columns, tableedit.ObservedColumn{Name: column.name, NativeType: column.nativeType, Nullable: true})
				}
				if !tableedit.ValidDuckDBAtomicAppendObservation(base, staged[i], plans[i].Conditions[:j+1]) {
					return s.finishDuckDBAtomicCreate(ctx, tx, tableedit.Execution{State: "failed", Message: "The staged DuckDB table changed unexpectedly."})
				}
				payloads[i] = after
				continue
			}
			if j > 0 {
				drafts[i].Columns = append(drafts[i].Columns, *condition.Operation.Column)
			}
			proof, err := s.observeDuckDBCreateIdentity(ctx, base, drafts[i])
			if err != nil || !s.sameFile() {
				return s.finishDuckDBAtomicCreate(ctx, tx, tableedit.Execution{State: "failed", Message: "A created DuckDB table did not match its reviewed definition."})
			}
			staged[i] = duckDBCreatedObservation(base, drafts[i], proof)
		}
	}
	if !s.sameFile() {
		return s.finishDuckDBAtomicCreate(ctx, tx, tableedit.Execution{State: "failed", Message: "The selected DuckDB file changed before COMMIT."})
	}
	if err := tx.Commit(ctx); err != nil {
		return s.finishDuckDBAtomicCreate(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB could not confirm the reviewed migration."})
	}
	appliedWithoutObservation := tableedit.Execution{State: "applied", Message: "DuckDB confirmed the migration. Inspect the current tables separately."}
	if !s.sameFile() || ctx.Err() != nil {
		return slices.Repeat([]tableedit.Execution{appliedWithoutObservation}, total)
	}
	proven := s.withReadOnlyTransaction(ctx, protocol.Command{}, func() protocol.Response {
		for i, base := range bases {
			if !base.Target.Create {
				current, err := s.observeReviewedPayloadWithAppends(ctx, base.Target, "BIGINT", appended[i])
				if err != nil || current.table.identity != payloads[i].table.identity || !sameReviewedPayload(payloads[i], current) {
					return protocol.Response{Type: "error"}
				}
				continue
			}
			fresh, err := s.observeDuckDBCreateIdentity(ctx, base, drafts[i])
			if err != nil || fresh != staged[i].NativeTargetID {
				return protocol.Response{Type: "error"}
			}
		}
		return protocol.Response{Type: "query.result"}
	})
	if proven.Type != "query.result" || ctx.Err() != nil || !s.sameFile() {
		return slices.Repeat([]tableedit.Execution{appliedWithoutObservation}, total)
	}
	out := slices.Repeat([]tableedit.Execution{{State: "applied"}}, total)
	end := 0
	for i := range staged {
		end += len(plans[i].SQL)
		out[end-1].Observation = &staged[i]
	}
	return out
}

func (s *Session) finishDuckDBAtomicCreate(ctx context.Context, tx *reviewedTransaction, result tableedit.Execution) []tableedit.Execution {
	settled := s.finishDuckDBStructureTransaction(ctx, tx, result)
	notStarted := tableedit.Execution{State: "notStarted", Message: result.Message}
	out := slices.Repeat([]tableedit.Execution{notStarted}, len(tx.plan))
	for i, step := range tx.Status().Steps {
		if !step.Dispatched {
			continue
		}
		switch {
		case settled.State == "unknown":
			out[i] = settled
		case step.Ack == reviewedAcknowledged:
			out[i] = tableedit.Execution{State: "rolledBack", Message: "DuckDB rolled back the staged statement on the original owner."}
		default:
			out[i] = tableedit.Execution{State: "failed", Message: result.Message}
		}
	}
	return out
}
