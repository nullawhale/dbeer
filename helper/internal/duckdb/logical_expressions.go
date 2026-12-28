//go:build cgo && darwin && arm64

package duckdb

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"dbeer/helper/internal/tableedit"
)

// A default is one typed atom. In particular no expression or raw SQL
// field from a package can reach the statement builder.
type logicalDefault struct {
	Kind  string `json:"kind"`
	Value string `json:"value,omitempty"`
}

type logicalGenerated struct {
	Operation string `json:"operation"`
	Source    string `json:"source"`
	Operand   *int32 `json:"operand,omitempty"`
}

func (t logicalTable) column(name string) *logicalColumn {
	for i := range t.Columns {
		if t.Columns[i].Name == name {
			return &t.Columns[i]
		}
	}
	return nil
}

func (c logicalColumn) extended() bool {
	switch c.Type {
	case "FLOAT", "DOUBLE", "TIMESTAMP WITH TIME ZONE", "ENUM":
		return true
	}
	return c.Default != nil || c.Generated != nil
}

// DuckDB stores both named and inline enumeration columns as a dictionary.
// Preserve that exact order separately from any standalone CREATE TYPE.
func parseLogicalLabels(sql string) []string {
	if !strings.HasPrefix(sql, "ENUM('") || !strings.HasSuffix(sql, "')") || len(sql) > 16<<10 {
		return nil
	}
	var labels []string
	for inner := sql[len("ENUM(") : len(sql)-1]; len(inner) > 0; {
		if inner[0] != '\'' || len(labels) >= logicalMaxLabels {
			return nil
		}
		end := 1
		for end < len(inner) {
			if inner[end] != '\'' {
				end++
				continue
			}
			if end+1 < len(inner) && inner[end+1] == '\'' {
				end += 2
				continue
			}
			break
		}
		if end >= len(inner) {
			return nil
		}
		labels = append(labels, strings.ReplaceAll(inner[1:end], "''", "'"))
		inner = inner[end+1:]
		if inner != "" {
			if !strings.HasPrefix(inner, ", ") {
				return nil
			}
			inner = inner[2:]
		}
	}
	if !validLogicalLabels(labels) || logicalEnumSQL(labels) != sql {
		return nil
	}
	return labels
}

func logicalNumber(native, value string) bool {
	if len(value) == 0 || len(value) > 40 {
		return false
	}
	if strings.HasPrefix(native, "DECIMAL(") {
		var precision, scale int
		if n, err := fmt.Sscanf(native, "DECIMAL(%d,%d)", &precision, &scale); n != 2 || err != nil {
			return false
		}
		fraction := 0
		if _, part, ok := strings.Cut(value, "."); ok {
			fraction = len(part)
		}
		return fraction <= scale && tableedit.ValidDuckDBDecimalValue(value, precision-scale+fraction, fraction)
	}
	if native == "HUGEINT" || native == "UHUGEINT" {
		typ, ok := tableedit.DuckDBScalarDataType(native)
		if !ok {
			return false
		}
		_, valid := tableedit.DuckDBDefaultExpression(tableedit.Column{Type: typ, Default: tableedit.Default{Kind: "numeric", Value: &value}})
		return valid
	}
	bits := map[string]int{"TINYINT": 8, "SMALLINT": 16, "INTEGER": 32, "BIGINT": 64, "UTINYINT": 8, "USMALLINT": 16, "UINTEGER": 32, "UBIGINT": 64}[native]
	if bits == 0 {
		return false
	}
	if native[0] == 'U' {
		n, err := strconv.ParseUint(value, 10, bits)
		return err == nil && strconv.FormatUint(n, 10) == value
	}
	n, err := strconv.ParseInt(value, 10, bits)
	return err == nil && strconv.FormatInt(n, 10) == value
}

func (c logicalColumn) parseDefault(sql string) *logicalDefault {
	switch sql {
	case "NULL":
		return &logicalDefault{Kind: "null"}
	case "true", "false":
		return &logicalDefault{Kind: "boolean", Value: sql}
	case "CURRENT_DATE":
		return &logicalDefault{Kind: "today"}
	case "CURRENT_TIMESTAMP":
		return &logicalDefault{Kind: "timestamp"}
	case "now()":
		return &logicalDefault{Kind: "now"}
	}
	if len(sql) >= 2 && sql[0] == '\'' && sql[len(sql)-1] == '\'' {
		value := strings.ReplaceAll(sql[1:len(sql)-1], "''", "'")
		if logicalLiteral(value) == sql {
			return &logicalDefault{Kind: "literal", Value: value}
		}
	}
	if len(sql) >= len("nextval('')") && strings.HasPrefix(sql, "nextval('") && strings.HasSuffix(sql, "')") {
		return &logicalDefault{Kind: "sequence", Value: sql[len("nextval('") : len(sql)-2]}
	}
	if logicalNumber(c.Type, sql) {
		return &logicalDefault{Kind: "number", Value: sql}
	}
	if inner, ok := strings.CutPrefix(sql, "CAST('"); ok {
		if value, ok := strings.CutSuffix(inner, "' AS "+c.Type+")"); ok && !strings.Contains(value, "'") {
			if c.Type == "HUGEINT" || c.Type == "UHUGEINT" {
				return &logicalDefault{Kind: "number", Value: value}
			}
			return &logicalDefault{Kind: "temporal", Value: value}
		}
	}
	return nil
}

func (d logicalDefault) valid(c logicalColumn, objects logicalObjects) bool {
	if !utf8.ValidString(d.Value) || len(d.Value) > 4096 || strings.ContainsRune(d.Value, 0) {
		return false
	}
	switch d.Kind {
	case "null":
		return d.Value == ""
	case "boolean":
		return c.Type == "BOOLEAN" && (d.Value == "true" || d.Value == "false")
	case "number":
		return logicalNumber(c.Type, d.Value)
	case "literal":
		return c.Type == "VARCHAR" || c.Type == "ENUM" && slices.Contains(c.Labels, d.Value)
	case "sequence":
		name := strings.TrimPrefix(d.Value, "main.")
		return (c.Type == "BIGINT" || c.Type == "INTEGER") && slices.ContainsFunc(objects.Sequences, func(s logicalSequence) bool { return s.Name == name })
	case "today":
		return c.Type == "DATE" && d.Value == ""
	case "timestamp", "now":
		return (c.Type == "TIMESTAMP" || c.Type == "TIMESTAMP WITH TIME ZONE") && d.Value == ""
	case "temporal":
		if len(d.Value) == 0 || strings.Contains(d.Value, "'") {
			return false
		}
		if c.Type == "DATE" || c.Type == "TIME" || c.Type == "TIMESTAMP" {
			return true
		}
		expression := d.sql(c.Type)
		value, ok := tableedit.DuckDBObservedDefault(c.Type, c.Nullable, &expression)
		return ok && value.Kind == "text" && value.Value != nil && *value.Value == d.Value
	}
	return false
}

func (d logicalDefault) sql(native string) string {
	switch d.Kind {
	case "boolean", "number":
		if native == "HUGEINT" || native == "UHUGEINT" {
			return "CAST(" + logicalLiteral(d.Value) + " AS " + native + ")"
		}
		return d.Value
	case "literal":
		return logicalLiteral(d.Value)
	case "sequence":
		return "nextval(" + logicalLiteral(d.Value) + ")"
	case "today":
		return "CURRENT_DATE"
	case "timestamp":
		return "CURRENT_TIMESTAMP"
	case "now":
		return "now()"
	case "temporal":
		return "CAST(" + logicalLiteral(d.Value) + " AS " + native + ")"
	}
	return "NULL"
}

func (c logicalColumn) parseGenerated(sql string) *logicalGenerated {
	inner, ok := strings.CutPrefix(sql, "CAST(")
	if !ok {
		return nil
	}
	expr, ok := strings.CutSuffix(inner, " AS "+c.Type+")")
	if !ok {
		return nil
	}
	if name, tail := schemaARTIdentifier(expr); name != "" && tail == "" {
		return &logicalGenerated{Operation: "copy", Source: name}
	}
	for _, op := range []string{"lower", "upper"} {
		if body, ok := strings.CutPrefix(expr, op+"("); ok {
			if name, tail := schemaARTIdentifier(body); name != "" && tail == ")" {
				return &logicalGenerated{Operation: op, Source: name}
			}
		}
	}
	if len(expr) > 2 && expr[0] == '(' && expr[len(expr)-1] == ')' {
		name, rest := schemaARTIdentifier(expr[1 : len(expr)-1])
		if name == "" || len(rest) < 4 || rest[0] != ' ' || rest[2] != ' ' || !strings.ContainsAny(rest[1:2], "+-*") {
			return nil
		}
		operand, err := strconv.ParseInt(rest[3:], 10, 32)
		if err != nil || strconv.FormatInt(operand, 10) != rest[3:] {
			return nil
		}
		n := int32(operand)
		return &logicalGenerated{Operation: rest[1:2], Source: name, Operand: &n}
	}
	return nil
}

func (g logicalGenerated) valid(t logicalTable, c logicalColumn) bool {
	source := t.column(g.Source)
	if source == nil || source.Generated != nil || c.Default != nil || !c.Nullable || source.Type != c.Type || c.Type == "ENUM" {
		return false
	}
	switch g.Operation {
	case "copy":
		return g.Operand == nil
	case "lower", "upper":
		return c.Type == "VARCHAR" && g.Operand == nil
	case "+", "-", "*":
		return (c.Type == "BIGINT" || c.Type == "INTEGER") && g.Operand != nil
	}
	return false
}

func (g logicalGenerated) sql() string {
	source := quoteCatalogIdentifier(g.Source)
	switch g.Operation {
	case "lower", "upper":
		return g.Operation + "(" + source + ")"
	case "+", "-", "*":
		return "(" + source + " " + g.Operation + " " + strconv.FormatInt(int64(*g.Operand), 10) + ")"
	}
	return source
}

func (t logicalTable) validExpressions(o logicalObjects) bool {
	for _, c := range t.Columns {
		if c.Type == "ENUM" {
			if !validLogicalLabels(c.Labels) || len(logicalEnumSQL(c.Labels)) > 16<<10 {
				return false
			}
		} else if c.Labels != nil {
			return false
		}
		if c.Default != nil && !c.Default.valid(c, o) || c.Generated != nil && !c.Generated.valid(t, c) {
			return false
		}
	}
	return true
}
