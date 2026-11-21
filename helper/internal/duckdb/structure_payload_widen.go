//go:build cgo && darwin && arm64

package duckdb

import (
	"context"

	"dbeer/helper/internal/tableedit"
)

const duckDBPayloadWidenLimitation = "Widen one nullable BIGINT payload to DECIMAL(38,0) on a plain two-column table."
const duckDBPayloadWidenRisk = "This rewrites the payload storage. BIGINT-only Grid editing becomes unavailable for the converted table."

type duckDBPayloadWidenOwner struct{ *Session }

func (s *Session) SupportsReviewedPayloadWiden() bool {
	return s.managedPayloadWiden && s.SupportsReviewedChanges()
}

func (s duckDBPayloadWidenOwner) StructureLoad(ctx context.Context, target tableedit.Target) (tableedit.Baseline, error) {
	if !s.SupportsReviewedPayloadWiden() {
		return tableedit.Baseline{}, tableedit.ErrUnsupported
	}
	state, err := s.readReviewedPayload(ctx, target, "BIGINT")
	if err != nil {
		return tableedit.Baseline{}, err
	}
	return s.payloadWidenBaseline(target, state, "BIGINT"), nil
}

func (s duckDBPayloadWidenOwner) StructureRender(base tableedit.Baseline, draft tableedit.Draft) ([]string, []string, error) {
	prepared, err := s.StructurePrepare(context.Background(), base, draft)
	return prepared.SQL, prepared.Risks, err
}

func (s duckDBPayloadWidenOwner) StructurePrepare(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	if !tableedit.ValidDuckDBPayloadWidenDraft(draft) {
		return tableedit.Prepared{}, tableedit.ErrUnsupported
	}
	plan, err := s.payloadWidenPlan(base)
	if err != nil {
		return tableedit.Prepared{}, err
	}
	if draft.Changes[0].Name != payloadWidenColumn(base) {
		return tableedit.Prepared{}, tableedit.ErrUnsupported
	}
	state, err := s.readReviewedPayload(ctx, base.Target, "BIGINT")
	if err != nil {
		return tableedit.Prepared{}, tableedit.ErrStale
	}
	current := s.payloadWidenBaseline(base.Target, state, "BIGINT")
	if current.Fingerprint != base.Fingerprint || current.NativeTargetID != base.NativeTargetID || current.Scope != base.Scope {
		return tableedit.Prepared{}, tableedit.ErrStale
	}
	return tableedit.Prepared{SQL: []string{plan.sql}, Risks: []string{duckDBPayloadWidenRisk}}, nil
}

func (s duckDBPayloadWidenOwner) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{s.applyDuckDBPayloadWiden(ctx, base, plan, nil)}
}

func (s *Session) payloadWidenBaseline(target tableedit.Target, state reviewedPayloadState, nativeType string) tableedit.Baseline {
	table := state.table
	lineage := tableedit.Fingerprint([]any{"duckdb-payload-widen-lineage-v1", s.managedChangesIdentity,
		s.identity.device, s.identity.inode, table.databaseOID, table.schemaOID, table.tableOID, table.target, table.columns})
	columns := make([]tableedit.ObservedColumn, len(table.columns))
	for i, name := range table.columns {
		columns[i] = tableedit.ObservedColumn{Name: name, NativeType: "BIGINT"}
		if name == table.target.Value {
			columns[i].NativeType, columns[i].Nullable = nativeType, true
		}
	}
	return tableedit.Baseline{Engine: "duckdb", Target: target, NativeTargetID: lineage,
		Scope: tableedit.Fingerprint([]any{"duckdb-payload-widen-v1", lineage}), Fingerprint: state.digest(),
		DuckDBCatalog: table.target.Catalog, DuckDBPayloadWiden: true, Columns: columns,
		Keys:    []tableedit.Key{{Name: "PRIMARY", Kind: "primary", Columns: []string{table.target.Key}}},
		Indexes: []tableedit.Index{}, Limitations: []string{duckDBPayloadWidenLimitation}}
}

func payloadWidenColumn(base tableedit.Baseline) string {
	for _, column := range base.Columns {
		if column.Nullable && column.NativeType == "BIGINT" {
			return column.Name
		}
	}
	return ""
}

func (s *Session) payloadWidenPlan(base tableedit.Baseline) (reviewedPayloadConversion, error) {
	column := payloadWidenColumn(base)
	if !s.SupportsReviewedPayloadWiden() || !base.DuckDBPayloadWiden || !tableedit.ValidBaseline(base) || column == "" {
		return reviewedPayloadConversion{}, tableedit.ErrUnsupported
	}
	return reviewedPayloadConversion{target: base.Target, digest: base.Fingerprint,
		sql: reviewedPayloadConversionSQL(base.Target, base.DuckDBCatalog, column)}, nil
}

func (s *Session) applyDuckDBPayloadWiden(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan, loseAck func(reviewedTxCommand) bool) tableedit.Execution {
	refused := tableedit.Execution{State: "notStarted", Message: "The reviewed DuckDB table or original values changed. Load and review again."}
	if plan.Target != base.Target || plan.BaselineID != base.ID || len(plan.SQL) != 1 {
		return refused
	}
	checked, err := s.payloadWidenPlan(base)
	if err != nil || checked.sql != plan.SQL[0] {
		return refused
	}
	return s.applyReviewedPayloadConversion(ctx, checked, loseAck)
}
