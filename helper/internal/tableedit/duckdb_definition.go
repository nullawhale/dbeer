package tableedit

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"dbeer/helper/internal/duckscalar"
)

func DuckDBScalarDataType(native string) (DataType, bool) {
	var typ DataType
	switch native {
	case "INTEGER", "BIGINT", "BOOLEAN", "BLOB":
		typ.Kind = strings.ToLower(native)
	case "VARCHAR":
		typ.Kind = "text"
	default:
		if kind := duckscalar.Kind(native); kind != "" {
			typ.Kind = kind
		} else {
			typ.Kind = "numeric"
			if n, err := fmt.Sscanf(native, "DECIMAL(%d,%d)", &typ.Precision, &typ.Scale); n != 2 || err != nil {
				return DataType{}, false
			}
		}
	}
	return typ, native != "" && DuckDBScalarNativeType(typ) == native
}

func duckDBColumnIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// DuckDBDefaultExpression renders only fixed forms that can be compared with
// the stored catalog without evaluating a user expression during review.
func DuckDBDefaultExpression(c Column) (string, bool) {
	native := DuckDBScalarNativeType(c.Type)
	if !c.Default.Valid() || native == "" {
		return "", false
	}
	d := c.Default
	if d.Kind == "none" {
		return "", true
	}
	if d.Kind == "null" {
		return "NULL", c.Nullable
	}
	if d.Value == nil {
		return "", false
	}
	value := *d.Value
	switch d.Kind {
	case "boolean":
		return value, native == "BOOLEAN" && (value == "true" || value == "false")
	case "expression":
		return value, native == "DATE" && value == "CURRENT_DATE" || native == "TIMESTAMP" && (value == "CURRENT_TIMESTAMP" || value == "now()")
	case "text":
		if native == "VARCHAR" {
			return "'" + strings.ReplaceAll(value, "'", "''") + "'", true
		}
		if duckscalar.ValueKind(native) == "native" {
			canonical, ok := duckscalar.Canonical(native, value)
			if ok && canonical == value {
				return duckDBBackfillCast(value, native), true
			}
		}
	case "numeric":
		switch native {
		case "BIGINT", "INTEGER":
			bits := 64
			if native == "INTEGER" {
				bits = 32
			}
			n, err := strconv.ParseInt(value, 10, bits)
			return value, err == nil && strconv.FormatInt(n, 10) == value
		default:
			if duckscalar.ValueKind(native) == "integer" {
				canonical, ok := duckscalar.Canonical(native, value)
				if !ok || canonical != value {
					return "", false
				}
				if native == "HUGEINT" || native == "UHUGEINT" {
					return duckDBBackfillCast(value, native), true
				}
				return value, true
			}
			return value, c.Type.Kind == "numeric" && ValidDuckDBDecimalValue(value, c.Type.Precision, c.Type.Scale)
		}
	}
	return "", false
}

// Parse only the exact image of the renderer above. This also distinguishes
// SQL NULL from the string 'NULL', an empty string, and a missing default.
func DuckDBObservedDefault(native string, nullable bool, expression *string) (Default, bool) {
	if expression == nil {
		return Default{Kind: "none"}, true
	}
	typ, ok := DuckDBScalarDataType(native)
	if !ok || len(*expression) > 8194 {
		return Default{}, false
	}
	text := *expression
	value := text
	d := Default{Kind: "numeric", Value: &value}
	switch {
	case text == "NULL":
		d = Default{Kind: "null"}
	case text == "CURRENT_DATE" || text == "CURRENT_TIMESTAMP" || text == "now()":
		d.Kind = "expression"
	case native == "VARCHAR" && len(text) >= 2 && text[0] == '\'' && text[len(text)-1] == '\'':
		d.Kind = "text"
		value = strings.ReplaceAll(text[1:len(text)-1], "''", "'")
	case native == "BOOLEAN":
		d.Kind = "boolean"
	case strings.HasPrefix(text, "CAST('") && strings.HasSuffix(text, "' AS "+native+")"):
		value = strings.TrimSuffix(strings.TrimPrefix(text, "CAST('"), "' AS "+native+")")
		if duckscalar.ValueKind(native) == "native" {
			d.Kind = "text"
		}
	}
	rendered, valid := DuckDBDefaultExpression(Column{Type: typ, Nullable: nullable, Default: d})
	return d, valid && rendered == text
}

// The generated expression is regenerated from an exact, quoted ordinary
// column name and one operation. Arbitrary functions and chained references
// cannot enter the statement even through a saved draft.
func DuckDBGeneratedSource(c Column, columns []Column) (string, bool) {
	if c.Generated == nil || c.Generated.Storage != "virtual" || !c.Generated.Valid() ||
		c.Default.Kind != "none" || !c.Nullable || c.Identity != nil {
		return "", false
	}
	expr := c.Generated.Expression
	for _, source := range columns {
		if source.Name == c.Name || source.Generated != nil || !Identifier(source.Name) ||
			DuckDBScalarNativeType(source.Type) != DuckDBScalarNativeType(c.Type) {
			continue
		}
		name := duckDBColumnIdentifier(source.Name)
		if expr == name {
			return source.Name, true
		}
		switch source.Type.Kind {
		case "text":
			if expr == "upper("+name+")" || expr == "lower("+name+")" {
				return source.Name, true
			}
		case "integer", "bigint":
			for _, op := range []string{" + ", " - ", " * "} {
				operand, ok := strings.CutPrefix(expr, "("+name+op)
				if !ok || !strings.HasSuffix(operand, ")") {
					continue
				}
				operand = strings.TrimSuffix(operand, ")")
				n, err := strconv.ParseInt(operand, 10, 32)
				if err == nil && strconv.FormatInt(n, 10) == operand {
					return source.Name, true
				}
			}
		}
	}
	return "", false
}

func DuckDBColumnDefinition(c Column, columns []Column) (string, bool) {
	if !c.Valid() || c.Identity != nil || c.Resolved != nil || c.PrimaryKeyName != "" {
		return "", false
	}
	expr, ok := DuckDBDefaultExpression(c)
	if !ok {
		return "", false
	}
	def := duckDBColumnIdentifier(c.Name) + " " + DuckDBScalarNativeType(c.Type)
	if c.Generated != nil {
		if _, valid := DuckDBGeneratedSource(c, columns); !valid {
			return "", false
		}
		return def + " GENERATED ALWAYS AS (" + c.Generated.Expression + ") VIRTUAL", true
	}
	if !c.Nullable {
		def += " NOT NULL"
	}
	if expr != "" {
		def += " DEFAULT " + expr
	}
	return def, true
}

func duckDBDefinitionKeysValid(columns []Column, keys []Key) bool {
	for _, c := range columns {
		if _, ok := DuckDBColumnDefinition(c, columns); !ok {
			return false
		}
		if c.Generated == nil {
			continue
		}
		for _, k := range keys {
			for _, member := range k.Columns {
				if member == c.Name {
					return false
				}
			}
		}
	}
	return true
}

func duckDBStoredColumns(observed []ObservedColumn) ([]Column, bool) {
	if len(observed) == 0 || len(observed) > DuckDBCreateMaxColumns {
		return nil, false
	}
	columns := make([]Column, len(observed))
	for i, c := range observed {
		typ, ok := DuckDBScalarDataType(c.NativeType)
		if !ok {
			return nil, false
		}
		d, ok := DuckDBObservedDefault(c.NativeType, c.Nullable, c.DefaultExpression)
		if !ok {
			return nil, false
		}
		columns[i] = Column{Name: c.Name, Type: typ, Nullable: c.Nullable, Default: d}
		if c.DuckDBGeneratedExpression != nil {
			columns[i].Generated = &Generation{Storage: "virtual", Expression: *c.DuckDBGeneratedExpression}
		}
	}

	return columns, true
}

func validDuckDBCreatedDefinition(target Target, observed []ObservedColumn, keys []Key) bool {
	columns, ok := duckDBStoredColumns(observed)
	if !ok {
		return false
	}
	stripped := make([]ObservedColumn, len(observed))
	for i, c := range observed {
		stripped[i] = ObservedColumn{Name: c.Name, NativeType: c.NativeType, Nullable: c.Nullable}
	}
	if !validDuckDBTableDefinition(target, stripped, keys) || !duckDBDefinitionKeysValid(columns, keys) {
		return false
	}
	return reflect.DeepEqual(observed, DuckDBCreateColumns(Draft{Columns: columns}))
}
