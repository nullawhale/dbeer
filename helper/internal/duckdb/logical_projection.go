//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"slices"
	"strings"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

func (c logicalColumn) storageType() string {
	if c.Type == "ENUM" {
		return "VARCHAR"
	}
	return c.Type
}

// An EXPORT omits generated columns. Before adding those columns back for
// the row proof, verify all physical Parquet names, native types and order.
func (t logicalTable) parquetRelation(ctx context.Context, conn db.Connection, relation string) (string, error) {
	if !slices.ContainsFunc(t.Columns, func(c logicalColumn) bool { return c.Generated != nil }) {
		return relation, nil
	}
	_, err := runRawSelect(ctx, conn, "SELECT * FROM "+relation+" LIMIT 0", nil, rawReadCallbacks{
		Begin: func(columns []protocol.Column) error {
			i := 0
			for _, c := range t.Columns {
				if c.Generated != nil {
					continue
				}
				if i >= len(columns) || columns[i].Name != c.Name || columns[i].NativeType != c.storageType() {
					return errLogicalProof
				}
				i++
			}
			if i != len(columns) {
				return errLogicalProof
			}
			return nil
		},
		ReceiveChunk: func(chunk rawChunk) error { return errLogicalProof },
	})
	if err != nil {
		return "", err
	}
	return t.projectedRelation(relation, true), nil
}

func (t logicalTable) projectedRelation(relation string, parquet bool) string {
	parts := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		name := quoteCatalogIdentifier(c.Name)
		parts[i] = name
		if c.Type == "ENUM" {
			parts[i] = "CAST(" + name + " AS VARCHAR) AS " + name
		}
		if parquet && c.Generated != nil {
			parts[i] = "CAST(" + c.Generated.sql() + " AS " + c.Type + ") AS " + name
		}
	}
	return "(SELECT " + strings.Join(parts, ", ") + " FROM " + relation + ")"
}
