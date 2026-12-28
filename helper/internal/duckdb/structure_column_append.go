//go:build cgo && darwin && arm64

package duckdb

import (
	"context"

	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

type duckDBColumnAppendOwner struct{ *Session }

func (s *Session) SupportsReviewedColumnAppend() bool {
	return s.managedColumnAppend && s.SupportsReviewedChanges()
}

func (s duckDBColumnAppendOwner) StructureLoad(ctx context.Context, target tableedit.Target) (tableedit.Baseline, error) {
	if !s.SupportsReviewedColumnAppend() {
		return tableedit.Baseline{}, tableedit.ErrUnsupported
	}
	return s.loadDuckDBColumnAppend(ctx, target)
}

func (s *Session) loadDuckDBColumnAppend(ctx context.Context, target tableedit.Target) (tableedit.Baseline, error) {
	state, err := s.readReviewedPayload(ctx, target, "BIGINT")
	if err != nil {
		return tableedit.Baseline{}, err
	}
	return s.columnAppendBaseline(target, state, reviewedAppendedColumn{}), nil
}

func (s *Session) columnAppendBaseline(target tableedit.Target, state reviewedPayloadState, appended reviewedAppendedColumn) tableedit.Baseline {
	base := s.payloadWidenBaseline(target, state, "BIGINT")
	lineage := tableedit.Fingerprint([]any{"duckdb-column-append-lineage-v1", base.NativeTargetID})
	base.NativeTargetID, base.Scope = lineage, tableedit.Fingerprint([]any{"duckdb-column-append-v1", lineage})
	base.DuckDBPayloadWiden, base.DuckDBColumnAppend = false, true
	base.Limitations = []string{tableedit.DuckDBColumnAppendLimitation}
	if appended.name != "" {
		base.Columns = append(base.Columns, tableedit.ObservedColumn{Name: appended.name, NativeType: appended.nativeType, Nullable: true})
	}
	return base
}

func duckDBAppendSQL(base tableedit.Baseline, column reviewedAppendedColumn) (string, error) {
	if !base.DuckDBColumnAppend || len(base.Columns) != 2 || !tableedit.ValidBaseline(base) {
		return "", tableedit.ErrUnsupported
	}
	for _, original := range base.Columns {
		if foldCatalogIdentifier(original.Name) == foldCatalogIdentifier(column.name) {
			return "", tableedit.ErrUnsupported
		}
	}
	qualified := catalogRelation{database: base.DuckDBCatalog}.name(base.Target.Schema, base.Target.Table, true)
	return "ALTER TABLE " + qualified + " ADD COLUMN " + quoteCatalogIdentifier(column.name) + " " + column.nativeType + ";", nil
}

func (s duckDBColumnAppendOwner) StructureRender(base tableedit.Baseline, draft tableedit.Draft) ([]string, []string, error) {
	prepared, err := s.StructurePrepare(context.Background(), base, draft)
	return prepared.SQL, prepared.Risks, err
}

func (s duckDBColumnAppendOwner) StructurePrepare(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	prepared, err := prepareDuckDBColumnAppend(base, draft)
	if err != nil {
		return tableedit.Prepared{}, err
	}
	current, err := s.StructureLoad(ctx, base.Target)
	if err != nil || current.Fingerprint != base.Fingerprint || current.NativeTargetID != base.NativeTargetID || current.Scope != base.Scope {
		return tableedit.Prepared{}, tableedit.ErrStale
	}
	return prepared, nil
}

func prepareDuckDBColumnAppend(base tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	if !tableedit.ValidDuckDBColumnAppendDraft(draft) {
		return tableedit.Prepared{}, tableedit.ErrUnsupported
	}
	column := draft.Columns[0]
	sql, err := duckDBAppendSQL(base, reviewedAppendedColumn{column.Name, tableedit.DuckDBScalarNativeType(column.Type)})
	if err != nil {
		return tableedit.Prepared{}, err
	}
	return tableedit.Prepared{SQL: []string{sql}, Risks: []string{tableedit.DuckDBColumnAppendRisk}, Conditions: []tableedit.Condition{{
		Operation: tableedit.Operation{Kind: "add", Column: &column},
	}}}, nil
}

func (s duckDBColumnAppendOwner) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{s.applyColumnAppend(ctx, base, plan, nil)}
}

func (s duckDBColumnAppendOwner) applyColumnAppend(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan, loseAck func(reviewedTxCommand) bool) tableedit.Execution {
	refused := tableedit.Execution{State: "notStarted", Message: "The reviewed DuckDB table or original values changed. Load and review again."}
	if !s.SupportsReviewedColumnAppend() || plan.Target != base.Target || plan.BaselineID != base.ID ||
		len(plan.SQL) != 1 || len(plan.Conditions) != 1 || plan.Conditions[0].Operation.Kind != "add" {
		return refused
	}
	column := plan.Conditions[0].Operation.Column
	if column == nil || !tableedit.ValidDuckDBColumnAppendDraft(tableedit.Draft{Columns: []tableedit.Column{*column}}) {
		return refused
	}
	appended := reviewedAppendedColumn{column.Name, tableedit.DuckDBScalarNativeType(column.Type)}
	sql, err := duckDBAppendSQL(base, appended)
	if err != nil || sql != plan.SQL[0] || !s.sameFile() {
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
	lineage := s.columnAppendBaseline(base.Target, fresh, reviewedAppendedColumn{})
	if err != nil || lineage.Fingerprint != base.Fingerprint || lineage.NativeTargetID != base.NativeTargetID || lineage.Scope != base.Scope || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	if err := tx.ApplyNext(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB refused the reviewed column append."})
	}
	staged, err := s.observeReviewedPayloadWithAppend(ctx, base.Target, "BIGINT", appended)
	if err != nil || !sameReviewedPayload(fresh, staged) || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "The appended column and exact original rows could not be verified."})
	}
	observation := s.columnAppendBaseline(base.Target, staged, appended)
	if !tableedit.ValidBaseline(observation) {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	if err := tx.Commit(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB could not confirm the column append."})
	}
	if s.sameFile() {
		current, err := s.readReviewedPayloadWithAppend(ctx, base.Target, "BIGINT", appended)
		if err == nil && current.table.identity == staged.table.identity && sameReviewedPayload(staged, current) && s.sameFile() {
			return tableedit.Execution{State: "applied", Observation: &observation}
		}
	}
	if !s.sameFile() {
		s.Close()
	}
	return tableedit.Execution{State: "applied", Message: "DuckDB confirmed the column append. Inspect the current table separately."}
}
