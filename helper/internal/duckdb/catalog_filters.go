//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"dbeer/helper/internal/duckscalar"
	"dbeer/helper/internal/protocol"
	"github.com/google/uuid"
)

var errDuckDBBrowseFilter = errors.New("This DuckDB filter does not match a supported stored column, comparison or exact value.")

func (s *Session) SupportsDuckDBBrowseFilters() bool {
	return s.conn.Ptr != nil && !s.agentIdentityVerified && s.schemaWatch == nil
}

func (s *Session) compileBrowseFilters(ctx context.Context, relation catalogRelation, root protocol.CatalogFilterExpression, pickerType string, label bool) (string, []any, error) {
	_, rows, err := s.catalogQuery(ctx, catalogColumns, relation.args()...)
	if err != nil {
		return "", nil, err
	}
	columns := make(map[string]string, len(rows))
	for _, row := range rows {
		if row[4] == "" {
			columns[row[0].(string)] = row[1].(string)
		}
	}
	if pickerType == "" && s.SupportsDuckDBSearchPredicates() && !s.SupportsDuckDBExactBrowse() {
		lower, upper := root.DuckDBSearchBounds()
		if s.valueSearch && upper != nil {
			return duckDBSearchInterval(*lower, *upper, columns[lower.Column])
		}
		if lower != nil && upper == nil && protocol.DuckDBSearchKind(columns[lower.Column]) != "" {
			predicate, arg, err := duckDBSearchCondition(*lower, columns[lower.Column], false)
			if arg == nil || err != nil {
				return predicate, nil, err
			}
			return predicate, []any{arg}, nil
		}
	}
	var values []any
	var bytes int
	var compile func(protocol.CatalogFilterExpression) (string, error)
	compile = func(node protocol.CatalogFilterExpression) (string, error) {
		if node.Kind != "condition" {
			children := make([]string, 0, len(node.Children))
			for _, child := range node.Children {
				sql, err := compile(child)
				if err != nil {
					return "", err
				}
				children = append(children, sql)
			}
			return "(" + strings.Join(children, " "+strings.ToUpper(node.Kind)+" ") + ")", nil
		}
		condition := *node.Condition
		if condition.Value != nil {
			bytes += len(*condition.Value)
			if bytes > protocol.DuckDBBrowseFilterValueBytes {
				return "", errDuckDBBrowseFilter
			}
		}
		compileCondition := duckDBBrowseCondition
		if pickerType != "" && (columns[condition.Column] != pickerType || !s.SupportsDuckDBReviewedForeignKey() ||
			condition.Operator != "eq" && !(label && pickerType == "VARCHAR" && condition.Operator == "contains")) {
			return "", errDuckDBBrowseFilter
		}
		if s.SupportsDuckDBExactBrowse() || pickerType != "" {
			compileCondition = exactBrowseCondition
		}
		sql, arg, err := compileCondition(condition, columns[condition.Column])
		if err != nil {
			return "", err
		}
		if arg != nil {
			values = append(values, arg)
		}
		return sql, nil
	}
	sql, err := compile(root)
	return sql, values, err
}

// Never broaden the operand set of relationship, search or write owners.
func (s *Session) SupportsDuckDBExactBrowse() bool {
	return s.SupportsDuckDBBrowseSort() && s.SupportsDuckDBFreshSample()
}

func exactBrowseCondition(condition protocol.CatalogFilter, nativeType string) (string, any, error) {
	if protocol.DuckDBSearchKind(nativeType) == "" {
		return duckDBBrowseCondition(condition, nativeType)
	}
	if !condition.Valid() || condition.NativeValue != nil || condition.SQLiteValue != nil {
		return "", nil, errDuckDBBrowseFilter
	}
	column := quoteCatalogIdentifier(condition.Column)
	switch condition.Operator {
	case "isNull":
		return column + " IS NULL", nil, nil
	case "isNotNull":
		return column + " IS NOT NULL", nil, nil
	}
	op := map[string]string{"eq": "=", "ne": "<>", "lt": "<", "lte": "<=", "gt": ">", "gte": ">="}[condition.Operator]
	if op == "" || condition.Value == nil || nativeType == "BOOLEAN" && op != "=" && op != "<>" {
		return "", nil, errDuckDBBrowseFilter
	}
	value, ok := duckscalar.Canonical(nativeType, *condition.Value)
	if !ok {
		return "", nil, errDuckDBBrowseFilter
	}
	return column + " " + op + " CAST(? AS " + nativeType + ")", value, nil
}

func duckDBBrowseCondition(condition protocol.CatalogFilter, nativeType string) (string, any, error) {
	if condition.SQLiteValue != nil || condition.NativeValue != nil {
		return "", nil, errDuckDBBrowseFilter
	}
	integerBits := map[string]int{"TINYINT": 8, "SMALLINT": 16, "INTEGER": 32, "BIGINT": 64}[nativeType]
	precision, scale := duckDBDecimalFilterType(nativeType)
	if integerBits == 0 && precision == 0 && nativeType != "VARCHAR" && nativeType != "BLOB" && nativeType != "UUID" {
		return "", nil, errDuckDBBrowseFilter
	}
	column := quoteCatalogIdentifier(condition.Column)
	switch condition.Operator {
	case "isNull":
		return column + " IS NULL", nil, nil
	case "isNotNull":
		return column + " IS NOT NULL", nil, nil
	}
	operator := map[string]string{"eq": "=", "ne": "<>", "lt": "<", "lte": "<=", "gt": ">", "gte": ">="}[condition.Operator]
	if condition.Value == nil {
		return "", nil, errDuckDBBrowseFilter
	}
	if condition.Operator == "contains" && nativeType == "VARCHAR" {
		return `system.main.instr(` + column + ` COLLATE "binary", ?) > 0`, *condition.Value, nil
	}
	if operator == "" || (integerBits == 0 && precision == 0 && condition.Operator != "eq" && condition.Operator != "ne") {
		return "", nil, errDuckDBBrowseFilter
	}
	value := *condition.Value
	placeholder := "?"
	var arg any = value
	switch {
	case integerBits != 0:
		integer, err := strconv.ParseInt(value, 10, integerBits)
		if err != nil || strconv.FormatInt(integer, 10) != value {
			return "", nil, errDuckDBBrowseFilter
		}
		arg = integer
	case precision != 0:
		if !exactDuckDBDecimalOperand(value, precision, scale) {
			return "", nil, errDuckDBBrowseFilter
		}
		placeholder = fmt.Sprintf("CAST(? AS DECIMAL(%d,%d))", precision, scale)
	case nativeType == "BLOB":
		decoded, err := base64.StdEncoding.DecodeString(value)
		if err != nil || base64.StdEncoding.EncodeToString(decoded) != value {
			return "", nil, errDuckDBBrowseFilter
		}
		placeholder = "system.main.from_base64(?)"
	case nativeType == "UUID":
		id, err := uuid.Parse(value)
		if err != nil || id.String() != value {
			return "", nil, errDuckDBBrowseFilter
		}
		placeholder = "CAST(? AS UUID)"
	case nativeType == "VARCHAR":
		column += ` COLLATE "binary"`
	}
	return column + " " + operator + " " + placeholder, arg, nil
}

func duckDBDecimalFilterType(nativeType string) (int, int) {
	if !strings.HasPrefix(nativeType, "DECIMAL(") || !strings.HasSuffix(nativeType, ")") {
		return 0, 0
	}
	width, fraction, found := strings.Cut(nativeType[8:len(nativeType)-1], ",")
	precision, err := strconv.Atoi(width)
	scale, scaleErr := strconv.Atoi(fraction)
	if !found || err != nil || scaleErr != nil || precision < 1 || precision > 38 || scale < 0 || scale > precision ||
		fmt.Sprintf("DECIMAL(%d,%d)", precision, scale) != nativeType {
		return 0, 0
	}
	return precision, scale
}

func exactDuckDBDecimalOperand(text string, precision, scale int) bool {
	whole, fractional, separator := strings.Cut(strings.TrimPrefix(text, "-"), ".")
	if whole == "" || len(whole) > 1 && whole[0] == '0' || whole != "0" && len(whole) > precision-scale ||
		separator && (fractional == "" || len(fractional) > scale) {
		return false
	}
	return decimalDigits(whole) && decimalDigits(fractional)
}

func decimalDigits(value string) bool {
	for _, byte := range value {
		if byte < '0' || byte > '9' {
			return false
		}
	}
	return true
}
