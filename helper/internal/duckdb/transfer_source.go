//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/protocol"
)

const transferColumns = visibleCatalogRelations + `, target AS (
	SELECT database_name, database_oid, schema_name, schema_oid, name, oid, sql FROM visible_relations
	WHERE schema_name = ? AND name = ? AND kind = 'table'
)
	SELECT t.database_name, t.database_oid, t.schema_name, t.schema_oid, t.name, t.oid, t.sql,
	       c.column_name, c.column_index::BIGINT, c.data_type, c.is_nullable, c.is_generated
	FROM target t JOIN system.main.duckdb_columns() c
	  ON t.database_oid = c.database_oid AND t.schema_oid = c.schema_oid AND t.oid = c.table_oid
	WHERE NOT c.internal ORDER BY c.column_index LIMIT 257`

type transferFileRevision struct {
	Device           int32
	Inode            uint64
	Size             int64
	Created, Changed syscall.Timespec
	Modified         syscall.Timespec
}

// Only stat the existing paths. Opening and then closing another descriptor
// for the original inode can release the driver's process-owned file lock.
func transferRevision(path string, optional bool) (transferFileRevision, error) {
	info, err := os.Lstat(path)
	if optional && os.IsNotExist(err) {
		return transferFileRevision{}, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return transferFileRevision{}, dt.ErrChanged
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return transferFileRevision{}, dt.ErrChanged
	}
	return transferFileRevision{Device: stat.Dev, Inode: stat.Ino, Size: stat.Size,
		Created: stat.Birthtimespec, Changed: stat.Ctimespec, Modified: stat.Mtimespec}, nil
}

func (s *Session) transferRevision() (main, wal transferFileRevision, err error) {
	if !s.sameFile() {
		return main, wal, dt.ErrChanged
	}
	main, err = transferRevision(s.resolved, false)
	if err != nil || main.Device != s.identity.device || main.Inode != s.identity.inode {
		return main, wal, dt.ErrChanged
	}
	wal, err = transferRevision(s.resolved+".wal", true)
	return main, wal, err
}

func (s *Session) TransferDescribe(ctx context.Context, schema, table string) (dt.Description, error) {
	return s.transferSourceRead(ctx, schema, table, "", nil)
}

func (s *Session) TransferCapture(ctx context.Context, schema, table, digest string, consume func([]protocol.CellValue) error) (dt.Description, error) {
	if digest == "" || consume == nil {
		return dt.Description{}, dt.ErrInvalid
	}
	return s.transferSourceRead(ctx, schema, table, digest, consume)
}

func validTransferName(name string) bool {
	return name != "" && len(name) <= 1024 && utf8.ValidString(name) && !strings.ContainsRune(name, 0)
}

func (s *Session) transferSourceRead(ctx context.Context, schema, table, digest string, consume func([]protocol.CellValue) error) (description dt.Description, err error) {
	if !validTransferName(schema) || !validTransferName(table) {
		return description, dt.ErrInvalid
	}
	err = s.withTableReadSnapshot(ctx, func(main, wal transferFileRevision) error {
		rows, observed, err := s.transferDescription(ctx, schema, table, main, wal)
		description = observed
		if err != nil || digest == "" {
			return err
		}
		if description.Digest != digest {
			return dt.ErrChanged
		}
		return s.captureTransferRows(ctx, schema, table, rows, description.Columns, consume)
	})
	return description, err
}

func (s *Session) withTableReadSnapshot(ctx context.Context, read func(main, wal transferFileRevision) error) (err error) {
	if s.conn.Ptr == nil || !s.transferSourceVerified || s.readOnlyActive {
		return dt.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !runReadTransactionCommand(ctx, s.conn, "BEGIN TRANSACTION READ ONLY") {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return dt.ErrInvalid
	}
	s.readOnlyActive = true
	defer func() {
		s.readOnlyActive = false
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if !runReadTransactionCommand(cleanup, s.conn, "ROLLBACK") {
			s.Close()
			if err == nil {
				err = dt.ErrInvalid
			}
		}
	}()
	main, wal, err := s.transferRevision()
	if err != nil {
		return err
	}
	err = read(main, wal)
	afterMain, afterWAL, revised := s.transferRevision()
	if revised != nil || main != afterMain || wal != afterWAL {
		return dt.ErrChanged
	}
	if err == nil {
		return ctx.Err()
	}
	return err
}

func (s *Session) transferDescription(ctx context.Context, schema, table string, main, wal transferFileRevision) ([][]any, dt.Description, error) {
	var description dt.Description
	_, rows, err := s.catalogQuery(ctx, transferColumns, schema, table)
	if err != nil {
		return nil, description, err
	}
	if len(rows) == 0 || len(rows) > protocol.MaxTransferColumns {
		return nil, description, dt.ErrInvalid
	}
	if name, ok := rows[0][0].(string); !ok || !validTransferName(name) || rows[0][2] != schema || rows[0][4] != table || rows[0][6] == nil {
		return nil, description, dt.ErrInvalid
	}
	seen := make(map[string]bool, len(rows))
	for i, row := range rows {
		for field := range 7 {
			if row[field] != rows[0][field] {
				return nil, description, dt.ErrInvalid
			}
		}
		name, named := row[7].(string)
		native, typed := row[9].(string)
		nullable, witnessed := row[10].(bool)
		if !named || !validTransferName(name) || seen[name] || !typed || !witnessed || row[8] != int64(i+1) || row[11] != false {
			return nil, description, dt.ErrInvalid
		}
		column := protocol.TransferColumn{SourceIndex: i, Name: name, Nullable: nullable}
		switch native {
		case "BIGINT":
			column.Type = "integer"
		case "VARCHAR":
			column.Type = "text"
		case "BLOB":
			column.Type = "binary"
		default:
			precision, scale, ok := transferDecimal(native)
			if !ok {
				return nil, description, dt.ErrInvalid
			}
			column.Type, column.Precision, column.Scale = "decimal", precision, scale
		}
		if !column.Valid() {
			return nil, description, dt.ErrInvalid
		}
		seen[name] = true
		description.Columns = append(description.Columns, column)
	}
	description.Digest = dt.Digest([]any{"duckdb-transfer-source-v1", s.selected, s.resolved, main, wal, rows})
	description.Notices = []string{"Copies the reviewed DuckDB row snapshot from the selected persistent table. The original file stays read-only."}
	return rows, description, nil
}

func transferDecimal(native string) (precision, scale int, ok bool) {
	if !strings.HasPrefix(native, "DECIMAL(") || !strings.HasSuffix(native, ")") {
		return 0, 0, false
	}
	left, right, found := strings.Cut(native[8:len(native)-1], ",")
	precision, first := strconv.Atoi(left)
	scale, second := strconv.Atoi(right)
	return precision, scale, found && first == nil && second == nil && precision >= 1 && precision <= 38 && scale >= 0 && scale <= precision
}

type tableReadColumn struct{ name, nativeType string }

func (s *Session) captureTransferRows(ctx context.Context, schema, table string, metadata [][]any, columns []protocol.TransferColumn, consume func([]protocol.CellValue) error) error {
	shape := make([]tableReadColumn, len(columns))
	for i, column := range columns {
		shape[i] = tableReadColumn{column.Name, metadata[i][9].(string)}
	}
	relation := catalogRelation{database: metadata[0][0].(string)}
	query := tableReadSQL(relation, schema, table, shape)
	return s.readTableRows(ctx, query, shape, func(row []protocol.NativeValue) error {
		cells := make([]protocol.CellValue, len(row))
		for j, value := range row {
			kind := "text"
			if value.Kind == "null" {
				kind = "null"
			} else if columns[j].Type == "binary" {
				kind = "binary"
			}
			cells[j] = protocol.CellValue{Kind: kind, Value: value.Value}
		}
		return consume(cells)
	})
}

func tableReadSQL(relation catalogRelation, schema, table string, shape []tableReadColumn) string {
	names := make([]string, len(shape))
	for i, column := range shape {
		names[i] = quoteCatalogIdentifier(column.name)
	}
	return "SELECT " + strings.Join(names, ", ") + " FROM " + relation.name(schema, table, true)
}

func (s *Session) readTableRows(ctx context.Context, query string, shape []tableReadColumn, consume func([]protocol.NativeValue) error) error {
	receipt, err := runRawSelect(ctx, s.conn, query, nil, rawReadCallbacks{
		Begin: func(columns []protocol.Column) error {
			if len(columns) != len(shape) {
				return dt.ErrChanged
			}
			for i, column := range columns {
				if column.Index != i || column.Engine != "duckdb" || column.Name != shape[i].name || column.NativeType != shape[i].nativeType {
					return dt.ErrChanged
				}
			}
			return nil
		},
		ReceiveChunk: func(chunk rawChunk) error {
			for i := uint64(0); i < chunk.RowCount(); i++ {
				if err := ctx.Err(); err != nil {
					return err
				}
				row, err := chunk.Row(i)
				if err != nil {
					return err
				}
				if err := consume(row); err != nil {
					return err
				}
			}
			return nil
		},
	})
	if err == nil && receipt.Terminal != rawTerminalEOF {
		return dt.ErrInvalid
	}
	return err
}
