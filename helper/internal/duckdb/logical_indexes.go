//go:build cgo && darwin && arm64

package duckdb

import (
	"context"

	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
)

type logicalIndex struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
	Unique  bool     `json:"unique"`
	Comment *string  `json:"comment,omitempty"`
}

func logicalComment(value any) (*string, bool) {
	if value == nil {
		return nil, true
	}
	text, ok := value.(string)
	return &text, ok && schemaCommentValid(text)
}

func (table *logicalTable) reviewIndexes(ctx context.Context, owner *Session, oid int64) error {
	_, rows, err := owner.catalogQuery(ctx, `SELECT index_name, is_unique, sql, comment,
		NOT is_primary AND system.main.cardinality(tags) = 0
		FROM system.main.duckdb_indexes()
		WHERE database_name=system.main.current_database() AND schema_name='main' AND table_oid=?
		ORDER BY index_name COLLATE "binary" LIMIT 17`, oid)
	if err != nil || len(rows) == 0 {
		return err
	}
	if len(rows) > logicalMaxColumns {
		return errLogicalScope
	}
	columns := make(map[string]sc.Ref, len(table.Columns))
	for _, column := range table.Columns {
		columns[column.Name] = sc.Ref{Name: column.Name}
	}
	for _, row := range rows {
		name, named := row[0].(string)
		unique, known := row[1].(bool)
		ddl, stored := row[2].(string)
		comment, valid := logicalComment(row[3])
		if !named || !known || !stored || !valid || row[4] != true || len(ddl) > 16<<10 {
			return errLogicalScope
		}
		index := logicalIndex{Name: name, Unique: unique, Comment: comment}
		ref := sc.Ref{Schema: "main", Name: table.Name}
		for _, column := range schemaARTColumns(ref, name, unique, ddl, columns) {
			index.Columns = append(index.Columns, column.Name)
		}
		table.Indexes = append(table.Indexes, index)
	}
	return nil
}

// Validate both captured metadata and the typed manifest before generating
// statements. Index names share a namespace across tables in main.
func (table logicalTable) validMetadata(names map[string]bool) bool {
	if table.Comment != nil && !schemaCommentValid(*table.Comment) || len(table.Indexes) > logicalMaxColumns {
		return false
	}
	for _, column := range table.Columns {
		if column.Comment != nil && !schemaCommentValid(*column.Comment) {
			return false
		}
	}
	last := ""
	for _, index := range table.Indexes {
		if !protocol.DuckDBLogicalIdentifier(index.Name) || index.Name <= last || names[index.Name] ||
			index.Comment != nil && !schemaCommentValid(*index.Comment) {
			return false
		}
		if _, ok := table.keyTypes(index.Columns); !ok {
			return false
		}
		last, names[index.Name] = index.Name, true
	}
	return true
}

// Install table and column comments before creating dependent objects.
func (table logicalTable) logicalSchemaSQL() []string {
	statements := []string{table.createLogicalTableSQL()}
	qualified := "main." + quoteCatalogIdentifier(table.Name)
	comment := func(kind, name string, text *string) {
		if text != nil {
			statements = append(statements, "COMMENT ON "+kind+" "+name+" IS "+logicalLiteral(*text))
		}
	}
	comment("TABLE", qualified, table.Comment)
	for _, column := range table.Columns {
		comment("COLUMN", qualified+"."+quoteCatalogIdentifier(column.Name), column.Comment)
	}
	for _, index := range table.Indexes {
		name := quoteCatalogIdentifier(index.Name)
		statements = append(statements, schemaARTPrefix(index.Unique)+name+" ON "+qualified+" "+logicalKeySQL(index.Columns))
		comment("INDEX", "main."+name, index.Comment)
	}
	return statements
}
