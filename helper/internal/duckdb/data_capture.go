//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/duckscalar"
	"dbeer/helper/internal/protocol"
	tc "dbeer/helper/internal/tablecapture"
)

type comparisonScope uint8

const (
	comparisonLegacy comparisonScope = iota
	comparisonScalarKeys
	comparisonExtended
	comparisonReviewed
)

const comparisonPrimaryKey = "SELECT constraint_column_indexes[1]::BIGINT FROM system.main.duckdb_constraints()" +
	" WHERE database_name=? AND schema_oid=? AND table_oid=? AND constraint_type='PRIMARY KEY'" +
	" AND system.main.len(constraint_column_indexes)=1"

func (s *Session) DescribeTable(ctx context.Context, table tc.Table) (tc.Descriptor, error) {
	return s.describeDataComparison(ctx, table, comparisonLegacy)
}

func (s *Session) DescribeTableScalarKeys(ctx context.Context, table tc.Table) (tc.Descriptor, error) {
	return s.describeDataComparison(ctx, table, comparisonScalarKeys)
}

func (s *Session) DescribeTableExtended(ctx context.Context, table tc.Table) (tc.Descriptor, error) {
	return s.describeDataComparison(ctx, table, comparisonExtended)
}

func (s *Session) describeDataComparison(ctx context.Context, table tc.Table, scope comparisonScope) (d tc.Descriptor, err error) {
	if !table.Valid() {
		return d, tc.ErrInvalid
	}
	err = s.withTableReadSnapshot(ctx, func(main, wal transferFileRevision) error {
		var e error
		d, _, e = s.describeComparisonSnapshot(ctx, table, main, wal, scope)
		return e
	})
	return d, comparisonReadError(err)
}

func (s *Session) describeComparisonSnapshot(ctx context.Context, table tc.Table, main, wal transferFileRevision,
	scope comparisonScope) (tc.Descriptor, catalogRelation, error) {
	if scope >= comparisonScalarKeys {
		return s.describeScalarComparisonTable(ctx, table, main, wal, scope)
	}
	return s.describeComparisonTable(ctx, table, main, wal)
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
		// Keep the legacy comparison contract independent of additional
		// transfer mappings, even for non-key columns.
		if c.Type == "boolean" || c.Type == "integer" && nativeType != "BIGINT" {
			return tc.Descriptor{}, catalogRelation{}, tc.ErrUnsupported
		}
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

func (s *Session) CaptureTable(ctx context.Context, spec tc.Spec, sink tc.Sink) (tc.Descriptor, tc.Outcome, error) {
	return s.captureComparisonTable(ctx, spec, sink, comparisonLegacy)
}

func (s *Session) CaptureTableScalarKeys(ctx context.Context, spec tc.Spec, sink tc.Sink) (tc.Descriptor, tc.Outcome, error) {
	return s.captureComparisonTable(ctx, spec, sink, comparisonScalarKeys)
}

func (s *Session) CaptureTableExtended(ctx context.Context, spec tc.Spec, sink tc.Sink) (tc.Descriptor, tc.Outcome, error) {
	return s.captureComparisonTable(ctx, spec, sink, comparisonExtended)
}

func (s *Session) captureComparisonTable(ctx context.Context, spec tc.Spec, sink tc.Sink, scope comparisonScope) (d tc.Descriptor, out tc.Outcome, err error) {
	out = tc.Outcome{Engine: "duckdb", Table: spec.Table, ReadLimit: spec.ReadLimit,
		Consistency: "repeatableRead", Rendering: "duckdbNativeScalarV1",
		StartedAt: time.Now().UTC().Format(time.RFC3339Nano), PartialReasons: []string{}}
	defer func() {
		out.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		out.DescriptorDigest = d.Digest
	}()
	if sink == nil || !spec.Table.Valid() || len(spec.Filters) != 0 || len(spec.Keys) == 0 ||
		len(spec.Keys) > protocol.MaxDuckDBDataComparisonKeys || scope == comparisonLegacy && len(spec.Keys) != 1 {
		return d, out, tc.ErrInvalid
	}
	err = s.withTableReadSnapshot(ctx, func(main, wal transferFileRevision) error {
		var relation catalogRelation
		var e error
		d, relation, e = s.describeComparisonSnapshot(ctx, spec.Table, main, wal, scope)
		if e != nil {
			return e
		}
		return s.readComparisonRows(ctx, d, relation, spec, scope, sink, &out)
	})
	return d, out, comparisonReadError(err)
}

func (s *Session) readComparisonRows(ctx context.Context, d tc.Descriptor, relation catalogRelation, spec tc.Spec,
	scope comparisonScope, sink tc.Sink, out *tc.Outcome) error {
	if e := tc.Validate(d, spec); e != nil {
		return e
	}
	columns := make(map[string]tc.Column, len(d.Columns))
	keyCount := 0
	for _, c := range d.Columns {
		columns[c.Name] = c
		if c.PrimaryKey > 0 {
			keyCount++
		}
	}
	if len(spec.Keys) != keyCount {
		return tc.ErrUnsupported
	}
	order := make([]string, len(spec.Keys))
	for i, key := range spec.Keys {
		column := columns[key]
		if column.PrimaryKey != i+1 {
			return tc.ErrUnsupported
		}
		expression := quoteCatalogIdentifier(key)
		if scope >= comparisonScalarKeys && column.NativeType == "VARCHAR" {
			// Order the exact UTF-8 bytes even when a name resembles a collation.
			expression = "system.main.encode(" + expression + ")"
		}
		order[i] = expression + " ASC"
	}
	shape := make([]tableReadColumn, len(spec.Columns))
	for i, name := range spec.Columns {
		shape[i] = tableReadColumn{name, columns[name].NativeType}
	}
	query := tableReadSQL(relation, spec.Table.Schema, spec.Table.Name, shape) +
		" ORDER BY " + strings.Join(order, ", ") + " LIMIT " + strconv.Itoa(spec.ReadLimit+1)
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
				if native := shape[i].nativeType; duckscalar.Extended(native) {
					if canonical, ok := duckscalar.Canonical(native, *cell.Value); scope < comparisonExtended || !ok || canonical != *cell.Value {
						return tc.ErrUnsupported
					}
				}
				values[i] = cell.Value
			} else if scope >= comparisonScalarKeys && columns[spec.Columns[i]].PrimaryKey > 0 {
				return tc.ErrChanged
			}
		}
		if err := sink.Row(values); err != nil {
			return err
		}
		out.StoredRows++
		return nil
	})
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
