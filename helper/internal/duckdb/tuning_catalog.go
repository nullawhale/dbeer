//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"strconv"
	"strings"

	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

type duckDBTuningMetadata struct {
	fingerprint, semantic, catalog, filterTypes string
	primary, indexed, overlap, booleanOnly      bool
	tableRows, scanCount                        int64
	indexCount                                  int
}

// Use the read-only owner's catalog, never the editable table loader or a
// sample query. Keep every observed identity and index definition in the
// fingerprint so an unrelated index replacement also retires the Estimate.
func (s *Session) duckDBTuningMetadata(ctx context.Context, query duckDBTuningQuery) (duckDBTuningMetadata, bool) {
	return s.readTuningCatalog(ctx, query, nil)
}

func (s *Session) readTuningCatalog(ctx context.Context, query duckDBTuningQuery, copyShape *duckDBTuningTable) (duckDBTuningMetadata, bool) {
	var empty, metadata duckDBTuningMetadata
	// Copy observations are scoped by the private snapshot verifier.
	shape := duckDBTuningTable{indexes: []tableedit.Index{}}
	_, facts, err := s.catalogQuery(ctx, typedARTShape+" ORDER BY c.column_index LIMIT 17", query.target.Schema, query.target.Table)
	if err != nil || len(facts) < 2 || len(facts) > protocol.MaxDuckDBChangeColumns || len(facts[0]) != 13 {
		return empty, false
	}
	first := facts[0]
	metadata.catalog, _ = first[0].(string)
	definition, _ := first[6].(string)
	keyCount, _ := first[12].(int64)
	if metadata.catalog == "" || !duckDBPlainScalarDefinition(definition) || first[2] != query.target.Schema ||
		first[4] != query.target.Table || keyCount < 1 || keyCount > int64(len(facts)) {
		return empty, false
	}
	types := map[string]string{}
	columns := map[string]sc.Ref{}
	keys := make([]string, keyCount)
	for _, row := range facts {
		if len(row) != 13 || row[12] != keyCount || row[10] != true {
			return empty, false
		}
		for i, value := range row[:7] {
			if value != first[i] {
				return empty, false
			}
		}
		name, _ := row[7].(string)
		nativeType, _ := row[8].(string)
		nullable, known := row[9].(bool)
		key, keyKnown := row[11].(int64)
		folded := foldCatalogIdentifier(name)
		if !tableedit.Identifier(name) || columns[folded].Name != "" || !protocol.DuckDBChangeNativeType(nativeType) ||
			!known || !keyKnown || key < 0 || key > keyCount || key != 0 && (nullable || keys[key-1] != "") {
			return empty, false
		}
		if key != 0 {
			keys[key-1] = name
		}
		shape.columns = append(shape.columns, tableedit.ObservedColumn{Name: name, NativeType: nativeType, Nullable: nullable})
		types[name] = nativeType
		columns[folded] = sc.Ref{Kind: "column", Name: name, Schema: query.target.Schema, Table: query.target.Table}
	}
	if types[query.projection] == "" {
		return empty, false
	}
	requested := map[string]bool{}
	var labels []string
	for _, filter := range query.filters {
		if !filter.matchesType(types[filter.column]) {
			return empty, false
		}
		requested[filter.column] = true
		labels = append(labels, filter.column+" "+types[filter.column])
	}
	metadata.filterTypes = strings.Join(labels, ", ")
	metadata.booleanOnly = len(query.filters) == 1 && types[query.filters[0].column] == "BOOLEAN"
	metadata.primary = true
	for _, key := range keys {
		if key == "" {
			return empty, false
		}
		metadata.primary = metadata.primary && requested[key]
		metadata.overlap = metadata.overlap || requested[key]
	}

	_, stats, err := s.catalogQuery(ctx, `SELECT estimated_size::BIGINT, system.main.current_setting('index_scan_max_count')::BIGINT
		FROM system.main.duckdb_tables() WHERE database_oid=? AND schema_oid=? AND table_oid=?`, first[1], first[3], first[5])
	if err != nil || len(stats) != 1 || len(stats[0]) != 2 {
		return empty, false
	}
	metadata.tableRows, _ = stats[0][0].(int64)
	var hasCount bool
	metadata.scanCount, hasCount = stats[0][1].(int64)
	if metadata.tableRows <= 0 || !hasCount || metadata.scanCount < 0 {
		return empty, false
	}

	_, indexes, err := s.catalogQuery(ctx, `SELECT index_name,index_oid,is_unique,is_primary,expressions,sql,
		comment IS NULL AND COALESCE(system.main.cardinality(tags), 0) = 0
		FROM system.main.duckdb_indexes() WHERE database_oid=? AND schema_oid=? AND table_oid=?
		ORDER BY index_name COLLATE "binary" LIMIT 17`, first[1], first[3], first[5])
	if err != nil || len(indexes) > tableedit.MaxDuckDBARTIndexes || copyShape == nil && !s.sameFile() {
		return empty, false
	}
	table := sc.Ref{Kind: "table", Schema: query.target.Schema, Name: query.target.Table}
	for _, row := range indexes {
		if len(row) != 7 || row[3] != false {
			return empty, false
		}
		shape.annotated = shape.annotated || row[6] != true
		name, _ := row[0].(string)
		oid, _ := row[1].(int64)
		unique, known := row[2].(bool)
		expressions, _ := row[4].(string)
		ddl, _ := row[5].(string)
		index := schemaARTColumns(table, name, unique, ddl, columns)
		if !tableedit.Identifier(name) || oid <= 0 || !known || expressions == "" || len(index) == 0 {
			return empty, false
		}
		entry := tableedit.Index{Name: name, Unique: unique}
		all := true
		for _, column := range index {
			entry.Columns = append(entry.Columns, column.Name)
			all = all && requested[column.Name]
			metadata.overlap = metadata.overlap || requested[column.Name]
		}
		shape.indexes = append(shape.indexes, entry)
		metadata.indexed = metadata.indexed || all
	}
	shape.primary = keys
	metadata.semantic = shape.digest(query.target, nil)
	if copyShape != nil {
		*copyShape = shape
	}
	metadata.indexCount = len(indexes)
	metadata.fingerprint = tableedit.Fingerprint([]any{"duckdb-tuning-v1", s.identity.device, s.identity.inode, facts, stats, indexes})
	return metadata, true
}

func (plan duckDBTuningEstimate) advise(query duckDBTuningQuery, out *protocol.TuningInspection) {
	current := plan.metadata
	rows, _ := strconv.ParseInt(plan.estimatedRows, 10, 64)
	inventory := "Checked " + strconv.Itoa(current.indexCount) + " secondary indexes."
	if current.indexCount == 1 {
		inventory = "Checked one secondary index."
	}
	out.Limitations = append(out.Limitations,
		"Equality filters on "+current.filterTypes+".",
		"DuckDB estimates "+plan.estimatedRows+" of "+strconv.FormatInt(current.tableRows, 10)+" rows will match. "+inventory)
	var reason string
	switch {
	case current.primary:
		reason = "The filters include every column of the primary key."
	case current.indexed:
		reason = "An existing ART index has all its columns in these equality filters. Its presence does not establish that DuckDB will use it."
	case len(query.filters) > 1:
		reason = "This scan combines multiple filters. The estimate alone does not establish that a composite ART index would help."
	case current.overlap:
		reason = "The filtered column is part of an existing composite key or index. Review its coverage before adding another index."
	case current.indexCount >= tableedit.MaxDuckDBARTIndexes:
		reason = "The table has reached the reviewed index limit."
	case current.booleanOnly:
		reason = "This BOOLEAN filter has too few possible values to recommend an index from the estimate alone."
	case rows <= 0 || rows > current.tableRows/100 || rows >= current.scanCount:
		reason = "Advice requires estimated matches at or below 1% of the table and below the current index_scan_max_count setting."
	default:
		out.DuckDBART = &protocol.DuckDBTuningARTAdvice{NodeID: "1", Column: query.filters[0].column, EstimatedRows: plan.estimatedRows}
		reason = "A selective lookup may benefit from a nonunique ART index. Indexes cost build work, memory and write maintenance."
	}
	out.Limitations = append(out.Limitations, reason)
}
