package schemadraft

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

// These definitions are for SQL review only. A table with an enum dictionary
// or a sequence default cannot be converted into a portable migration by
// silently discarding that extra information.
type Object struct {
	Index    *TableIndex    `json:"index,omitempty"`
	Name     string         `json:"name"`
	Comment  *string        `json:"comment,omitempty"`
	Labels   []string       `json:"labels,omitempty"`
	Sequence *Sequence      `json:"sequence,omitempty"`
	View     *sc.DuckDBView `json:"view,omitempty"`
	Table    *Table         `json:"table,omitempty"`
}

type Sequence struct {
	Start     int64 `json:"start"`
	Increment int64 `json:"increment"`
	Minimum   int64 `json:"minimum"`
	Maximum   int64 `json:"maximum"`
	Cycle     bool  `json:"cycle"`
}

type Table struct {
	Draft          tableedit.Draft `json:"draft"`
	Columns        []Column        `json:"columns"`
	ColumnComments []*string       `json:"columnComments,omitempty"`
}

type Column struct {
	Name     string   `json:"name"`
	Labels   []string `json:"labels,omitempty"`
	Sequence string   `json:"sequence,omitempty"`
}

// Inline enums have a VARCHAR placeholder in the scalar draft. Never use
// that placeholder as evidence that the two sides of a foreign key match.
func HasEnum(columns []Column, names []string) bool {
	for _, column := range columns {
		if len(column.Labels) > 0 && slices.Contains(names, column.Name) {
			return true
		}
	}
	return false
}

func nameValid(s string) bool {
	if len(s) == 0 || len(s) > 63 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, c := range s[1:] {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

func enumSQL(labels []string) string {
	if len(labels) == 0 || len(labels) > 32 {
		return ""
	}
	parts := make([]string, len(labels))
	for i, label := range labels {
		if len(label) > 512 || !utf8.ValidString(label) || strings.ContainsRune(label, 0) || slices.Contains(labels[:i], label) {
			return ""
		}
		parts[i] = "'" + strings.ReplaceAll(label, "'", "''") + "'"
	}
	return "ENUM(" + strings.Join(parts, ", ") + ")"
}

func (o Object) Kind() string {
	kind := ""
	for key, present := range map[string]bool{"index": o.Index != nil, "type": o.Labels != nil, "sequence": o.Sequence != nil, "view": o.View != nil, "table": o.Table != nil} {
		if present {
			if kind != "" {
				return ""
			}
			kind = key
		}
	}
	return kind
}

func (o Object) Statement() string {
	return o.withComments(o.createStatement())
}

func (o Object) withComments(sql string) string {
	if sql == "" {
		return ""
	}
	comment := o.Comment
	if o.View != nil {
		if comment != nil {
			return ""
		}
		comment = o.View.Comment
	}
	qualified := "main." + quote(o.Name)
	statements := []string{sql}
	add := func(kind, target, value string) bool {
		if len(value) > 16<<10 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return false
		}
		statements = append(statements, "COMMENT ON "+kind+" "+target+" IS '"+strings.ReplaceAll(value, "'", "''")+"';")
		return true
	}
	if t := o.Table; t != nil && t.ColumnComments != nil {
		if len(t.ColumnComments) != len(t.Draft.Columns) {
			return ""
		}
		for i, value := range t.ColumnComments {
			if value != nil && !add("COLUMN", qualified+"."+quote(t.Draft.Columns[i].Name), *value) {
				return ""
			}
		}
		if len(statements) == 1 {
			return ""
		}
	}
	if comment != nil && !add(strings.ToUpper(o.Kind()), qualified, *comment) {
		return ""
	}
	return strings.Join(statements, "\n")
}

func (o Object) createStatement() string {
	if !nameValid(o.Name) {
		return ""
	}
	name := "main." + quote(o.Name)
	switch o.Kind() {
	case "type":
		if typ := enumSQL(o.Labels); typ != "" {
			return "CREATE TYPE " + name + " AS " + typ + ";"
		}
	case "sequence":
		s := o.Sequence
		if s.Increment == 0 || s.Minimum >= s.Maximum || s.Start < s.Minimum || s.Start > s.Maximum {
			return ""
		}
		cycle := "NO CYCLE"
		if s.Cycle {
			cycle = "CYCLE"
		}
		return fmt.Sprintf("CREATE SEQUENCE %s INCREMENT BY %d MINVALUE %d MAXVALUE %d START %d %s;", name, s.Increment, s.Minimum, s.Maximum, s.Start, cycle)
	case "view":
		v := o.View
		if v.Source != (sc.Ref{Kind: "table", Schema: "main", Name: v.Source.Name}) ||
			!nameValid(v.Source.Name) || v.Source.Name == o.Name || v.All != (len(v.Columns) == 0) || len(v.Columns) > 16 {
			return ""
		}
		list := "*"
		names := map[string]bool{}
		if !v.All {
			parts := make([]string, len(v.Columns))
			for i, p := range v.Columns {
				column := p.Column
				if !nameValid(column) {
					return ""
				}
				parts[i] = quote(column)
				if p.Alias != "" {
					if !nameValid(p.Alias) {
						return ""
					}
					column = p.Alias
					parts[i] += " AS " + quote(column)
				}
				if names[column] {
					return ""
				}
				names[column] = true
			}
			list = strings.Join(parts, ", ")
		}
		return "CREATE VIEW " + name + " AS SELECT " + list + " FROM main." + quote(v.Source.Name) + ";"
	case "table":
		t := o.Table
		if t.Columns == nil || len(t.Columns) > 16 || len(t.Columns) == 0 && o.Comment == nil && t.ColumnComments == nil {
			return ""
		}
		for _, key := range t.Draft.Keys {
			if key.Kind == "foreign" && HasEnum(t.Columns, key.Columns) {
				return ""
			}
		}
		return create(tableedit.MigrationObject{Target: tableedit.Target{Schema: "main", Table: o.Name, Create: true}, Draft: t.Draft}, t.Columns)
	}
	return ""
}

func extendedColumn(c tableedit.Column, extra Column, sql string) string {
	if c.Generated != nil || c.Name != extra.Name {
		return ""
	}
	if extra.Labels == nil {
		if !nameValid(strings.TrimPrefix(extra.Sequence, "main.")) || (c.Type.Kind != "integer" && c.Type.Kind != "bigint") || c.Default.Kind != "none" {
			return ""
		}
		return sql + " DEFAULT nextval('" + extra.Sequence + "')"
	}
	typ := enumSQL(extra.Labels)
	if typ == "" || len(typ) > 16<<10 || c.Type.Kind != "text" || extra.Sequence != "" ||
		c.Default.Kind != "none" && c.Default.Kind != "null" && (c.Default.Kind != "text" || c.Default.Value == nil || !slices.Contains(extra.Labels, *c.Default.Value)) {
		return ""
	}
	prefix := quote(c.Name) + " VARCHAR"
	if !strings.HasPrefix(sql, prefix) {
		return ""
	}
	return quote(c.Name) + " " + typ + strings.TrimPrefix(sql, prefix)
}
