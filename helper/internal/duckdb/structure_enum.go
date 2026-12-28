//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"reflect"
	"slices"
	"strings"

	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

type duckDBEnumOwner struct{ *Session }

func (s *Session) SupportsReviewedEnumCreate() bool {
	return ReconstructionAvailable() && s.managedEnumCreate && s.SupportsReviewedChanges()
}

func (s duckDBEnumOwner) StructureLoad(ctx context.Context, target tableedit.Target) (tableedit.Baseline, error) {
	if !s.SupportsReviewedEnumCreate() {
		return tableedit.Baseline{}, tableedit.ErrUnsupported
	}
	base, err := s.loadDuckDBCreateTarget(ctx, target)
	if err != nil {
		return tableedit.Baseline{}, err
	}
	base.Limitations = []string{tableedit.DuckDBEnumLimit}
	return base, nil
}

// DuckDB stores an anonymous dictionary on each column, even when the
// reviewed statement explicitly referenced a named type. Check both sets of
// facts independently. A later observation cannot establish that association.
func (s duckDBEnumOwner) enumMatches(ctx context.Context, enum tableedit.DuckDBEnum, created bool) bool {
	if !enum.Valid() || !s.SupportsReviewedEnumCreate() {
		return false
	}
	_, rows, err := s.catalogQuery(ctx, `SELECT t.type_name,t.comment,system.main.len(t.labels)::BIGINT,item.ord::BIGINT,item.label,
        NOT t.internal AND t.logical_type='ENUM' AND system.main.cardinality(t.tags)=0
        FROM system.main.duckdb_types() t
        LEFT JOIN LATERAL system.main.unnest(t.labels) WITH ORDINALITY AS item(label,ord) ON true
        WHERE t.database_name=system.main.current_database() AND t.schema_name='main'
        AND system.main.translate(t.type_name,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz')=?
        ORDER BY item.ord LIMIT 33`, enum.Name)
	if err != nil || !s.sameFile() {
		return false
	}
	if !created {
		return len(rows) == 0
	}
	if len(rows) != len(enum.Labels) {
		return false
	}
	for i, row := range rows {
		if len(row) != 6 || row[0] != enum.Name || row[1] != nil || row[2] != int64(len(enum.Labels)) || row[3] != int64(i+1) || row[4] != enum.Labels[i] || row[5] != true {
			return false
		}
	}
	return true
}

func matchesEnumColumn(c sc.Column, enum tableedit.DuckDBEnum) bool {
	return c.Ref.Name == enum.Column && c.Type.State == "known" && c.Type.Value != nil && c.Type.Value.Ref.Name == "ENUM" &&
		slices.Equal(c.Type.Value.Labels.Items, enum.Labels) && c.Nullable.Value != nil && *c.Nullable.Value &&
		c.Comment.State == "known" && c.Comment.Value == nil && c.Default.Value != nil && c.Default.Value.Kind == "none" &&
		c.Generated.Value != nil && c.Generated.Value.Kind == "none"
}

func enumCreateStatements(base tableedit.Baseline, draft tableedit.Draft) ([]string, error) {
	if !slices.Equal(base.Limitations, []string{tableedit.DuckDBEnumLimit}) || !tableedit.ValidDuckDBEnumCreate(draft, base.Target) {
		return nil, tableedit.ErrUnsupported
	}
	enum := draft.DuckDBEnum
	name := catalogRelation{database: base.DuckDBCatalog}.name("main", enum.Name, true)
	create := "CREATE TYPE " + name + " AS " + logicalEnumSQL(enum.Labels) + ";"
	table, err := duckDBCreateTableSQL(base, draft.WithoutDuckDBEnum(), nil, enum)
	if err != nil {
		return nil, err
	}
	return []string{create, table}, nil
}

func (s duckDBEnumOwner) StructureRender(base tableedit.Baseline, draft tableedit.Draft) ([]string, []string, error) {
	prepared, err := s.StructurePrepare(context.Background(), base, draft)
	return prepared.SQL, prepared.Risks, err
}

func (s duckDBEnumOwner) StructurePrepare(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	var empty tableedit.Prepared
	if !s.SupportsReviewedEnumCreate() || !s.sameFile() {
		return empty, tableedit.ErrUnsupported
	}
	statements, err := enumCreateStatements(base, draft)
	if err != nil {
		return empty, err
	}
	enum := *draft.DuckDBEnum
	enum.Labels = slices.Clone(enum.Labels)
	if !s.enumMatches(ctx, enum, false) {
		return empty, tableedit.ErrStale
	}
	proof, err := s.duckDBCreateEvidence(ctx, base, draft.WithoutDuckDBEnum(), nil)
	if err != nil {
		return empty, err
	}
	return tableedit.Prepared{SQL: []string{strings.Join(statements, "\n")}, Risks: []string{tableedit.DuckDBEnumRisk},
		Conditions: []tableedit.Condition{{Operation: tableedit.Operation{Kind: "create"}, Columns: slices.Clone(draft.Columns),
			DuckDBCreate: proof, DuckDBEnum: &enum}}}, nil
}

func (s duckDBEnumOwner) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{s.applyEnum(ctx, base, plan, nil)}
}

func (s duckDBEnumOwner) applyEnum(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan, loseAck func(reviewedTxCommand) bool) tableedit.Execution {
	refused := tableedit.Execution{State: "notStarted", Message: "The selected file, type or table changed. Preview the pair again."}
	if !s.SupportsReviewedEnumCreate() || !s.sameFile() || plan.Target != base.Target || plan.BaselineID != base.ID || len(plan.Conditions) != 1 || len(plan.SQL) != 1 ||
		!slices.Equal(plan.Risks, []string{tableedit.DuckDBEnumRisk}) {
		return refused
	}
	draft, ok := tableedit.DuckDBEnumIntent(plan.Conditions[0])
	if !ok {
		return refused
	}
	statements, err := enumCreateStatements(base, draft)
	if err != nil || strings.Join(statements, "\n") != plan.SQL[0] {
		return refused
	}
	return s.applyDuckDBCreatePair(ctx, s, base, draft, plan, statements, refused, loseAck)
}

func (s duckDBEnumOwner) observePair(ctx context.Context, fresh tableedit.Baseline, draft tableedit.Draft) (tableedit.Baseline, bool) {
	var empty tableedit.Baseline
	// Bind both catalog objects to the same current file and main schema,
	// then verify all columns, keys and labels before committing either.
	_, rows, err := s.catalogQuery(ctx, `SELECT t.database_name,t.database_oid,t.schema_oid,t.table_oid,y.type_oid,
        system.main.current_setting('default_collation')='',
        NOT EXISTS (SELECT 1 FROM system.main.duckdb_types() WHERE database_name=system.main.current_database() AND NOT internal AND logical_type<>'ENUM')
        FROM system.main.duckdb_tables() t JOIN system.main.duckdb_types() y ON t.database_oid=y.database_oid AND t.schema_oid=y.schema_oid
        WHERE t.database_name=system.main.current_database() AND t.schema_name='main' AND NOT t.temporary AND NOT t.internal
        AND t.table_name=? AND y.type_name=? LIMIT 2`, fresh.Target.Table, draft.DuckDBEnum.Name)
	if err != nil || len(rows) != 1 || len(rows[0]) != 7 || rows[0][0] != fresh.DuckDBCatalog || rows[0][3] == nil || rows[0][4] == nil || rows[0][5] != true || rows[0][6] != true {
		return empty, false
	}
	database, dbOK := rows[0][1].(int64)
	schema, schemaOK := rows[0][2].(int64)
	if !dbOK || !schemaOK || s.duckDBCreateScope(fresh.DuckDBCatalog, database, schema) != fresh.Scope {
		return empty, false
	}
	object, err := s.inspectDuckDBTable(ctx, fresh.Target.Table, true, false, nil, draft.DuckDBEnum)
	columns := tableedit.DuckDBEnumColumns(draft)
	if err != nil || object.State != "table" || object.Definition == nil || !reflect.DeepEqual(object.Definition.Columns, columns) ||
		!reflect.DeepEqual(object.Definition.Keys, tableedit.DuckDBCreateKeys(draft)) || !reflect.DeepEqual(object.Definition.DuckDBEnum, draft.DuckDBEnum) {
		return empty, false
	}
	qualified := catalogRelation{database: fresh.DuckDBCatalog}.name("main", fresh.Target.Table, true)
	_, rowsPresent, err := s.catalogQuery(ctx, "SELECT 1::BIGINT FROM "+qualified+" LIMIT 1")
	if err != nil || len(rowsPresent) != 0 {
		return empty, false
	}
	identity := tableedit.Fingerprint([]any{"duckdb-enum-create-v1", fresh.Scope, rows, object})
	observation := duckDBCreatedObservation(fresh, draft, identity)
	observation.Columns = columns
	observation.DuckDBEnum = object.Definition.DuckDBEnum
	observation.Limitations = []string{tableedit.DuckDBEnumRisk}
	return observation, true
}
