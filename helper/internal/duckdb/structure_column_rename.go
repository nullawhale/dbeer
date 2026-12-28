//go:build cgo && darwin && arm64

package duckdb

import (
	"context"

	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

type duckDBColumnRenameOwner struct{ *Session }

func (s *Session) SupportsReviewedColumnRename() bool {
	return s.managedColumnRename && s.SupportsReviewedChanges()
}

func (s duckDBColumnRenameOwner) StructureLoad(ctx context.Context, target tableedit.Target) (tableedit.Baseline, error) {
	if !s.SupportsReviewedColumnRename() {
		return tableedit.Baseline{}, tableedit.ErrUnsupported
	}
	state, err := s.readReviewedPayload(ctx, target, "BIGINT")
	if err != nil {
		return tableedit.Baseline{}, err
	}
	return s.columnRenameBaseline(target, state), nil
}

func (s duckDBColumnRenameOwner) columnRenameBaseline(target tableedit.Target, state reviewedPayloadState) tableedit.Baseline {
	base := s.payloadWidenBaseline(target, state, "BIGINT")
	table := state.table
	lineage := tableedit.Fingerprint([]any{"duckdb-column-rename-lineage-v1", s.managedChangesIdentity,
		s.identity.device, s.identity.inode, table.databaseOID, table.schemaOID, table.tableOID,
		table.target.Catalog, table.target.Schema, table.target.Table, table.target.Key, table.key})
	base.NativeTargetID, base.Scope = lineage, tableedit.Fingerprint([]any{"duckdb-column-rename-v1", lineage})
	base.DuckDBPayloadWiden, base.DuckDBColumnRename = false, true
	base.Limitations = []string{tableedit.DuckDBColumnRenameLimitation}
	return base
}

func duckDBRenameColumnSQL(base tableedit.Baseline, change tableedit.ColumnChange) (string, error) {
	if !base.DuckDBColumnRename || !tableedit.ValidBaseline(base) || change.Name != payloadWidenColumn(base) ||
		!tableedit.ValidDuckDBColumnRenameDraft(tableedit.Draft{Changes: []tableedit.ColumnChange{change}, AuthoringVersion: 2}) {
		return "", tableedit.ErrUnsupported
	}
	for _, column := range base.Columns {
		if foldCatalogIdentifier(column.Name) == foldCatalogIdentifier(*change.RenameTo) {
			return "", tableedit.ErrUnsupported
		}
	}
	qualified := catalogRelation{database: base.DuckDBCatalog}.name(base.Target.Schema, base.Target.Table, true)
	return "ALTER TABLE " + qualified + " RENAME COLUMN " + quoteCatalogIdentifier(change.Name) +
		" TO " + quoteCatalogIdentifier(*change.RenameTo) + ";", nil
}

func (s duckDBColumnRenameOwner) StructureRender(base tableedit.Baseline, draft tableedit.Draft) ([]string, []string, error) {
	prepared, err := s.StructurePrepare(context.Background(), base, draft)
	return prepared.SQL, prepared.Risks, err
}

func (s duckDBColumnRenameOwner) StructurePrepare(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	if !tableedit.ValidDuckDBColumnRenameDraft(draft) {
		return tableedit.Prepared{}, tableedit.ErrUnsupported
	}
	change := draft.Changes[0]
	newName := *change.RenameTo
	change.RenameTo = &newName
	sql, err := duckDBRenameColumnSQL(base, change)
	if err != nil {
		return tableedit.Prepared{}, err
	}
	current, err := s.StructureLoad(ctx, base.Target)
	if err != nil || current.Fingerprint != base.Fingerprint || current.NativeTargetID != base.NativeTargetID || current.Scope != base.Scope {
		return tableedit.Prepared{}, tableedit.ErrStale
	}
	return tableedit.Prepared{SQL: []string{sql}, Risks: []string{tableedit.DuckDBColumnRenameRisk}, Conditions: []tableedit.Condition{{
		Operation: tableedit.Operation{Kind: "renameColumn", Change: &change},
	}}}, nil
}

func (s duckDBColumnRenameOwner) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{s.applyColumnRename(ctx, base, plan, nil)}
}

func (s duckDBColumnRenameOwner) applyColumnRename(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan, loseAck func(reviewedTxCommand) bool) tableedit.Execution {
	refused := tableedit.Execution{State: "notStarted", Message: "The reviewed DuckDB table or original values changed. Load and review again."}
	if !s.SupportsReviewedColumnRename() || plan.Target != base.Target || plan.BaselineID != base.ID ||
		len(plan.SQL) != 1 || len(plan.Conditions) != 1 || plan.Conditions[0].Operation.Kind != "renameColumn" ||
		plan.Conditions[0].Operation.Change == nil || !s.sameFile() {
		return refused
	}
	change := *plan.Conditions[0].Operation.Change
	sql, err := duckDBRenameColumnSQL(base, change)
	if err != nil || sql != plan.SQL[0] {
		return refused
	}
	release, err := s.reserveManagedWriter(ctx)
	if err != nil {
		return refused
	}
	defer release()
	tx := &reviewedTransaction{owner: s.conn, catalog: base.DuckDBCatalog,
		plan:    []reviewedStatement{{sql: sql, kind: db.StatementTypeAlter}},
		receipt: reviewedTxReceipt{State: reviewedTxArmed}, loseAck: loseAck}
	if err := tx.Begin(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	fresh, err := s.observeReviewedPayload(ctx, base.Target, "BIGINT")
	lineage := s.columnRenameBaseline(base.Target, fresh)
	if err != nil || lineage.Fingerprint != base.Fingerprint || lineage.NativeTargetID != base.NativeTargetID || lineage.Scope != base.Scope || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	if err := tx.ApplyNext(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB refused the reviewed column rename."})
	}
	staged, err := s.observeReviewedPayload(ctx, base.Target, "BIGINT")
	if err != nil || !sameRenamedDuckDBPayload(fresh, staged, *change.RenameTo) || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "The renamed column and exact original rows could not be verified."})
	}
	observation := s.columnRenameBaseline(base.Target, staged)
	if !tableedit.ValidBaseline(observation) || observation.NativeTargetID != base.NativeTargetID || observation.Scope != base.Scope {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	if err := tx.Commit(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB could not confirm the column rename."})
	}
	if s.sameFile() {
		current, err := s.readReviewedPayload(ctx, base.Target, "BIGINT")
		if err == nil && current.table.identity == staged.table.identity && sameReviewedPayload(staged, current) && s.sameFile() {
			return tableedit.Execution{State: "applied", Observation: &observation}
		}
	}
	if !s.sameFile() {
		s.Close()
	}
	return tableedit.Execution{State: "applied", Message: "DuckDB confirmed the column rename. Inspect the current table separately."}
}

func sameRenamedDuckDBPayload(before, after reviewedPayloadState, newName string) bool {
	if after.table.key != before.table.key || after.table.target.Value != newName ||
		after.table.columns[1-after.table.key] != newName {
		return false
	}
	after.table.target.Value = before.table.target.Value
	after.table.columns[1-after.table.key] = before.table.target.Value
	return sameReviewedPayload(before, after)
}
