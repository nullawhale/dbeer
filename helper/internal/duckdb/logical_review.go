//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
)

var errLogicalScope = adapter.ErrDuckDBLogicalScope
var errLogicalProof = errors.New("The private DuckDB restore could not prove the original catalog and exact rows.")

const readLogicalScope = `WITH selected AS (SELECT system.main.current_database() AS name)
	SELECT NOT (
		EXISTS (SELECT 1 FROM system.main.duckdb_databases() d, selected s WHERE d.database_name=s.name
		        AND (d.comment IS NOT NULL OR system.main.len(system.main.map_keys(d.tags)) IS DISTINCT FROM 1
		             OR system.main.map_extract_value(d.tags, 'storage_version') IS DISTINCT FROM 'v2.0.0+')) OR
		EXISTS (SELECT 1 FROM system.main.duckdb_schemas() d, selected s WHERE d.database_name=s.name
		        AND (d.schema_name<>'main' OR d.comment IS NOT NULL OR system.main.len(system.main.map_keys(d.tags)) <> 0)) OR
		EXISTS (SELECT 1 FROM system.main.duckdb_views() d, selected s WHERE d.database_name=s.name AND NOT d.internal) OR
		EXISTS (SELECT 1 FROM system.main.duckdb_functions() d, selected s WHERE d.database_name=s.name AND NOT d.internal) OR
		EXISTS (SELECT 1 FROM system.main.duckdb_types() d, selected s WHERE d.database_name=s.name AND NOT d.internal) OR
		EXISTS (SELECT 1 FROM system.main.duckdb_sequences() d, selected s WHERE d.database_name=s.name) OR
		EXISTS (SELECT 1 FROM system.main.duckdb_indexes() d, selected s WHERE d.database_name=s.name) OR
		EXISTS (SELECT 1 FROM system.main.duckdb_tables() d, selected s WHERE d.database_name=s.name
		        AND NOT d.internal AND (d.comment IS NOT NULL OR system.main.len(system.main.map_keys(d.tags)) <> 0)))`

const readLogicalTables = `SELECT table_name, table_oid, sql
	FROM system.main.duckdb_tables()
	WHERE database_name=system.main.current_database() AND schema_name='main' AND NOT internal AND NOT temporary
	ORDER BY table_name LIMIT 9`

const readLogicalColumns = `SELECT column_name, data_type, is_nullable,
	column_default IS NULL AND NOT is_generated AND comment IS NULL
	FROM system.main.duckdb_columns()
	WHERE database_name=system.main.current_database() AND table_oid=? AND NOT internal
	ORDER BY column_index LIMIT 17`

const readLogicalConstraints = `SELECT constraint_type, system.main.len(constraint_column_names),
	system.main.array_extract(constraint_column_names, 1)
	FROM system.main.duckdb_constraints()
	WHERE database_name=system.main.current_database() AND table_oid=? LIMIT 18`

type logicalColumn struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
}

type logicalTable struct {
	Name       string          `json:"name"`
	Columns    []logicalColumn `json:"columns"`
	PrimaryKey string          `json:"primaryKey"`
	RowCount   int             `json:"rowCount"`
	Rows       string          `json:"rowsSHA256"`
	definition string
}

type logicalWitness struct {
	tables []logicalTable
	rows   int
	bytes  int
}

func logicalScalar(nativeType string) bool {
	switch nativeType {
	case "BIGINT", "BLOB", "VARCHAR":
		return true
	}
	if !strings.HasPrefix(nativeType, "DECIMAL(") || !strings.HasSuffix(nativeType, ")") {
		return false
	}
	parts := strings.Split(nativeType[8:len(nativeType)-1], ",")
	if len(parts) != 2 {
		return false
	}
	width, widthErr := strconv.Atoi(parts[0])
	scale, scaleErr := strconv.Atoi(parts[1])
	return widthErr == nil && scaleErr == nil && width >= 1 && width <= 38 && scale >= 0 && scale <= width &&
		fmt.Sprintf("DECIMAL(%d,%d)", width, scale) == nativeType
}

func reviewedLogicalCatalog(ctx context.Context, conn db.Connection) (logicalWitness, error) {
	witness := logicalWitness{}
	owner := &Session{conn: conn}
	_, scope, err := owner.catalogQuery(ctx, readLogicalScope)
	if err != nil {
		return witness, err
	}
	if len(scope) != 1 || scope[0][0] != true {
		return witness, errLogicalScope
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
		if !nameOK || !oidOK || !definitionOK || !protocol.DuckDBLogicalIdentifier(name) || len(definition) > 16<<10 {
			return witness, errLogicalScope
		}
		table := logicalTable{Name: name, definition: definition}
		if err := table.reviewColumns(ctx, owner, oid); err != nil {
			return witness, err
		}
		if err := table.reviewRows(ctx, owner.conn, &witness); err != nil {
			return witness, err
		}
		witness.tables = append(witness.tables, table)
	}
	return witness, nil
}

func (table *logicalTable) reviewColumns(ctx context.Context, owner *Session, oid int64) error {
	_, constraints, err := owner.catalogQuery(ctx, readLogicalConstraints, oid)
	if err != nil {
		return err
	}
	if len(constraints) == 0 || len(constraints) > logicalMaxColumns+1 {
		return errLogicalScope
	}
	notNull := make(map[string]bool)
	for _, constraint := range constraints {
		column, ok := constraint[2].(string)
		if !ok || constraint[1] != int64(1) {
			return errLogicalScope
		}
		switch constraint[0] {
		case "PRIMARY KEY":
			if table.PrimaryKey != "" {
				return errLogicalScope
			}
			table.PrimaryKey = column
		case "NOT NULL":
			notNull[column] = true
		default:
			return errLogicalScope
		}
	}
	_, rows, err := owner.catalogQuery(ctx, readLogicalColumns, oid)
	if err != nil {
		return err
	}
	if len(rows) == 0 || len(rows) > logicalMaxColumns {
		return errLogicalScope
	}
	primary := false
	for _, row := range rows {
		name, nameOK := row[0].(string)
		nativeType, typeOK := row[1].(string)
		nullable, nullOK := row[2].(bool)
		if !nameOK || !typeOK || !nullOK || nullable == notNull[name] || row[3] != true || !protocol.DuckDBLogicalIdentifier(name) || !logicalScalar(nativeType) {
			return errLogicalScope
		}
		if name == table.PrimaryKey {
			if nullable || nativeType != "BIGINT" {
				return errLogicalScope
			}
			primary = true
		}
		table.Columns = append(table.Columns, logicalColumn{name, nativeType, nullable})
	}
	if !primary {
		return errLogicalScope
	}
	return nil
}

func (table *logicalTable) reviewRows(ctx context.Context, conn db.Connection, witness *logicalWitness) error {
	return table.reviewRowsFrom(ctx, conn, witness, "main."+quoteCatalogIdentifier(table.Name), logicalMaxRows-witness.rows+1)
}

func (table *logicalTable) reviewRowsFrom(ctx context.Context, conn db.Connection, witness *logicalWitness, relation string, limit int) error {
	digest := sha256.New()
	sql := "SELECT * FROM " + relation + " ORDER BY " + quoteCatalogIdentifier(table.PrimaryKey) + " LIMIT " + strconv.Itoa(limit)
	_, err := runRawSelect(ctx, conn, sql, nil, rawReadCallbacks{
		Begin: func(columns []protocol.Column) error {
			if len(columns) != len(table.Columns) {
				return errLogicalProof
			}
			for i, column := range columns {
				if column.Name != table.Columns[i].Name || column.NativeType != table.Columns[i].Type {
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
				encoded, err := json.Marshal(row)
				if err != nil || len(encoded)+1 > logicalMaxBytes-witness.bytes {
					return errLogicalScope
				}
				_, _ = digest.Write(encoded)
				_, _ = digest.Write([]byte{'\n'})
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
	table.Rows = hex.EncodeToString(digest.Sum(nil))
	return nil
}

func (w logicalWitness) writeReviewedScripts(directoryFD int) error {
	var schema, load strings.Builder
	for _, table := range w.tables {
		var artifact unix.Stat_t
		if unix.Fstatat(directoryFD, table.Name+".parquet", &artifact, unix.AT_SYMLINK_NOFOLLOW) != nil || artifact.Mode&unix.S_IFMT != unix.S_IFREG {
			return errLogicalProof
		}
		schema.WriteString(table.createLogicalTableSQL() + ";\n")
		load.WriteString(table.copyLogicalParquetSQL(table.Name+".parquet") + ";\n")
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
	definitions := make([]string, 0, len(table.Columns))
	for _, column := range table.Columns {
		definition := quoteCatalogIdentifier(column.Name) + " " + column.Type
		if column.Name == table.PrimaryKey {
			definition += " PRIMARY KEY"
		} else if !column.Nullable {
			definition += " NOT NULL"
		}
		definitions = append(definitions, definition)
	}
	return "CREATE TABLE main." + quoteCatalogIdentifier(table.Name) + " (" + strings.Join(definitions, ", ") + ")"
}

func (table logicalTable) copyLogicalParquetSQL(path string) string {
	return "COPY main." + quoteCatalogIdentifier(table.Name) + " FROM " + logicalLiteral(path) + " (FORMAT 'PARQUET')"
}
