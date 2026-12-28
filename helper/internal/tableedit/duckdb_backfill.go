package tableedit

import (
	"encoding/base64"
	"encoding/hex"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"dbeer/helper/internal/duckscalar"
)

const duckDBBackfillTextPrefix = "system.main.decode(system.main.from_hex('"
const duckDBBackfillBlobPrefix = "system.main.from_base64('"

// DuckDBBackfill retains a typed value separately from its exact reviewed SQL.
// Value is UTF-8 text for VARCHAR and canonical base64 for BLOB.
type DuckDBBackfill struct {
	Column Column
	Value  string
	Source string `json:",omitempty"`
}

func DuckDBReconstructionBackfill(d Draft) *DuckDBBackfill {
	if len(d.Columns) != 1 || len(d.Backfills) != 1 ||
		!reflect.DeepEqual(d, Draft{Columns: d.Columns, Backfills: d.Backfills, AuthoringVersion: 5,
			Reconstruct: true, AllowDestructive: true}) || !d.Valid() {
		return nil
	}
	column, fill := d.Columns[0], d.Backfills[0]
	if fill.Column != column.Name {
		return nil
	}
	expression, source := fill.Expression, ""
	// The typed fallback literal never contains a double quote. Require an
	// exact round trip through Expression before accepting the identifier.
	if inner, ok := strings.CutPrefix(expression, `COALESCE("`); ok {
		end := strings.LastIndex(inner, `", `)
		if end <= 0 || !strings.HasSuffix(inner, ")") {
			return nil
		}
		source = strings.ReplaceAll(inner[:end], `""`, `"`)
		expression = inner[end+3 : len(inner)-1]
	}
	var prefix, suffix string
	switch nativeType := DuckDBScalarNativeType(column.Type); nativeType {
	case "VARCHAR":
		prefix, suffix = duckDBBackfillTextPrefix, "'))"
	case "BLOB":
		prefix, suffix = duckDBBackfillBlobPrefix, "')"
	case "":
		return nil
	default:
		prefix, suffix = "CAST('", "' AS "+nativeType+")"
	}
	value, prefixed := strings.CutPrefix(expression, prefix)
	value, suffixed := strings.CutSuffix(value, suffix)
	if !prefixed || !suffixed {
		return nil
	}
	if column.Type.Kind == "text" {
		decoded, err := hex.DecodeString(value)
		if err != nil {
			return nil
		}
		value = string(decoded)
	}
	backfill := DuckDBBackfill{Column: column, Value: value, Source: source}
	if backfill.Expression() != fill.Expression {
		return nil
	}
	return &backfill
}

func (b DuckDBBackfill) Expression() string {
	column, value := b.Column, b.Value
	nativeType := DuckDBScalarNativeType(column.Type)
	if nativeType == "" || !Identifier(column.Name) || len(value) > 4096 ||
		column != (Column{Name: column.Name, Type: column.Type, Default: Default{Kind: "none"}}) {
		return ""
	}
	var expression string
	switch nativeType {
	case "VARCHAR":
		if utf8.ValidString(value) {
			expression = duckDBBackfillTextPrefix + hex.EncodeToString([]byte(value)) + "'))"
		}
	case "BLOB":
		decoded, err := base64.StdEncoding.Strict().DecodeString(value)
		if err == nil && base64.StdEncoding.EncodeToString(decoded) == value {
			expression = duckDBBackfillBlobPrefix + value + "')"
		}
	case "INTEGER", "BIGINT":
		bits := 64
		if nativeType == "INTEGER" {
			bits = 32
		}
		integer, err := strconv.ParseInt(value, 10, bits)
		if err == nil && strconv.FormatInt(integer, 10) == value {
			expression = duckDBBackfillCast(value, nativeType)
		}
	case "BOOLEAN":
		if value == "true" || value == "false" {
			expression = duckDBBackfillCast(value, nativeType)
		}
	default:
		if duckscalar.Extended(nativeType) {
			if canonical, ok := duckscalar.Canonical(nativeType, value); ok && canonical == value {
				expression = duckDBBackfillCast(value, nativeType)
			}
		} else if ValidDuckDBDecimalValue(value, column.Type.Precision, column.Type.Scale) {
			expression = duckDBBackfillCast(value, nativeType)
		}
	}
	if b.Source != "" {
		if expression == "" || !Identifier(b.Source) {
			return ""
		}
		expression = `COALESCE("` + strings.ReplaceAll(b.Source, `"`, `""`) + `", ` + expression + ")"
	}
	if !authoredText(expression) {
		return ""
	}
	return expression
}

func duckDBBackfillCast(value, nativeType string) string {
	return "CAST('" + value + "' AS " + nativeType + ")"
}

func (b DuckDBBackfill) Draft() Draft {
	expression := b.Expression()
	if expression == "" {
		return Draft{}
	}
	return Draft{Columns: []Column{b.Column}, Backfills: []Backfill{{Column: b.Column.Name, Expression: expression}},
		AuthoringVersion: 5, Reconstruct: true, AllowDestructive: true}
}

func ValidDuckDBDecimalValue(value string, precision, scale int) bool {
	if precision < 1 || precision > 38 || scale < 0 || scale > precision {
		return false
	}
	magnitude := strings.TrimPrefix(value, "-")
	whole, fraction, dot := strings.Cut(magnitude, ".")
	if whole == "" || len(whole) > 1 && whole[0] == '0' || whole != "0" && len(whole) > precision-scale ||
		dot != (scale > 0) || len(fraction) != scale {
		return false
	}
	digits := whole + fraction
	for i := range len(digits) {
		if digits[i] < '0' || digits[i] > '9' {
			return false
		}
	}
	return magnitude == value || strings.Trim(digits, "0") != ""
}
