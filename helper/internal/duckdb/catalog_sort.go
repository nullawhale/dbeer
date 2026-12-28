//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"dbeer/helper/internal/duckscalar"
	"dbeer/helper/internal/protocol"
)

const maxDuckDBSortColumns = 8

var errDuckDBBrowseSort = errors.New("Choose up to eight supported stored DuckDB sort columns.")

func (s *Session) SupportsDuckDBBrowseSort() bool {
	return s.conn.Ptr != nil && !s.managedWrites && !s.agentIdentityVerified &&
		!s.transferSourceVerified && !s.valueSearch && s.schemaWatch == nil
}

func (s *Session) catalogBrowseOrder(ctx context.Context, relation catalogRelation, sorts []protocol.CatalogSort) ([]string, error) {
	if len(sorts) == 0 {
		return s.catalogPrimaryKeyOrder(ctx, relation)
	}
	if len(sorts) > maxDuckDBSortColumns {
		return nil, errDuckDBBrowseSort
	}
	_, rows, err := s.catalogQuery(ctx, catalogColumns, relation.args()...)
	if err != nil {
		return nil, err
	}
	keyOrder, err := duckDBCatalogPrimaryKeyOrder(rows)
	if err != nil {
		return nil, err
	}
	stored := make(map[string]string, len(rows))
	for _, row := range rows {
		if row[4] == "" {
			stored[row[0].(string)] = row[1].(string)
		}
	}
	order := make([]string, 0, len(sorts)+len(keyOrder))
	used := make(map[string]bool, len(sorts))
	for _, sort := range sorts {
		if sort.Column == "" || len(sort.Column) > 1024 || !utf8.ValidString(sort.Column) ||
			strings.ContainsRune(sort.Column, 0) || sort.Direction != "asc" && sort.Direction != "desc" {
			return nil, errDuckDBBrowseSort
		}
		nativeType := stored[sort.Column]
		precision, _ := duckDBDecimalFilterType(nativeType)
		column := quoteCatalogIdentifier(sort.Column)
		switch nativeType {
		case "VARCHAR":
			column += ` COLLATE "binary"`
		case "TINYINT", "SMALLINT", "INTEGER", "BIGINT":
		default:
			if precision == 0 && !(s.SupportsDuckDBExactBrowse() && (nativeType == "BLOB" || duckscalar.ValueKind(nativeType) != "")) {
				return nil, errDuckDBBrowseSort
			}
		}
		if used[column] {
			return nil, errDuckDBBrowseSort
		}
		used[column] = true
		order = append(order, column+" "+strings.ToUpper(sort.Direction)+" NULLS LAST")
	}
	for _, key := range keyOrder {
		if !used[key] {
			order = append(order, key)
		}
	}
	return order, nil
}
