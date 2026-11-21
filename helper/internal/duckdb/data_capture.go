//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/protocol"
	tc "dbeer/helper/internal/tablecapture"
)

const comparisonPrimaryKey = "SELECT constraint_column_indexes[1]::BIGINT FROM system.main.duckdb_constraints()" +
	" WHERE database_name=? AND schema_oid=? AND table_oid=? AND constraint_type='PRIMARY KEY'" +
	" AND system.main.len(constraint_column_indexes)=1"

func (s *Session) DescribeTable(ctx context.Context, table tc.Table) (d tc.Descriptor, err error) {
	if !table.Valid() {
		return d, tc.ErrInvalid
	}
	err = s.withTableReadSnapshot(ctx, func(main, wal transferFileRevision) error {
		var e error
		d, _, e = s.describeComparisonTable(ctx, table, main, wal)
		return e
	})
	return d, comparisonReadError(err)
}

func (s *Session) describeComparisonTable(ctx context.Context, table tc.Table, main, wal transferFileRevision) (tc.Descriptor, catalogRelation, error) {
	var d tc.Descriptor
	rows, native, err := s.transferDescription(ctx, table.Schema, table.Name, main, wal)
	if err != nil {
		return d, catalogRelation{}, err
	}
	_, keys, err := s.catalogQuery(ctx, comparisonPrimaryKey, rows[0][0], rows[0][3], rows[0][5])
	if err != nil {
		return d, catalogRelation{}, err
	}
	if len(keys) != 1 || len(keys[0]) != 1 {
		return d, catalogRelation{}, tc.ErrUnsupported
	}
	index, ok := keys[0][0].(int64)
	if !ok || index < 0 || index >= int64(len(native.Columns)) ||
		native.Columns[index].Type != "integer" || native.Columns[index].Nullable {
		return d, catalogRelation{}, tc.ErrUnsupported
	}
	// Bind the original file/WAL revision and table metadata without exporting
	// the local path, native object IDs or source definition into the report.
	definition, err := json.Marshal(native.Digest)
	if err != nil {
		return d, catalogRelation{}, err
	}
	d = tc.Descriptor{Engine: "duckdb", Table: table, Definition: definition}
	for i, c := range native.Columns {
		nativeType := rows[i][9].(string)
		column := tc.Column{Index: i, Name: c.Name, NativeType: nativeType, TypeLabel: nativeType,
			Numeric: c.Type == "integer" || c.Type == "decimal", Nullable: c.Nullable}
		if c.Type == "binary" {
			column.Encoding = "base64"
		}
		if int64(i) == index {
			column.PrimaryKey = 1
		}
		d.Columns = append(d.Columns, column)
	}
	return d, catalogRelation{database: rows[0][0].(string)}, d.Seal()
}

func (s *Session) CaptureTable(ctx context.Context, spec tc.Spec, sink tc.Sink) (d tc.Descriptor, out tc.Outcome, err error) {
	out = tc.Outcome{Engine: "duckdb", Table: spec.Table, ReadLimit: spec.ReadLimit,
		Consistency: "repeatableRead", Rendering: "duckdbNativeScalarV1",
		StartedAt: time.Now().UTC().Format(time.RFC3339Nano), PartialReasons: []string{}}
	defer func() {
		out.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		out.DescriptorDigest = d.Digest
	}()
	if sink == nil || !spec.Table.Valid() || len(spec.Filters) != 0 || len(spec.Keys) != 1 {
		return d, out, tc.ErrInvalid
	}
	err = s.withTableReadSnapshot(ctx, func(main, wal transferFileRevision) error {
		var relation catalogRelation
		var e error
		d, relation, e = s.describeComparisonTable(ctx, spec.Table, main, wal)
		if e != nil {
			return e
		}
		if e = tc.Validate(d, spec); e != nil {
			return e
		}
		columns := make(map[string]tc.Column, len(d.Columns))
		for _, c := range d.Columns {
			columns[c.Name] = c
		}
		if columns[spec.Keys[0]].PrimaryKey != 1 {
			return tc.ErrUnsupported
		}
		shape := make([]tableReadColumn, len(spec.Columns))
		for i, name := range spec.Columns {
			shape[i] = tableReadColumn{name, columns[name].NativeType}
		}
		query := tableReadSQL(relation, spec.Table.Schema, spec.Table.Name, shape) +
			" ORDER BY " + quoteCatalogIdentifier(spec.Keys[0]) + " ASC LIMIT " + strconv.Itoa(spec.ReadLimit+1)
		return s.readTableRows(ctx, query, shape, func(row []protocol.NativeValue) error {
			out.ObservedAtLeast++
			if out.ObservedAtLeast == int64(spec.ReadLimit)+1 {
				out.PartialReasons = append(out.PartialReasons, "readLimit")
				return nil
			}
			if out.ObservedAtLeast > int64(spec.ReadLimit)+1 {
				return tc.ErrUnsupported
			}
			values := make([]*string, len(row))
			for i, cell := range row {
				if cell.Kind != "null" {
					if cell.Value == nil {
						return tc.ErrUnsupported
					}
					values[i] = cell.Value
				}
			}
			if err := sink.Row(values); err != nil {
				return err
			}
			out.StoredRows++
			return nil
		})
	})
	return d, out, comparisonReadError(err)
}

func comparisonReadError(err error) error {
	switch {
	case errors.Is(err, dt.ErrChanged):
		return tc.ErrChanged
	case errors.Is(err, dt.ErrInvalid):
		return tc.ErrUnsupported
	default:
		return err
	}
}
