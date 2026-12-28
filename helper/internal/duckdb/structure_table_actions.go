//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"reflect"
	"slices"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

type duckDBTableActionsOwner struct{ *Session }

func (s *Session) SupportsReviewedTableActions() bool {
	return ReconstructionAvailable() && s.managedTableActions && s.SupportsReviewedChanges()
}

func (s duckDBTableActionsOwner) baseline(target tableedit.Target, state reviewedReconstructionState) tableedit.Baseline {
	base := duckDBReconstructionOwner{s.Session}.reconstructionBaseline(target, state)
	base.DuckDBReconstruction = false
	base.DuckDBTableActions = true
	base.Limitations = []string{tableedit.DuckDBTableActionsLimit, tableedit.DuckDBTableRowSummary(state.rows)}
	// A rename preserves the original OID, database and schema but changes
	// the catalog name. Keep the name in the fingerprint, outside the scope.
	base.Scope = tableedit.Fingerprint([]any{"duckdb-table-actions-v1", s.managedChangesIdentity, s.identity.device, s.identity.inode, state.table.databaseOID, state.table.schemaOID})
	base.NativeTargetID = tableedit.Fingerprint([]any{base.Scope, state.table.tableOID})
	base.Fingerprint = tableedit.Fingerprint([]any{base.Scope, target, state.table.identity, state.digest})
	return base
}

func (s duckDBTableActionsOwner) StructureLoad(ctx context.Context, target tableedit.Target) (tableedit.Baseline, error) {
	if !s.SupportsReviewedTableActions() || !target.Valid() || target.Schema != "main" || target.Create || target.Reconcile {
		return tableedit.Baseline{}, tableedit.ErrUnsupported
	}
	state, err := duckDBReconstructionOwner{s.Session}.readReconstruction(ctx, target, nil, nil)
	if err != nil {
		return tableedit.Baseline{}, err
	}
	base := s.baseline(target, state)
	if !tableedit.ValidBaseline(base) {
		return tableedit.Baseline{}, tableedit.ErrUnsupported
	}
	return base, nil
}

func duckDBTableActionPlan(base tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	if !tableedit.DuckDBTableActionAllowed(base, draft) {
		return tableedit.Prepared{}, tableedit.ErrUnsupported
	}
	qualified := catalogRelation{database: base.DuckDBCatalog}.name(base.Target.Schema, base.Target.Table, true)
	prepared := tableedit.Prepared{DroppedTarget: draft.DropTable, Risks: []string{base.Limitations[1]}}
	operation := tableedit.Operation{Kind: "dropTable"}
	if draft.DropTable {
		prepared.SQL = []string{"DROP TABLE " + qualified + " RESTRICT;"}
		prepared.Risks = append(prepared.Risks, tableedit.DuckDBTableDropRisk)
		if len(base.Indexes) > 0 {
			prepared.Risks = append(prepared.Risks, tableedit.DuckDBTableDropIndexesRisk)
		}
	} else {
		name := *draft.RenameTable
		target := base.Target
		target.Table = name
		prepared.ResultTarget = &target
		operation = tableedit.Operation{Kind: "renameTable", Name: &name}
		prepared.SQL = []string{"ALTER TABLE " + qualified + " RENAME TO " + quoteCatalogIdentifier(name) + ";"}
		prepared.Risks = append(prepared.Risks, tableedit.DuckDBTableRenameRisk)
	}
	prepared.Conditions = []tableedit.Condition{{Operation: operation, NativeTargetID: base.NativeTargetID}}
	return prepared, nil
}

func (s duckDBTableActionsOwner) StructureRender(base tableedit.Baseline, draft tableedit.Draft) ([]string, []string, error) {
	prepared, err := s.StructurePrepare(context.Background(), base, draft)
	return prepared.SQL, prepared.Risks, err
}

func (s duckDBTableActionsOwner) nameFree(ctx context.Context, name string) bool {
	// Include system views and temporary objects, which the ordinary catalog
	// browser intentionally omits.
	_, rows, err := s.catalogQuery(ctx, `SELECT 1::BIGINT FROM (
		SELECT table_name AS name FROM system.main.duckdb_tables() WHERE schema_name='main'
		UNION ALL SELECT view_name FROM system.main.duckdb_views() WHERE schema_name='main'
	) targets WHERE system.main.translate(name,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz')=? LIMIT 1`, foldCatalogIdentifier(name))
	return err == nil && len(rows) == 0
}

func (s duckDBTableActionsOwner) StructurePrepare(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	prepared, err := duckDBTableActionPlan(base, draft)
	if err != nil {
		return tableedit.Prepared{}, err
	}
	current, err := s.StructureLoad(ctx, base.Target)
	current.ID = base.ID
	if err != nil || !reflect.DeepEqual(current, base) || prepared.ResultTarget != nil && !s.nameFree(ctx, prepared.ResultTarget.Table) || !s.sameFile() {
		return tableedit.Prepared{}, tableedit.ErrStale
	}
	return prepared, nil
}

func (s duckDBTableActionsOwner) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{s.applyTableAction(ctx, base, plan, nil)}
}

func (s duckDBTableActionsOwner) removed(ctx context.Context, before reviewedReconstructionState) bool {
	table := before.table
	_, rows, err := s.catalogQuery(ctx, visibleCatalogSchemas+`, target AS (
		SELECT database_oid, system.main.current_database() AS database_name, ?::VARCHAR AS name FROM visible_schemas
		WHERE database_oid=? AND oid=? AND schema_name='main'
	) SELECT 1::BIGINT FROM target t WHERE t.database_name=?
	AND NOT EXISTS(SELECT 1 FROM system.main.duckdb_tables() WHERE database_oid=t.database_oid AND table_oid=?)
	AND NOT EXISTS(SELECT 1 FROM system.main.duckdb_indexes() WHERE database_oid=t.database_oid AND table_oid=?)
	AND NOT EXISTS(SELECT 1 FROM system.main.duckdb_constraints() WHERE database_oid=t.database_oid AND table_oid=?)`+reviewedReconstructionDependencies,
		table.target.Table, table.databaseOID, table.schemaOID, table.target.Catalog, table.tableOID, table.tableOID, table.tableOID)
	if err != nil || len(rows) != 1 {
		return false
	}
	for _, index := range before.indexes {
		if free, err := s.duckDBARTIndexNameFree(ctx, table.target.Schema, index.Name); err != nil || !free {
			return false
		}
	}
	return true
}

// Both the in-transaction check and the independent post-COMMIT observation
// require the original name to be vacant. A new object at either name must
// never inherit the receipt of the operation on the original object.
func (s duckDBTableActionsOwner) result(ctx context.Context, base tableedit.Baseline, before reviewedReconstructionState, target *tableedit.Target) (*tableedit.Baseline, bool) {
	if !s.sameFile() || !s.nameFree(ctx, base.Target.Table) {
		return nil, false
	}
	if target == nil {
		return nil, s.removed(ctx, before)
	}
	after, err := duckDBReconstructionOwner{s.Session}.observeReconstruction(ctx, target.Schema, target.Table, nil, nil)
	if err != nil || before.rows != after.rows || before.digest != after.digest {
		return nil, false
	}
	fresh := s.baseline(*target, after)
	return &fresh, tableedit.DuckDBTableRenameObserved(base, fresh, *target)
}

func (s duckDBTableActionsOwner) applyTableAction(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan, loseAck func(reviewedTxCommand) bool) tableedit.Execution {
	refused := tableedit.Execution{State: "notStarted", Message: "The reviewed DuckDB file, table, dependencies or destination changed. Load and review again."}
	failed := tableedit.Execution{State: "failed", Message: "DuckDB could not verify the reviewed table change."}
	if !s.SupportsReviewedTableActions() || !plan.Destructive || plan.Target != base.Target || plan.BaselineID != base.ID ||
		!s.sameFile() || len(plan.Conditions) != 1 || plan.Reconstruction != nil {
		return refused
	}
	draft := tableedit.Draft{DropTable: plan.DroppedTarget, RenameTable: plan.Conditions[0].Operation.Name, AllowDestructive: true, AuthoringVersion: 2}
	kind := db.StatementTypeAlter
	if draft.DropTable {
		draft.AuthoringVersion = 4
		kind = db.StatementTypeDrop
	}
	prepared, err := duckDBTableActionPlan(base, draft)
	if err != nil || !slices.Equal(prepared.SQL, plan.SQL) || !slices.Equal(prepared.Risks, plan.Risks) || !reflect.DeepEqual(prepared.ResultTarget, plan.ResultTarget) ||
		!reflect.DeepEqual(prepared.Conditions, plan.Conditions) {
		return refused
	}
	release, err := s.reserveManagedWriter(ctx)
	if err != nil {
		return refused
	}
	defer release()
	tx := &reviewedTransaction{owner: s.conn, catalog: base.DuckDBCatalog, plan: []reviewedStatement{{sql: prepared.SQL[0], kind: kind}},
		receipt: reviewedTxReceipt{State: reviewedTxArmed}, loseAck: loseAck}
	if tx.Begin(ctx) != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	before, err := duckDBReconstructionOwner{s.Session}.observeReconstruction(ctx, base.Target.Schema, base.Target.Table, nil, nil)
	if err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	current := s.baseline(base.Target, before)
	current.ID = base.ID
	if !reflect.DeepEqual(base, current) || prepared.ResultTarget != nil && !s.nameFree(ctx, prepared.ResultTarget.Table) || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	if tx.ApplyNext(ctx) != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, failed)
	}
	staged, ok := s.result(ctx, base, before, prepared.ResultTarget)
	if !ok || !s.sameFile() || tx.Commit(ctx) != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, failed)
	}
	reply := s.withReadOnlyTransaction(ctx, protocol.Command{}, func() protocol.Response {
		observed, valid := s.result(ctx, base, before, prepared.ResultTarget)
		if !valid || !reflect.DeepEqual(observed, staged) {
			return protocol.Response{Type: "error"}
		}
		return protocol.Response{Type: "query.result"}
	})
	if reply.Type == "query.result" && s.sameFile() {
		return tableedit.Execution{State: "applied", Observation: staged}
	}
	if s.conn.Ptr != nil && !s.sameFile() {
		s.Close()
	}
	return tableedit.Execution{State: "applied", Message: "DuckDB confirmed the change. Inspect the current table names separately."}
}
