//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

// Keep the original table's row multiset and the native identity of every
// index. The wire exposes only the typed inventory and its bound fingerprint.
type duckDBTypedARTState struct {
	rows       []string
	indexes    []tableedit.Index
	identities map[string]string
}

const typedARTShape = reviewedTypedTableColumns + reviewedTypedPlainConstraints + reviewedBigintNoForeignReferencesFilter + `
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_types() d
	                  WHERE d.database_name = t.database_name AND NOT d.internal)
	  AND system.main.current_setting('default_collation') = ''`

func (s *Session) observeTypedART(ctx context.Context, target tableedit.Target) (duckDBARTIndexState, error) {
	var empty duckDBARTIndexState
	table, err := s.observeTypedTableShape(ctx, target.Schema, target.Table, typedARTShape)
	if err != nil || table.typedCount < 3 {
		return empty, tableedit.ErrUnsupported
	}
	state, shape, err := s.readARTInventory(ctx, table, true)
	if err != nil {
		return empty, err
	}
	size := 0
	query := tableReadSQL(catalogRelation{database: table.target.Catalog}, target.Schema, target.Table, shape) + " LIMIT 1001"
	err = s.readTableRows(ctx, query, shape, func(row []protocol.NativeValue) error {
		encoded, err := json.Marshal(row)
		size += len(encoded)
		if err != nil || len(state.rows) >= 1000 || size > 8<<20 {
			return tableedit.ErrUnsupported
		}
		state.rows = append(state.rows, string(encoded))
		return nil
	})
	if err != nil {
		return empty, err
	}
	if !s.sameFile() {
		return empty, tableedit.ErrStale
	}
	slices.Sort(state.rows)
	return duckDBARTIndexState{table: table, typed: state}, nil
}

func (s *Session) typedARTMetadata(ctx context.Context, table reviewedChangeTable) (*duckDBTypedARTState, []tableReadColumn, error) {
	// Column-only consumers must opt in explicitly to computed keys.
	return s.readARTInventory(ctx, table, false)
}

func (s *Session) readARTInventory(ctx context.Context, table reviewedChangeTable, expressionsAllowed bool) (*duckDBTypedARTState, []tableReadColumn, error) {
	target := table.target
	state := &duckDBTypedARTState{indexes: []tableedit.Index{}, identities: map[string]string{}}
	var shape []tableReadColumn
	var observed []tableedit.ObservedColumn
	ref := sc.Ref{Schema: target.Schema, Name: target.Table, Kind: "table"}
	names := map[string]sc.Ref{}
	for _, column := range table.gridColumns() {
		if !tableedit.Identifier(column.name) {
			return nil, nil, tableedit.ErrUnsupported
		}
		shape = append(shape, tableReadColumn{column.name, column.nativeType})
		observed = append(observed, tableedit.ObservedColumn{Name: column.name, NativeType: column.nativeType})
		names[foldCatalogIdentifier(column.name)] = sc.Ref{Name: column.name, Schema: target.Schema, Table: target.Table, Kind: "column"}
	}
	_, facts, err := s.catalogQuery(ctx, `SELECT index_name,index_oid,is_unique,is_primary,expressions,sql,
		comment IS NULL AND COALESCE(system.main.cardinality(tags), 0) = 0
		FROM system.main.duckdb_indexes() WHERE database_oid = ? AND schema_oid = ? AND table_oid = ?
		ORDER BY index_name COLLATE "binary" LIMIT 17`, table.databaseOID, table.schemaOID, table.tableOID)
	if err != nil || len(facts) > tableedit.MaxDuckDBARTIndexes {
		return nil, nil, tableedit.ErrUnsupported
	}
	for _, fact := range facts {
		if len(fact) != 7 || fact[3] != false || fact[6] != true {
			return nil, nil, tableedit.ErrUnsupported
		}
		name, _ := fact[0].(string)
		oid, _ := fact[1].(int64)
		unique, known := fact[2].(bool)
		expressions, _ := fact[4].(string)
		ddl, _ := fact[5].(string)
		columns := schemaARTColumns(ref, name, unique, ddl, names)
		if !tableedit.Identifier(name) || !known || oid <= 0 || expressions == "" || state.identities[name] != "" {
			return nil, nil, tableedit.ErrUnsupported
		}
		index := tableedit.Index{Name: name, Unique: unique}
		for _, column := range columns {
			index.Columns = append(index.Columns, column.Name)
		}
		if len(columns) == 0 {
			if !expressionsAllowed {
				return nil, nil, tableedit.ErrUnsupported
			}
			terms := parseARTExpressions(ref, name, unique, ddl, names)
			index.Definition = tableedit.DuckDBARTDefinition(terms)
			if _, ok := tableedit.DuckDBARTTerms(index.Definition, observed); !ok {
				return nil, nil, tableedit.ErrUnsupported
			}
			for _, term := range terms {
				index.Columns = append(index.Columns, term.Column)
			}
		}
		state.indexes = append(state.indexes, index)
		state.identities[name] = tableedit.Fingerprint(fact)
	}
	return state, shape, nil
}

func (state duckDBARTIndexState) typedBaseline(target tableedit.Target, drop bool) tableedit.Baseline {
	domain, limitation := "duckdb-typed-art-create-v1", tableedit.DuckDBTypedARTCreate
	if drop {
		domain, limitation = "duckdb-typed-art-drop-v1", tableedit.DuckDBTypedARTDrop
	}
	scope := tableedit.Fingerprint([]any{domain, state.table.identity})
	t := state.typed
	base := tableedit.Baseline{Target: target, Engine: "duckdb", Scope: scope,
		Fingerprint:   tableedit.Fingerprint([]any{scope, target, t.rows, t.indexes, t.identities}),
		DuckDBCatalog: state.table.target.Catalog, DuckDBARTIndexCreate: !drop, DuckDBARTIndexDrop: drop,
		NativeTargetID: state.table.identity, Indexes: t.indexes, Limitations: []string{limitation}}
	keys := make([]string, state.table.typedCount)
	count := 0
	for _, column := range state.table.gridColumns() {
		base.Columns = append(base.Columns, tableedit.ObservedColumn{Name: column.name, NativeType: column.nativeType, Nullable: column.nullable})
		if column.primaryKey > 0 {
			keys[column.primaryKey-1] = column.name
			count++
		}
	}
	base.Keys = []tableedit.Key{{Name: "PRIMARY", Kind: "primary", Columns: keys[:count]}}
	if !drop {
		shape := duckDBTuningTable{columns: base.Columns, primary: keys[:count], indexes: t.indexes}
		base.DuckDBARTContentDigest = shape.digest(target, t.rows)
	}
	return base
}

func (state duckDBARTIndexState) eligible(drop bool) bool {
	if state.typed == nil {
		return (state.index != nil) == drop
	}
	if drop {
		return len(state.typed.indexes) > 0
	}
	return len(state.typed.indexes) < tableedit.MaxDuckDBARTIndexes
}

func (state duckDBARTIndexState) matchesOriginal(base tableedit.Baseline, edit tableedit.IndexEdit) bool {
	if !state.eligible(base.DuckDBARTIndexDrop) {
		return false
	}
	loaded := state.baseline(base.Target, base.DuckDBARTIndexDrop)
	loaded.ID = base.ID
	if !reflect.DeepEqual(base, loaded) {
		return false
	}
	if !edit.Unique || edit.Definition != nil {
		return true
	}
	if state.typed == nil {
		return state.distinctValues()
	}
	positions := make([]int, len(edit.Columns))
	for i, name := range edit.Columns {
		pos := slices.IndexFunc(base.Columns, func(column tableedit.ObservedColumn) bool { return column.Name == name })
		if pos < 0 {
			return false
		}
		positions[i] = pos
	}
	seen := map[string]bool{}
rows:
	for _, encoded := range state.typed.rows {
		var row []protocol.NativeValue
		if json.Unmarshal([]byte(encoded), &row) != nil || len(row) != len(base.Columns) {
			return false
		}
		key := make([]protocol.NativeValue, len(positions))
		for i, position := range positions {
			if row[position].Kind == "null" {
				continue rows
			}
			key[i] = row[position]
		}
		value, err := json.Marshal(key)
		if err != nil || seen[string(value)] {
			return false
		}
		seen[string(value)] = true
	}
	return true
}

func (before duckDBARTIndexState) matchesResult(after duckDBARTIndexState, base tableedit.Baseline, edit tableedit.IndexEdit) bool {
	if after.table != before.table || (after.typed == nil) != (before.typed == nil) {
		return false
	}
	if before.typed == nil {
		changed := base.DuckDBARTIndexDrop && after.index == nil || !base.DuckDBARTIndexDrop && after.index != nil && after.index.name == edit.Name && after.index.unique == edit.Unique
		return changed && slices.Equal(after.rows, before.rows)
	}
	expected, err := tableedit.DuckDBTypedARTIndexResult(base, edit)
	if err != nil || !reflect.DeepEqual(expected, after.typed.indexes) || !slices.Equal(before.typed.rows, after.typed.rows) {
		return false
	}
	for name, identity := range before.typed.identities {
		if name != edit.Name && after.typed.identities[name] != identity {
			return false
		}
	}
	return true
}

func duckDBTypedARTIndexPlan(base tableedit.Baseline, edit tableedit.IndexEdit) (tableedit.Prepared, error) {
	if _, err := tableedit.DuckDBTypedARTIndexResult(base, edit); err != nil {
		return tableedit.Prepared{}, err
	}
	relation := catalogRelation{database: base.DuckDBCatalog}
	var sql, kind string
	var risks []string
	if base.DuckDBARTIndexDrop {
		kind = "dropIndex"
		sql = "DROP INDEX " + relation.name(base.Target.Schema, edit.Name, true) + ";"
		risks = []string{tableedit.DuckDBTypedARTDrop}
		for _, index := range base.Indexes {
			if index.Name == edit.Name && index.Definition != nil {
				risks = append(risks, tableedit.DuckDBARTExpressionDrop)
			}
			if index.Name == edit.Name && index.Unique {
				risks = append(risks, tableedit.DuckDBTypedARTUniqueDrop)
			}
		}
	} else {
		kind = "addIndex"
		columns := make([]string, len(edit.Columns))
		for i, column := range edit.Columns {
			columns[i] = quoteCatalogIdentifier(column)
		}
		risks = []string{tableedit.DuckDBTypedARTCreate}
		if edit.Definition != nil {
			terms, ok := tableedit.DuckDBARTTerms(edit.Definition, base.Columns)
			if !ok {
				return tableedit.Prepared{}, tableedit.ErrUnsupported
			}
			edit.Definition = tableedit.DuckDBARTDefinition(terms)
			columns = renderARTExpressions(terms)
			risks = append(risks, tableedit.DuckDBARTExpressionRisk)
		}
		sql = schemaARTPrefix(edit.Unique) + quoteCatalogIdentifier(edit.Name) + " ON " + relation.name(base.Target.Schema, base.Target.Table, true) + " USING ART (" + strings.Join(columns, ", ") + ");"
		if edit.Unique {
			risks = append(risks, tableedit.DuckDBTypedARTUnique)
		}
	}
	edit.Columns = slices.Clone(edit.Columns)
	return tableedit.Prepared{SQL: []string{sql}, Risks: risks,
		Conditions: []tableedit.Condition{{NativeTargetID: base.NativeTargetID, Operation: tableedit.Operation{Kind: kind, Index: &edit}}}}, nil
}
