//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
	"golang.org/x/sys/unix"
)

const (
	logicalMaxTables  = protocol.DuckDBLogicalMaxTables
	logicalMaxColumns = 16
	logicalMaxRows    = protocol.DuckDBLogicalMaxRows
	logicalMaxBytes   = 32 << 20
	logicalVersion1   = 1
	logicalVersion2   = 2
	logicalVersion3   = 3
	logicalVersion4   = 4
)

var errLogicalScope = adapter.ErrDuckDBLogicalScope
var errLogicalProof = errors.New("The private DuckDB restore could not prove the original catalog and exact rows.")

const readLogicalScope = `WITH selected AS (SELECT system.main.current_database() AS name)
	SELECT NOT (
		system.main.current_setting('default_collation') <> '' OR
		EXISTS (SELECT 1 FROM system.main.duckdb_databases() d, selected s WHERE d.database_name=s.name
		        AND (d.comment IS NOT NULL OR system.main.len(system.main.map_keys(d.tags)) IS DISTINCT FROM 1
		             OR system.main.map_extract_value(d.tags, 'storage_version') IS DISTINCT FROM 'v2.0.0+')) OR
		EXISTS (SELECT 1 FROM system.main.duckdb_schemas() d, selected s WHERE d.database_name=s.name
		        AND (d.schema_name<>'main' OR d.comment IS NOT NULL OR system.main.len(system.main.map_keys(d.tags)) <> 0)) OR
		EXISTS (SELECT 1 FROM system.main.duckdb_functions() d, selected s WHERE d.database_name=s.name AND NOT d.internal) OR
		EXISTS (SELECT 1 FROM system.main.duckdb_indexes() d, selected s WHERE d.database_name=s.name
		        AND (d.schema_name IS DISTINCT FROM 'main' OR NOT EXISTS (
		          SELECT 1 FROM system.main.duckdb_tables() t WHERE t.database_name=d.database_name
		          AND t.table_oid=d.table_oid AND NOT t.internal AND NOT t.temporary))) OR
		EXISTS (SELECT 1 FROM system.main.duckdb_triggers() d, selected s WHERE d.database_name=s.name) OR
		EXISTS (SELECT 1 FROM system.main.duckdb_tables() d, selected s WHERE d.database_name=s.name
		        AND NOT d.internal AND system.main.len(system.main.map_keys(d.tags)) <> 0))`

const readLogicalTables = `SELECT table_name, table_oid, sql, comment
	FROM system.main.duckdb_tables()
	WHERE database_name=system.main.current_database() AND schema_name='main' AND NOT internal AND NOT temporary
	ORDER BY table_name LIMIT 9`

const readLogicalColumns = `SELECT column_name, data_type, is_nullable,
	column_default, comment, is_generated, generation_expression
	FROM system.main.duckdb_columns()
	WHERE database_name=system.main.current_database() AND table_oid=? AND NOT internal
	ORDER BY column_index LIMIT 17`

const readLogicalConstraints = `SELECT k.constraint_type, k.constraint_index::BIGINT,
	system.main.len(k.constraint_column_indexes)::BIGINT, i.position::BIGINT, i.column_index::BIGINT,
	k.referenced_table, system.main.len(k.referenced_column_names)::BIGINT,
	system.main.array_extract(k.referenced_column_names, i.position)
	FROM system.main.duckdb_constraints() k
	LEFT JOIN LATERAL system.main.unnest(k.constraint_column_indexes) WITH ORDINALITY AS i(column_index, position) ON true
	WHERE k.database_name=system.main.current_database() AND k.table_oid=?
	ORDER BY k.constraint_index, i.position LIMIT 289`

type logicalColumn struct {
	Name      string            `json:"name"`
	Type      string            `json:"type"`
	Nullable  bool              `json:"nullable"`
	Comment   *string           `json:"comment,omitempty"`
	Labels    []string          `json:"labels,omitempty"`
	Default   *logicalDefault   `json:"default,omitempty"`
	Generated *logicalGenerated `json:"generated,omitempty"`
}

type logicalTable struct {
	Name              string              `json:"name"`
	Columns           []logicalColumn     `json:"columns"`
	PrimaryKey        string              `json:"primaryKey,omitempty"`
	PrimaryKeyColumns []string            `json:"primaryKeyColumns,omitempty"`
	Keyless           bool                `json:"keyless,omitempty"`
	UniqueKeys        [][]string          `json:"uniqueKeys,omitempty"`
	ForeignKeys       []logicalForeignKey `json:"foreignKeys,omitempty"`
	Indexes           []logicalIndex      `json:"indexes,omitempty"`
	Comment           *string             `json:"comment,omitempty"`
	RowCount          int                 `json:"rowCount"`
	Rows              string              `json:"rowsSHA256"`
	definition        string
}

type logicalWitness struct {
	objects logicalObjects
	tables  []logicalTable
	rows    int
	bytes   int
	version int
}

func (table logicalTable) keyColumns() []string {
	if table.PrimaryKey != "" {
		return []string{table.PrimaryKey}
	}
	return table.PrimaryKeyColumns
}

func logicalScalar(nativeType string) bool {
	return nativeType != "INTEGER" && nativeType != "BOOLEAN" && protocol.DuckDBChangeNativeType(nativeType)
}

func (table logicalTable) legacyShape() bool {
	keys := table.keyColumns()
	if len(keys) != 1 {
		return false
	}
	for _, column := range table.Columns {
		if !logicalScalar(column.Type) || column.Name == keys[0] && column.Type != "BIGINT" {
			return false
		}
	}
	return true
}

func reviewedLogicalCatalog(ctx context.Context, conn db.Connection) (logicalWitness, error) {
	witness := logicalWitness{version: logicalVersion1}
	owner := &Session{conn: conn}
	_, scope, err := owner.catalogQuery(ctx, readLogicalScope)
	if err != nil {
		return witness, err
	}
	if len(scope) != 1 || scope[0][0] != true {
		return witness, errLogicalScope
	}
	if err := witness.objects.read(ctx, owner); err != nil {
		return witness, err
	}
	if witness.objects.present() {
		witness.version = logicalVersion4
	}
	_, rows, err := owner.catalogQuery(ctx, readLogicalTables)
	if err != nil {
		return witness, err
	}
	if len(rows) == 0 || len(rows) > logicalMaxTables {
		return witness, errLogicalScope
	}
	for _, row := range rows {
		name, nameOK := row[0].(string)
		oid, oidOK := row[1].(int64)
		definition, definitionOK := row[2].(string)
		comment, validComment := logicalComment(row[3])
		if !nameOK || !oidOK || !definitionOK || !validComment || !protocol.DuckDBLogicalIdentifier(name) || len(definition) > 16<<10 ||
			!duckDBPlainScalarDefinition(definition, "CONSTRAINT", "DEFERRABLE", "INITIALLY") {
			return witness, errLogicalScope
		}
		table := logicalTable{Name: name, definition: definition, Comment: comment}
		if err := table.reviewColumns(ctx, owner, oid); err != nil {
			return witness, err
		}
		if err := table.reviewIndexes(ctx, owner, oid); err != nil {
			return witness, err
		}
		witness.version = max(witness.version, table.logicalVersion())
		witness.tables = append(witness.tables, table)
	}
	if !witness.objects.valid(witness.tables) {
		return witness, errLogicalScope
	}
	if _, err := logicalLoadOrder(witness.tables); err != nil {
		return witness, err
	}
	for i := range witness.tables {
		table := &witness.tables[i]
		if witness.version >= logicalVersion2 {
			// The typed proof retains exact typed facts and native dependency guards;
			// explicit and implicit NOT NULL can have different catalog SQL.
			table.definition = ""
		}
		if err := table.reviewRows(ctx, owner.conn, &witness); err != nil {
			return witness, err
		}
	}
	return witness, nil
}

func (table *logicalTable) reviewColumns(ctx context.Context, owner *Session, oid int64) error {
	_, rows, err := owner.catalogQuery(ctx, readLogicalColumns, oid)
	if err != nil {
		return err
	}
	if len(rows) == 0 || len(rows) > logicalMaxColumns {
		return errLogicalScope
	}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		name, nameOK := row[0].(string)
		nativeType, typeOK := row[1].(string)
		nullable, nullOK := row[2].(bool)
		comment, validComment := logicalComment(row[4])
		generated, generatedOK := row[5].(bool)
		if !nameOK || !typeOK || !nullOK || !validComment || !generatedOK || seen[name] || !protocol.DuckDBLogicalIdentifier(name) {
			return errLogicalScope
		}
		seen[name] = true
		column := logicalColumn{Name: name, Type: nativeType, Nullable: nullable, Comment: comment}
		if labels := parseLogicalLabels(nativeType); labels != nil {
			column.Type = "ENUM"
			column.Labels = labels
		} else if !logicalColumnType(nativeType) || nativeType == "ENUM" {
			return errLogicalScope
		}
		if generated {
			expr, ok := row[6].(string)
			if !ok || row[3] != expr {
				return errLogicalScope
			}
			column.Generated = column.parseGenerated(expr)
			if column.Generated == nil {
				return errLogicalScope
			}
		} else if row[6] != nil {
			return errLogicalScope
		} else if row[3] != nil {
			expr, ok := row[3].(string)
			column.Default = column.parseDefault(expr)
			if !ok || column.Default == nil {
				return errLogicalScope
			}
		}
		table.Columns = append(table.Columns, column)
	}
	_, constraints, err := owner.catalogQuery(ctx, readLogicalConstraints, oid)
	if err != nil {
		return err
	}
	// At most one primary key, one NOT NULL per column and up to
	// sixteen additional ordered unique or foreign keys.
	if len(constraints) > (2+logicalMaxColumns)*logicalMaxColumns {
		return errLogicalScope
	}
	notNull := make([]bool, len(table.Columns))
	for len(constraints) > 0 {
		head := constraints[0]
		index, indexed := head[1].(int64)
		count, sized := head[2].(int64)
		if !indexed || !sized || count < 1 || count > int64(len(table.Columns)) || count > int64(len(constraints)) {
			return errLogicalScope
		}
		names := make([]string, count)
		for i, part := range constraints[:count] {
			ordinal, ok := part[4].(int64)
			if part[0] != head[0] || part[1] != index || part[2] != count || part[3] != int64(i+1) ||
				!ok || ordinal < 0 || ordinal >= int64(len(table.Columns)) || slices.Contains(names[:i], table.Columns[ordinal].Name) {
				return errLogicalScope
			}
			names[i] = table.Columns[ordinal].Name
			if head[0] == "PRIMARY KEY" && table.Columns[ordinal].Nullable {
				return errLogicalScope
			}
		}
		switch head[0] {
		case "PRIMARY KEY":
			if len(table.PrimaryKeyColumns) != 0 {
				return errLogicalScope
			}
			table.PrimaryKeyColumns = names
		case "NOT NULL":
			if count != 1 {
				return errLogicalScope
			}
			notNull[head[4].(int64)] = true
		case "UNIQUE":
			table.UniqueKeys = append(table.UniqueKeys, names)
		case "FOREIGN KEY":
			parent, ok := head[5].(string)
			if !ok {
				return errLogicalScope
			}
			key := logicalForeignKey{Columns: names, ReferenceTable: foldCatalogIdentifier(parent)}
			for _, part := range constraints[:count] {
				target, ok := part[7].(string)
				if !ok || part[5] != parent || part[6] != count {
					return errLogicalScope
				}
				key.ReferenceColumns = append(key.ReferenceColumns, foldCatalogIdentifier(target))
			}
			table.ForeignKeys = append(table.ForeignKeys, key)
		default:
			return errLogicalScope
		}
		constraints = constraints[count:]
	}
	table.Keyless = len(table.PrimaryKeyColumns) == 0
	for i, column := range table.Columns {
		if column.Nullable == notNull[i] {
			return errLogicalScope
		}
	}
	return nil
}

func (table *logicalTable) reviewRows(ctx context.Context, conn db.Connection, witness *logicalWitness) error {
	relation := "main." + quoteCatalogIdentifier(table.Name)
	if slices.ContainsFunc(table.Columns, func(c logicalColumn) bool { return c.Type == "ENUM" }) {
		relation = table.projectedRelation(relation, false)
	}
	return table.reviewRowsFrom(ctx, conn, witness, relation, logicalMaxRows-witness.rows+1)
}

func (table *logicalTable) reviewRowsFrom(ctx context.Context, conn db.Connection, witness *logicalWitness, relation string, limit int) error {
	digest := sha256.New()
	keys := table.keyColumns()
	if table.Keyless != (len(keys) == 0) || table.Keyless && witness.version < logicalVersion3 {
		return errLogicalScope
	}
	var order string
	var rowHashes [][sha256.Size]byte
	var keyIndexes []int
	if witness.version == logicalVersion1 {
		order = quoteCatalogIdentifier(keys[0])
	} else {
		parts := make([]string, len(keys))
		for i, key := range keys {
			index := slices.IndexFunc(table.Columns, func(column logicalColumn) bool { return column.Name == key })
			if index < 0 {
				return errLogicalScope
			}
			keyIndexes = append(keyIndexes, index)
			part := quoteCatalogIdentifier(key)
			if table.Columns[index].storageType() == "VARCHAR" {
				part = "system.main.encode(" + part + ")"
			}
			parts[i] = part + " ASC"
		}
		order = strings.Join(parts, ", ")
		facts := []any{"dbeer-duckdb-logical-table-v2", table.Name, table.Columns, keys}
		if witness.version >= logicalVersion3 {
			facts = []any{"dbeer-duckdb-logical-table-v3", table.Name, table.Columns, keys, table.Keyless,
				table.UniqueKeys, table.ForeignKeys, table.Indexes, table.Comment}
		}
		if witness.version == logicalVersion4 {
			facts[0] = "dbeer-duckdb-logical-table-v4"
			facts = append(facts, witness.objects)
		}
		shape, err := json.Marshal(facts)
		if err != nil {
			return errLogicalScope
		}
		_, _ = digest.Write(shape)
		_, _ = digest.Write([]byte{'\n'})
	}
	sql := "SELECT * FROM " + relation
	if order != "" {
		sql += " ORDER BY " + order
	}
	sql += " LIMIT " + strconv.Itoa(limit)
	_, err := runRawSelect(ctx, conn, sql, nil, rawReadCallbacks{
		Begin: func(columns []protocol.Column) error {
			if len(columns) != len(table.Columns) {
				return errLogicalProof
			}
			for i, column := range columns {
				if column.Name != table.Columns[i].Name || column.NativeType != table.Columns[i].storageType() {
					return errLogicalProof
				}
			}
			return nil
		},
		ReceiveChunk: func(chunk rawChunk) error {
			for i := uint64(0); i < chunk.RowCount(); i++ {
				if err := ctx.Err(); err != nil {
					return err
				}
				if witness.rows == logicalMaxRows {
					return errLogicalScope
				}
				row, err := chunk.Row(i)
				if err != nil {
					return err
				}
				for _, index := range keyIndexes {
					if row[index].Kind == "null" || row[index].Value == nil {
						return errLogicalProof
					}
				}
				encoded, err := json.Marshal(row)
				if err != nil || len(encoded)+1 > logicalMaxBytes-witness.bytes {
					return errLogicalScope
				}
				if table.Keyless {
					rowHashes = append(rowHashes, sha256.Sum256(encoded))
				} else {
					_, _ = digest.Write(encoded)
					_, _ = digest.Write([]byte{'\n'})
				}
				witness.bytes += len(encoded) + 1
				witness.rows++
				table.RowCount++
			}
			return nil
		},
	})
	if err != nil {
		return err
	}
	// A Parquet reader may return rows in a different order. Sorting the
	// fixed-width row digests retains every duplicate within the row budget.
	slices.SortFunc(rowHashes, func(a, b [sha256.Size]byte) int { return bytes.Compare(a[:], b[:]) })
	for _, row := range rowHashes {
		_, _ = digest.Write(row[:])
	}
	table.Rows = hex.EncodeToString(digest.Sum(nil))
	return nil
}

func (w logicalWitness) writeReviewedScripts(directoryFD int) error {
	var schema, load strings.Builder
	ordered, err := logicalLoadOrder(w.tables)
	if err != nil {
		return err
	}
	for _, sql := range w.objects.beforeTables() {
		schema.WriteString(sql + ";\n")
	}
	for _, table := range ordered {
		var artifact unix.Stat_t
		if unix.Fstatat(directoryFD, table.Name+".parquet", &artifact, unix.AT_SYMLINK_NOFOLLOW) != nil || artifact.Mode&unix.S_IFMT != unix.S_IFREG {
			return errLogicalProof
		}
		for _, sql := range table.logicalSchemaSQL() {
			schema.WriteString(sql + ";\n")
		}
		load.WriteString(table.copyLogicalParquetSQL(table.Name+".parquet") + ";\n")
	}
	for _, sql := range w.objects.afterTables() {
		schema.WriteString(sql + ";\n")
	}
	for _, script := range []struct{ name, text string }{{"schema.sql", schema.String()}, {"load.sql", load.String()}} {
		temporary := script.name + ".reviewed"
		if err := writePrivateLogicalFile(directoryFD, temporary, []byte(script.text)); err != nil {
			return err
		}
		if err := unix.Renameat(directoryFD, temporary, directoryFD, script.name); err != nil {
			_ = unix.Unlinkat(directoryFD, temporary, 0)
			return errOwnedLogicalBackup
		}
	}
	return nil
}

func (table logicalTable) createLogicalTableSQL() string {
	keys := table.keyColumns()
	definitions := make([]string, 0, len(table.Columns)+1)
	for _, column := range table.Columns {
		native := column.Type
		if native == "ENUM" {
			native = logicalEnumSQL(column.Labels)
		}
		definition := quoteCatalogIdentifier(column.Name) + " " + native
		if column.Generated != nil {
			definition += " GENERATED ALWAYS AS (" + column.Generated.sql() + ")"
		}
		if column.Default != nil {
			definition += " DEFAULT " + column.Default.sql(native)
		}
		key := slices.Contains(keys, column.Name)
		if key && len(keys) == 1 {
			definition += " PRIMARY KEY"
		} else if !key && !column.Nullable {
			definition += " NOT NULL"
		}
		definitions = append(definitions, definition)
	}
	if len(keys) > 1 {
		definitions = append(definitions, "PRIMARY KEY "+logicalKeySQL(keys))
	}
	for _, unique := range table.UniqueKeys {
		definitions = append(definitions, "UNIQUE "+logicalKeySQL(unique))
	}
	for _, key := range table.ForeignKeys {
		definitions = append(definitions, "FOREIGN KEY "+logicalKeySQL(key.Columns)+" REFERENCES "+
			quoteCatalogIdentifier(key.ReferenceTable)+" "+logicalKeySQL(key.ReferenceColumns))
	}
	return "CREATE TABLE main." + quoteCatalogIdentifier(table.Name) + " (" + strings.Join(definitions, ", ") + ")"
}

func (table logicalTable) copyLogicalParquetSQL(path string) string {
	return "COPY main." + quoteCatalogIdentifier(table.Name) + " FROM " + logicalLiteral(path) + " (FORMAT 'PARQUET')"
}
