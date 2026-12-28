//go:build cgo && darwin && arm64

package duckdb

import (
	"cmp"
	"context"
	"reflect"
	"slices"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

const duckDBARTIndexLimitation = "Create one nonunique ART index on the non-key BIGINT column. The original table and up to 1,000 rows are checked before and after creation."
const duckDBARTIndexUniqueAvailable = "Create one ART index on the non-key BIGINT column. All values are distinct, so you can choose UNIQUE. The original table and up to 1,000 rows are checked before and after creation."
const duckDBARTIndexUniqueRisk = "The UNIQUE ART index will reject future duplicate values in the non-key BIGINT column."
const duckDBARTIndexDropLimitation = "Remove one nonunique ART index from the non-key BIGINT column. The original table and up to 1,000 rows are checked before and after removal."
const duckDBARTIndexUniqueDropLimitation = "Removing this UNIQUE ART index allows duplicate values in the non-key BIGINT column. The original table and up to 1,000 rows are checked before and after removal."

const reviewedARTIndexShape = reviewedBigintTableColumns + `
	  AND NOT EXISTS (SELECT 1 FROM target_constraints k
	                  WHERE k.constraint_type <> 'PRIMARY KEY' AND NOT
	                   (k.constraint_type = 'NOT NULL' AND system.main.len(k.constraint_column_indexes) = 1))` + reviewedBigintNoForeignReferences

type duckDBARTIndexOwner struct{ *Session }

func (s *Session) SupportsReviewedARTIndexCreate() bool {
	return s.managedARTIndexPurpose == protocol.DuckDBARTIndexPurpose && s.SupportsReviewedChanges()
}

func (s *Session) SupportsReviewedARTIndexDrop() bool {
	return s.managedARTIndexPurpose == protocol.DuckDBARTIndexDropPurpose && s.SupportsReviewedChanges()
}

func (s *Session) supportsARTIndexBaseline(base tableedit.Baseline) bool {
	return base.DuckDBARTIndexCreate && s.SupportsReviewedARTIndexCreate() ||
		base.DuckDBARTIndexDrop && s.SupportsReviewedARTIndexDrop()
}

func (s duckDBARTIndexOwner) StructureLoad(ctx context.Context, target tableedit.Target) (tableedit.Baseline, error) {
	state, err := s.readDuckDBARTIndexObservation(ctx, target)
	if err != nil {
		return tableedit.Baseline{}, err
	}
	drop := s.SupportsReviewedARTIndexDrop()
	if !state.eligible(drop) {
		return tableedit.Baseline{}, tableedit.ErrUnsupported
	}
	return state.baseline(target, drop), nil
}

func (s duckDBARTIndexOwner) StructureRender(base tableedit.Baseline, draft tableedit.Draft) ([]string, []string, error) {
	prepared, err := s.StructurePrepare(context.Background(), base, draft)
	return prepared.SQL, prepared.Risks, err
}

func (s duckDBARTIndexOwner) StructurePrepare(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	return s.prepareDuckDBARTIndex(ctx, base, draft)
}

func (s duckDBARTIndexOwner) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{s.applyDuckDBARTIndex(ctx, base, plan, nil)}
}

type duckDBARTIndexState struct {
	table reviewedChangeTable
	rows  [][2]int64
	index *duckDBNativeARTIndex
	typed *duckDBTypedARTState
}

type duckDBNativeARTIndex struct {
	name        string
	oid         int64
	unique      bool
	expressions string
	sql         string
}

func (state duckDBARTIndexState) distinctValues() bool {
	seen := make(map[int64]bool, len(state.rows))
	for _, row := range state.rows {
		value := row[1-state.table.key]
		if seen[value] {
			return false
		}
		seen[value] = true
	}
	return true
}

func (s *Session) readDuckDBARTIndexObservation(ctx context.Context, target tableedit.Target) (duckDBARTIndexState, error) {
	return s.readDuckDBARTIndexChecked(ctx, target, nil)
}

func (s *Session) readDuckDBARTIndexChecked(ctx context.Context, target tableedit.Target, check func(duckDBARTIndexState) bool) (duckDBARTIndexState, error) {
	var state duckDBARTIndexState
	var err error
	reply := s.withReadOnlyTransaction(ctx, protocol.Command{}, func() protocol.Response {
		state, err = s.observeDuckDBARTIndex(ctx, target)
		if err != nil || check != nil && !check(state) {
			return protocol.Response{Type: "error"}
		}
		return protocol.Response{Type: "query.result"}
	})
	if err != nil {
		return duckDBARTIndexState{}, err
	}
	if reply.Type != "query.result" || !s.sameFile() {
		return duckDBARTIndexState{}, tableedit.ErrStale
	}
	return state, nil
}

func (s *Session) observeDuckDBARTIndex(ctx context.Context, target tableedit.Target) (duckDBARTIndexState, error) {
	var empty duckDBARTIndexState
	if (!s.SupportsReviewedARTIndexCreate() && !s.SupportsReviewedARTIndexDrop()) || !s.sameFile() || !target.Valid() || target.Schema != "main" ||
		target.Create || target.Reconcile || !duckDBSimpleARTIdentifier(target.Table) {
		return empty, tableedit.ErrUnsupported
	}
	table, err := s.reviewedBigintTable(ctx, target.Schema, target.Table, reviewedARTIndexShape, false)
	if err == errReviewedChangeShape {
		return s.observeTypedART(ctx, target)
	}
	if err != nil {
		return empty, err
	}
	if !duckDBSimpleARTIdentifier(table.columns[0]) || !duckDBSimpleARTIdentifier(table.columns[1]) {
		return empty, tableedit.ErrUnsupported
	}
	_, facts, err := s.catalogQuery(ctx, `SELECT index_name,index_oid,is_unique,is_primary,expressions,sql,
		comment IS NULL AND COALESCE(system.main.cardinality(tags), 0) = 0
		FROM system.main.duckdb_indexes() WHERE database_oid = ? AND schema_oid = ? AND table_oid = ? LIMIT 2`,
		table.databaseOID, table.schemaOID, table.tableOID)
	if err != nil {
		return empty, err
	}
	state := duckDBARTIndexState{table: table}
	if len(facts) > 0 {
		if len(facts) != 1 || len(facts[0]) != 7 || facts[0][6] != true {
			return empty, tableedit.ErrUnsupported
		}
		index, ok := duckDBObservedARTIndex(table, facts[0])
		if !ok {
			return empty, tableedit.ErrUnsupported
		}
		state.index = &index
	}
	qualified := catalogRelation{database: table.target.Catalog}.name(target.Schema, target.Table, true)
	_, rows, err := s.catalogQuery(ctx, "SELECT "+quoteCatalogIdentifier(table.columns[0])+","+
		quoteCatalogIdentifier(table.columns[1])+" FROM "+qualified+" LIMIT 1001")
	if err != nil {
		return empty, err
	}
	state.rows = make([][2]int64, 0, len(rows))
	for _, row := range rows {
		if len(row) != 2 {
			return empty, tableedit.ErrUnsupported
		}
		first, okFirst := row[0].(int64)
		second, okSecond := row[1].(int64)
		if !okFirst || !okSecond {
			return empty, tableedit.ErrUnsupported
		}
		state.rows = append(state.rows, [2]int64{first, second})
	}
	slices.SortFunc(state.rows, func(a, b [2]int64) int { return cmp.Compare(a[table.key], b[table.key]) })
	if state.index != nil && state.index.unique && !state.distinctValues() {
		return empty, tableedit.ErrUnsupported
	}
	if !s.sameFile() {
		return empty, tableedit.ErrStale
	}
	return state, nil
}

func duckDBSimpleARTIdentifier(name string) bool {
	if len(name) == 0 || len(name) > 63 {
		return false
	}
	for i, char := range []byte(name) {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char == '_' || i > 0 && char >= '0' && char <= '9') {
			return false
		}
	}
	return true
}

// DuckDB 2.0.0 canonicalizes explicit USING ART to its ordinary CREATE INDEX
// metadata. Validate its one compact expression and exact native statement.
func duckDBObservedARTIndex(table reviewedChangeTable, fact []any) (duckDBNativeARTIndex, bool) {
	name, named := fact[0].(string)
	oid, identified := fact[1].(int64)
	unique, known := fact[2].(bool)
	expressions, described := fact[4].(string)
	sql, rendered := fact[5].(string)
	if !named || !identified || !described || !rendered || oid <= 0 || !known || fact[3] != false ||
		!duckDBSimpleARTIdentifier(name) {
		return duckDBNativeARTIndex{}, false
	}
	value := table.target.Value
	if expressions != "["+value+"]" && expressions != "['"+quoteCatalogIdentifier(value)+"']" {
		return duckDBNativeARTIndex{}, false
	}
	for _, index := range []string{name, quoteCatalogIdentifier(name)} {
		for _, relation := range []string{table.target.Table, quoteCatalogIdentifier(table.target.Table)} {
			for _, term := range []string{value, quoteCatalogIdentifier(value)} {
				if sql == schemaARTPrefix(unique)+index+" ON "+relation+"("+term+");" {
					return duckDBNativeARTIndex{name, oid, unique, expressions, sql}, true
				}
			}
		}
	}
	return duckDBNativeARTIndex{}, false
}

func (state duckDBARTIndexState) baseline(target tableedit.Target, drop bool) tableedit.Baseline {
	if state.typed != nil {
		return state.typedBaseline(target, drop)
	}
	domain, limitation := "duckdb-art-index-v1", duckDBARTIndexLimitation
	if drop {
		domain, limitation = "duckdb-art-index-drop-v1", duckDBARTIndexDropLimitation
		if state.index != nil && state.index.unique {
			limitation = duckDBARTIndexUniqueDropLimitation
		}
	} else if state.distinctValues() {
		limitation = duckDBARTIndexUniqueAvailable
	}
	scope := tableedit.Fingerprint([]any{domain, state.table.identity})
	var indexFacts []any
	indexes := []tableedit.Index{}
	if state.index != nil {
		index := state.index
		indexFacts = []any{index.name, index.oid, index.unique, index.expressions, index.sql}
		indexes = append(indexes, tableedit.Index{Name: index.name, Columns: []string{state.table.target.Value}, Unique: index.unique})
	}
	return tableedit.Baseline{Target: target, Engine: "duckdb", Scope: scope,
		Fingerprint:   tableedit.Fingerprint([]any{scope, target, state.rows, indexFacts}),
		DuckDBCatalog: state.table.target.Catalog, DuckDBARTIndexCreate: !drop, DuckDBARTIndexDrop: drop, NativeTargetID: state.table.identity,
		Columns: []tableedit.ObservedColumn{{Name: state.table.columns[0], NativeType: "BIGINT"}, {Name: state.table.columns[1], NativeType: "BIGINT"}},
		Keys:    []tableedit.Key{{Name: "PRIMARY", Kind: "primary", Columns: []string{state.table.target.Key}}},
		Indexes: indexes, Limitations: []string{limitation}}
}

func artIndexDraft(edit tableedit.IndexEdit, drop bool) tableedit.Draft {
	draft := tableedit.Draft{Indexes: []tableedit.IndexEdit{edit}, AllowDestructive: drop}
	if edit.Definition != nil {
		draft.AuthoringVersion = 3
	}
	return draft
}

func duckDBARTIndexPlan(base tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	drop := base.DuckDBARTIndexDrop
	if (!base.DuckDBARTIndexCreate && !drop) || !tableedit.ValidBaseline(base) ||
		len(draft.Columns) != 0 || len(draft.Indexes) != 1 || !draft.Valid() {
		return tableedit.Prepared{}, tableedit.ErrUnsupported
	}
	edit := draft.Indexes[0]
	expected := artIndexDraft(edit, drop)
	expected.Columns = draft.Columns
	if !reflect.DeepEqual(draft, expected) {
		return tableedit.Prepared{}, tableedit.ErrUnsupported
	}
	if len(base.Columns) > 2 {
		return duckDBTypedARTIndexPlan(base, edit)
	}
	if !duckDBSimpleARTIdentifier(edit.Name) {
		return tableedit.Prepared{}, tableedit.ErrUnsupported
	}
	relation := catalogRelation{database: base.DuckDBCatalog}
	if drop {
		if len(base.Indexes) != 1 || !reflect.DeepEqual(edit, tableedit.IndexEdit{Action: "drop", Name: base.Indexes[0].Name}) {
			return tableedit.Prepared{}, tableedit.ErrUnsupported
		}
		risk := duckDBARTIndexDropLimitation
		if base.Indexes[0].Unique {
			risk = duckDBARTIndexUniqueDropLimitation
		}
		if !slices.Equal(base.Limitations, []string{risk}) {
			return tableedit.Prepared{}, tableedit.ErrUnsupported
		}
		return tableedit.Prepared{SQL: []string{"DROP INDEX " + relation.name(base.Target.Schema, edit.Name, true) + ";"},
			Risks:      []string{risk},
			Conditions: []tableedit.Condition{{NativeTargetID: base.NativeTargetID, Operation: tableedit.Operation{Kind: "dropIndex", Index: &edit}}}}, nil
	}
	value := base.Columns[0].Name
	if value == base.Keys[0].Columns[0] {
		value = base.Columns[1].Name
	}
	if len(base.Indexes) != 0 || !reflect.DeepEqual(edit, tableedit.IndexEdit{Action: "add", Name: edit.Name, Columns: []string{value}, Unique: edit.Unique}) ||
		!slices.Equal(base.Limitations, []string{duckDBARTIndexUniqueAvailable}) && (edit.Unique || !slices.Equal(base.Limitations, []string{duckDBARTIndexLimitation})) {
		return tableedit.Prepared{}, tableedit.ErrUnsupported
	}
	risk := duckDBARTIndexLimitation
	if edit.Unique {
		risk = duckDBARTIndexUniqueRisk
	}
	target := relation.name(base.Target.Schema, base.Target.Table, true)
	sql := schemaARTPrefix(edit.Unique) + quoteCatalogIdentifier(edit.Name) + " ON " + target + " USING ART (" + quoteCatalogIdentifier(value) + ");"
	edit.Columns = slices.Clone(edit.Columns)
	return tableedit.Prepared{SQL: []string{sql}, Risks: []string{risk},
		Conditions: []tableedit.Condition{{NativeTargetID: base.NativeTargetID, Operation: tableedit.Operation{Kind: "addIndex", Index: &edit}}}}, nil
}

func (s *Session) prepareDuckDBARTIndex(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	if !s.supportsARTIndexBaseline(base) || !s.sameFile() {
		return tableedit.Prepared{}, tableedit.ErrUnsupported
	}
	prepared, err := duckDBARTIndexPlan(base, draft)
	if err != nil {
		return prepared, err
	}
	if base.DuckDBARTIndexDrop || draft.Indexes[0].Unique || len(base.Columns) > 2 {
		_, err := s.readDuckDBARTIndexChecked(ctx, base.Target, func(state duckDBARTIndexState) bool {
			edit := draft.Indexes[0]
			return state.matchesOriginal(base, edit) && s.checkARTExpressions(ctx, base, edit)
		})
		if err != nil {
			return tableedit.Prepared{}, tableedit.ErrStale
		}
		if base.DuckDBARTIndexDrop {
			return prepared, nil
		}
	}
	name := draft.Indexes[0].Name
	if free, err := s.duckDBARTIndexNameFree(ctx, base.Target.Schema, name); err != nil || !free {
		return tableedit.Prepared{}, tableedit.ErrStale
	}
	return prepared, nil
}

func (s *Session) duckDBARTIndexNameFree(ctx context.Context, schema, name string) (bool, error) {
	_, rows, err := s.catalogQuery(ctx, visibleCatalogSchemas+` SELECT i.index_oid
		FROM system.main.duckdb_indexes() i JOIN visible_schemas v ON i.database_oid = v.database_oid AND i.schema_oid = v.oid
		WHERE v.schema_name = ? AND system.main.translate(i.index_name,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz') = ? LIMIT 1`,
		schema, foldCatalogIdentifier(name))
	return len(rows) == 0, err
}

func (s *Session) applyDuckDBARTIndex(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan, loseAck func(reviewedTxCommand) bool) tableedit.Execution {
	refused := tableedit.Execution{State: "notStarted", Message: "The reviewed DuckDB table, index name or selected file changed. Load and review again."}
	if !s.supportsARTIndexBaseline(base) || !s.sameFile() || plan.Target != base.Target ||
		len(plan.SQL) != 1 || len(plan.Conditions) != 1 || plan.Conditions[0].Operation.Index == nil {
		return refused
	}
	edit := *plan.Conditions[0].Operation.Index
	drop := base.DuckDBARTIndexDrop
	draft := artIndexDraft(edit, drop)
	prepared, err := duckDBARTIndexPlan(base, draft)
	if err != nil || prepared.SQL[0] != plan.SQL[0] || plan.Destructive != (drop || draft.RequiresEffectConfirmation()) || !slices.Equal(prepared.Risks, plan.Risks) ||
		!reflect.DeepEqual(prepared.Conditions, plan.Conditions) {
		return refused
	}
	nativeKind, action, outcome := db.StatementTypeCreate, "CREATE INDEX", "creation"
	if drop {
		nativeKind, action, outcome = db.StatementTypeDrop, "DROP INDEX", "removal"
	} else if edit.Unique {
		action = "CREATE UNIQUE INDEX"
	}
	release, err := s.reserveManagedWriter(ctx)
	if err != nil {
		return refused
	}
	defer release()
	tx := &reviewedTransaction{owner: s.conn, catalog: base.DuckDBCatalog,
		plan:    []reviewedStatement{{sql: prepared.SQL[0], kind: nativeKind}},
		receipt: reviewedTxReceipt{State: reviewedTxArmed}, loseAck: loseAck}
	if err := tx.Begin(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	before, err := s.observeDuckDBARTIndex(ctx, base.Target)
	if err != nil || !before.matchesOriginal(base, edit) || !s.checkARTExpressions(ctx, base, edit) {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	if !drop {
		if free, err := s.duckDBARTIndexNameFree(ctx, base.Target.Schema, edit.Name); err != nil || !free {
			return s.finishDuckDBStructureTransaction(ctx, tx, refused)
		}
	}
	if !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	if err := tx.ApplyNext(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB refused the reviewed " + action + "."})
	}
	after, err := s.observeDuckDBARTIndex(ctx, base.Target)
	if err != nil || !before.matchesResult(after, base, edit) || !s.sameFile() {
		message := "The new index or the original table values could not be verified in the reviewed transaction."
		if drop {
			message = "The index absence or original table values could not be verified in the reviewed transaction."
		}
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: message})
	}
	if err := tx.Commit(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB could not confirm " + action + "."})
	}
	current, err := s.readDuckDBARTIndexObservation(ctx, base.Target)
	if s.conn.Ptr != nil && !s.sameFile() {
		s.Close()
		return tableedit.Execution{State: "applied", Message: "DuckDB confirmed index " + outcome + " on the original file. The selected path changed."}
	}
	if err == nil && reflect.DeepEqual(current, after) {
		observed := current.baseline(base.Target, drop)
		if drop {
			// The catalog no longer describes the removed index. Keep its reviewed warning.
			observed.Limitations = slices.Clone(base.Limitations)
		}
		if tableedit.ValidBaseline(observed) {
			return tableedit.Execution{State: "applied", Observation: &observed}
		}
	}
	return tableedit.Execution{State: "applied", Message: "DuckDB confirmed index " + outcome + ". The current table and rows require independent inspection."}
}
