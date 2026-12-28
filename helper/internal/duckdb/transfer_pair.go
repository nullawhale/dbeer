//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"strings"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/protocol"
)

type transferPairFiles struct {
	SourcePath, TargetPath string
	Source, Target         transferFileRevision
}

// Neither side may own the other file, an alias of it, or one of its
// recovery files. inspectFile also refuses nonlocal files and hard links.
func inspectTransferPair(source, target string) (transferPairFiles, error) {
	var files transferPairFiles
	a, left, err := inspectFile(source)
	if err != nil || !cleanTransferFile(a) {
		return files, dt.ErrChanged
	}
	b, right, err := inspectFile(target)
	if err != nil || !cleanTransferFile(b) || left == right || strings.EqualFold(a, b) {
		return files, dt.ErrChanged
	}
	for _, extension := range []string{backupWAL, backupCheckpoint} {
		if strings.EqualFold(a+extension, b) || strings.EqualFold(b+extension, a) {
			return files, dt.ErrChanged
		}
	}
	files.SourcePath, files.TargetPath = a, b
	files.Source, err = transferRevision(a, false)
	if err != nil || files.Source.Device != left.device || files.Source.Inode != left.inode {
		return files, dt.ErrChanged
	}
	files.Target, err = transferRevision(b, false)
	if err != nil || files.Target.Device != right.device || files.Target.Inode != right.inode {
		return files, dt.ErrChanged
	}
	return files, nil
}

func checkTransferPairSource(ctx context.Context, selected string) error {
	if target := dt.DuckDBTransferDestination(ctx); target != "" {
		_, err := inspectTransferPair(selected, target)
		return err
	}
	return nil
}

func (s *Session) plainTransferPairTypes(ctx context.Context) bool {
	_, shape, err := s.catalogQuery(ctx, `SELECT system.main.current_setting('default_collation') = ''
		AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_types() d
			WHERE d.database_name = system.main.current_database() AND NOT d.internal)`)
	return err == nil && len(shape) == 1 && len(shape[0]) == 1 && shape[0][0] == true
}

func (s *Session) transferPairDescription(ctx context.Context, target, schema, table string, main, wal transferFileRevision, rows [][]any) (dt.Description, error) {
	var description dt.Description
	files, err := inspectTransferPair(s.selected, target)
	if err != nil || files.Source != main || files.SourcePath != s.resolved || wal != (transferFileRevision{}) {
		return description, dt.ErrChanged
	}
	if len(rows) == 0 || len(rows) > protocol.MaxDuckDBTransferTargetColumns {
		return description, dt.ErrInvalid
	}
	if ddl, _ := rows[0][6].(string); !duckDBPlainScalarDefinition(ddl) || !s.plainTransferPairTypes(ctx) {
		return description, dt.ErrInvalid
	}
	for i, row := range rows {
		native := row[9].(string)
		column := protocol.TransferColumn{SourceIndex: i, Name: row[7].(string), Nullable: row[10].(bool)}
		switch native {
		case "INTEGER", "BIGINT":
			column.Type, column.DuckDBInteger32 = "integer", native == "INTEGER"
		case "BOOLEAN":
			column.Type = "boolean"
		case "VARCHAR":
			column.Type = "text"
		case "BLOB":
			column.Type = "binary"
		default:
			if p, scale, ok := transferDecimal(native); ok {
				column.Type, column.Precision, column.Scale = "decimal", p, scale
			} else {
				column.Type = protocol.DuckDBTransferKind(native)
			}
		}
		if !column.ValidDuckDBTarget() || column.DuckDBNativeType() != native {
			return dt.Description{}, dt.ErrInvalid
		}
		description.Columns = append(description.Columns, column)
	}
	description.Digest = dt.Digest([]any{"duckdb-transfer-file-pair-v1", s.selected, target, schema, table, files, rows, description.Columns})
	description.Notices = []string{"Copy every column in source order between distinct DuckDB files. Apply reads the source again and checks both files. A pending WAL on either file blocks the copy."}
	return description, nil
}
