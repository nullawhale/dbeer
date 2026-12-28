//go:build cgo && darwin && arm64

package duckdb

import "dbeer/helper/internal/protocol"

func (s *Session) SupportsDuckDBValueSearch() bool {
	return s.valueSearch && s.SupportsDuckDBBrowseFilters() && !s.managedWrites
}

func (s *Session) SupportsDuckDBSearchPredicates() bool {
	return s.searchPredicates && s.SupportsDuckDBBrowseFilters() && !s.managedWrites
}

func (s *Session) SupportsDuckDBSearchRelations() bool {
	return s.searchRelations && s.scalarSearchMatches && s.SupportsDuckDBSearchPredicates() && s.SupportsDuckDBSearchMatchOpen()
}

func duckDBSearchCondition(condition protocol.CatalogFilter, nativeType string, interval bool) (string, any, error) {
	kind := protocol.DuckDBSearchKind(nativeType)
	if kind == "" {
		return duckDBBrowseCondition(condition, nativeType)
	}
	column := quoteCatalogIdentifier(condition.Column)
	if !condition.Valid() || condition.NativeValue != nil || condition.SQLiteValue != nil {
		return "", nil, errDuckDBBrowseFilter
	}
	if condition.Operator == "isNull" && !interval {
		return column + " IS NULL", nil, nil
	}
	operator := map[string]string{"eq": "=", "gte": ">=", "lte": "<="}[condition.Operator]
	if operator == "" || condition.Value == nil || (condition.Operator != "eq" && (!interval || kind == "boolean")) {
		return "", nil, errDuckDBBrowseFilter
	}
	value, ok := protocol.DuckDBSearchOperand(nativeType, *condition.Value)
	if !ok {
		return "", nil, errDuckDBBrowseFilter
	}
	// The type comes only from the closed native name list in DuckDBSearchKind.
	return column + " " + operator + " CAST(? AS " + nativeType + ")", value, nil
}

func duckDBSearchInterval(lower, upper protocol.CatalogFilter, nativeType string) (string, []any, error) {
	if upper.Operator == "lt" {
		if nativeType != "VARCHAR" {
			return "", nil, errDuckDBBrowseFilter
		}
		column := quoteCatalogIdentifier(lower.Column) + ` COLLATE "binary"`
		return "(" + column + " >= ? AND " + column + " < ?)", []any{*lower.Value, *upper.Value}, nil
	}
	left, a, err := duckDBSearchCondition(lower, nativeType, true)
	if err != nil {
		return "", nil, err
	}
	right, b, err := duckDBSearchCondition(upper, nativeType, true)
	if err != nil {
		return "", nil, err
	}
	return "(" + left + " AND " + right + ")", []any{a, b}, nil
}
