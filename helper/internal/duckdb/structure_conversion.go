//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"slices"
	"strconv"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

const reviewedPlainPayloadFilters = `
	  AND NOT EXISTS (SELECT 1 FROM target_constraints k
	                  WHERE k.constraint_type <> 'PRIMARY KEY' AND NOT
	                    (k.constraint_type = 'NOT NULL' AND system.main.len(k.constraint_column_indexes) = 1
	                     AND system.main.array_extract(k.constraint_column_indexes, 1) = p.ordinal))
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_indexes() i
	                  WHERE i.database_oid = t.database_oid AND i.schema_oid = t.schema_oid AND i.table_oid = t.oid)` + reviewedNoTableAnnotationsOrFileDependencies

const reviewedNoTableAnnotationsOrFileDependencies = `
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_tables() p
	                  WHERE p.database_oid = t.database_oid AND p.schema_oid = t.schema_oid AND p.table_oid = t.oid
	                    AND (p.comment IS NOT NULL OR COALESCE(system.main.cardinality(p.tags), 0) <> 0))
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_columns() x
	                  WHERE x.database_oid = t.database_oid AND x.schema_oid = t.schema_oid AND x.table_oid = t.oid
	                    AND x.comment IS NOT NULL)` + reviewedNoFileDDLDependencies

const reviewedNoFileDDLDependencies = reviewedNoExternalDDL + reviewedNoFileViews

const reviewedNoFileViews = `
      AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_views() v
                      WHERE v.database_oid = t.database_oid AND NOT v.internal)`

const reviewedNoExternalDDL = `
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_types() y
	                  WHERE y.database_oid = t.database_oid AND NOT y.internal)
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_triggers() g
	                  WHERE g.database_oid = t.database_oid)
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_functions() f
	                  WHERE f.database_name = t.database_name AND NOT f.internal
	                     AND f.function_type IN ('macro','table_macro'))`

const reviewedPayloadConversionShape = reviewedBigintTableColumns + reviewedPlainPayloadFilters + reviewedBigintNoForeignReferences

const reviewedPayloadAppendShape = reviewedBigintTableColumns + reviewedPlainPayloadFilters + reviewedBigintNoForeignReferencesFilter + ` ORDER BY c.column_index LIMIT `

const reviewedPayloadRows = 1000
const widenedDuckDBPayloadType = "DECIMAL(38,0)"

type reviewedPayloadRow struct {
	Key   int64
	Value string
	Null  bool
}

type reviewedPayloadConversion struct {
	target tableedit.Target
	digest string
	sql    string
}

type reviewedPayloadState struct {
	table reviewedChangeTable
	rows  []reviewedPayloadRow
}

func (state reviewedPayloadState) digest() string {
	return tableedit.Fingerprint([]any{state.table.identity, state.rows})
}

func (s *Session) observeReviewedPayload(ctx context.Context, target tableedit.Target, nativeType string) (reviewedPayloadState, error) {
	return s.observeReviewedPayloadWithAppend(ctx, target, nativeType, reviewedAppendedColumn{})
}

func (s *Session) observeReviewedPayloadWithAppend(ctx context.Context, target tableedit.Target, nativeType string, appended reviewedAppendedColumn) (reviewedPayloadState, error) {
	var columns []reviewedAppendedColumn
	if appended.name != "" {
		columns = []reviewedAppendedColumn{appended}
	}
	return s.observeReviewedPayloadWithAppends(ctx, target, nativeType, columns)
}

func (s *Session) observeReviewedPayloadWithAppends(ctx context.Context, target tableedit.Target, nativeType string, appended []reviewedAppendedColumn) (reviewedPayloadState, error) {
	var state reviewedPayloadState
	if !s.sameFile() || !target.Valid() || target.Create || target.Reconcile || target.Schema != "main" || len(appended) > tableedit.DuckDBAtomicMaxStatements {
		return state, tableedit.ErrUnsupported
	}
	shape := reviewedPayloadConversionShape
	if len(appended) > 0 {
		shape = reviewedPayloadAppendShape + strconv.Itoa(3+len(appended))
	}
	proof, err := s.reviewedPayloadTableWithAppends(ctx, target.Schema, target.Table, shape, nativeType, true, appended)
	if err != nil {
		return state, err
	}
	qualified := catalogRelation{database: proof.target.Catalog}.name(target.Schema, target.Table, true)
	key, value := quoteCatalogIdentifier(proof.target.Key), quoteCatalogIdentifier(proof.target.Value)
	projection := key + ",CAST(" + value + " AS VARCHAR)"
	for _, column := range appended {
		projection += "," + quoteCatalogIdentifier(column.name)
	}
	_, rows, err := s.catalogQuery(ctx, "SELECT "+projection+" FROM "+qualified+" ORDER BY "+key+" LIMIT 1001")
	if err != nil {
		return state, err
	}
	if len(rows) > reviewedPayloadRows {
		return state, tableedit.ErrUnsupported
	}
	state.table, state.rows = proof, make([]reviewedPayloadRow, 0, len(rows))
	for _, row := range rows {
		if len(row) != 2+len(appended) || slices.ContainsFunc(row[2:], func(v any) bool { return v != nil }) {
			return reviewedPayloadState{}, tableedit.ErrUnsupported
		}
		primary, keyValid := row[0].(int64)
		text, textValid := row[1].(string)
		if !keyValid || row[1] != nil && !textValid {
			return reviewedPayloadState{}, tableedit.ErrUnsupported
		}
		state.rows = append(state.rows, reviewedPayloadRow{Key: primary, Value: text, Null: row[1] == nil})
	}
	return state, nil
}

func (s *Session) readReviewedPayload(ctx context.Context, target tableedit.Target, nativeType string) (reviewedPayloadState, error) {
	return s.readReviewedPayloadWithAppend(ctx, target, nativeType, reviewedAppendedColumn{})
}

func (s *Session) readReviewedPayloadWithAppend(ctx context.Context, target tableedit.Target, nativeType string, appended reviewedAppendedColumn) (reviewedPayloadState, error) {
	var state reviewedPayloadState
	var err error
	result := s.withReadOnlyTransaction(ctx, protocol.Command{}, func() protocol.Response {
		state, err = s.observeReviewedPayloadWithAppend(ctx, target, nativeType, appended)
		if err != nil {
			return protocol.Response{Type: "error"}
		}
		return protocol.Response{Type: "query.result"}
	})
	if err != nil {
		return reviewedPayloadState{}, err
	}
	if result.Type != "query.result" || !s.sameFile() {
		return reviewedPayloadState{}, tableedit.ErrStale
	}
	return state, nil
}

func reviewedPayloadConversionSQL(target tableedit.Target, catalog, payload string) string {
	table := catalogRelation{database: catalog}.name(target.Schema, target.Table, true)
	column := quoteCatalogIdentifier(payload)
	return "ALTER TABLE " + table + " ALTER COLUMN " + column + " TYPE " + widenedDuckDBPayloadType +
		" USING CAST(" + column + " AS " + widenedDuckDBPayloadType + ");"
}

func reviewedPayloadPlan(target tableedit.Target, state reviewedPayloadState) reviewedPayloadConversion {
	return reviewedPayloadConversion{target: target, digest: state.digest(),
		sql: reviewedPayloadConversionSQL(target, state.table.target.Catalog, state.table.target.Value)}
}

func sameReviewedPayload(before, after reviewedPayloadState) bool {
	left, right := before.table, after.table
	return left.target == right.target && left.columns == right.columns && left.key == right.key &&
		left.databaseOID == right.databaseOID && left.schemaOID == right.schemaOID && left.tableOID == right.tableOID &&
		slices.Equal(before.rows, after.rows)
}

func (s *Session) applyReviewedPayloadConversion(ctx context.Context, plan reviewedPayloadConversion, loseAck func(reviewedTxCommand) bool) tableedit.Execution {
	refused := tableedit.Execution{State: "notStarted", Message: "The reviewed DuckDB table or original values changed. Read the table and review the conversion again."}
	before, err := s.readReviewedPayload(ctx, plan.target, "BIGINT")
	if err != nil {
		return refused
	}
	if checked := reviewedPayloadPlan(plan.target, before); checked != plan {
		return refused
	}
	release, err := s.reserveManagedWriter(ctx)
	if err != nil {
		return refused
	}
	defer release()
	tx := &reviewedTransaction{owner: s.conn, catalog: before.table.target.Catalog,
		plan:    []reviewedStatement{{sql: plan.sql, kind: db.StatementTypeAlter}},
		receipt: reviewedTxReceipt{State: reviewedTxArmed}, loseAck: loseAck}
	if err := tx.Begin(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	fresh, err := s.observeReviewedPayload(ctx, plan.target, "BIGINT")
	if err != nil || fresh.digest() != plan.digest || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	if err := tx.ApplyNext(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB refused the reviewed column conversion."})
	}
	staged, err := s.observeReviewedPayload(ctx, plan.target, widenedDuckDBPayloadType)
	if err != nil || !sameReviewedPayload(fresh, staged) || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "The new type and original exact rows could not be verified."})
	}
	if err := tx.Commit(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB could not confirm the column conversion."})
	}
	if !s.sameFile() {
		s.Close()
		return tableedit.Execution{State: "applied", Message: "DuckDB confirmed the conversion on the original file. The selected path changed."}
	}
	current, err := s.readReviewedPayload(ctx, plan.target, widenedDuckDBPayloadType)
	if !s.sameFile() {
		s.Close()
		return tableedit.Execution{State: "applied", Message: "DuckDB confirmed the conversion on the original file. The selected path changed."}
	}
	if err != nil || current.table.identity != staged.table.identity || !sameReviewedPayload(staged, current) {
		return tableedit.Execution{State: "applied", Message: "DuckDB confirmed the conversion. Read the current table again before relying on its new shape."}
	}
	result := tableedit.Execution{State: "applied"}
	if s.SupportsReviewedPayloadWiden() {
		observed := s.payloadWidenBaseline(plan.target, current, widenedDuckDBPayloadType)
		result.Observation = &observed
	}
	return result
}
