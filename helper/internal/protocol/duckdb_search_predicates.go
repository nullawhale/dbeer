package protocol

import (
	"unicode/utf8"

	"dbeer/helper/internal/duckscalar"
)

// Both range endpoints must bind to the same stored column. The half-open
// form denotes exactly one binary UTF-8 prefix, never an arbitrary expression.
func (expression CatalogFilterExpression) DuckDBSearchBounds() (*CatalogFilter, *CatalogFilter) {
	if expression.Kind == "condition" {
		return expression.Condition, nil
	}
	if expression.Kind != "and" || len(expression.Children) != 2 {
		return nil, nil
	}
	left, right := expression.Children[0].Condition, expression.Children[1].Condition
	if left == nil || right == nil || left.Column != right.Column || left.Operator != "gte" ||
		left.Value == nil || right.Value == nil || len(*left.Value) > 4096 || len(*right.Value) > 4096 {
		return nil, nil
	}
	switch right.Operator {
	case "lte":
		return left, right
	case "lt":
		prefix := *left.Value
		for prefix != "" {
			last, size := utf8.DecodeLastRuneInString(prefix)
			prefix = prefix[:len(prefix)-size]
			if last == utf8.MaxRune {
				continue
			}
			next := last + 1
			if next == 0xd800 {
				next = 0xe000
			}
			if prefix+string(next) == *right.Value {
				return left, right
			}
			break
		}
	}
	return nil, nil
}

func DuckDBSearchKind(t string) string {
	switch t {
	case "BOOLEAN":
		return "boolean"
	case "UTINYINT", "USMALLINT", "UINTEGER", "UBIGINT", "HUGEINT", "UHUGEINT":
		return "integer"
	case "DATE", "TIME", "TIME_NS", "TIMESTAMP_S", "TIMESTAMP_MS", "TIMESTAMP", "TIMESTAMP_NS":
		return "native"
	}
	return ""
}

// Normalize only insignificant fractional zeros. Reject any input that could
// round, wrap, use an implicit time zone or change the value during a cast.
func DuckDBSearchOperand(t, value string) (string, bool) {
	if DuckDBSearchKind(t) == "" {
		return "", false
	}
	return duckscalar.Canonical(t, value)
}
