package schemadraft

import (
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
	"strings"
)

// Index constructs the ordinary, ordered ART metadata shared by live
// catalog capture and the offline validator for generated SQL files.
func Index(table sc.Ref, name string, unique bool, columns []sc.Ref) sc.Index {
	index := sc.Index{
		Ref:    sc.Ref{Kind: "index", Schema: table.Schema, Table: table.Name, Name: name},
		Method: sc.Known("ART"), Unique: sc.Known(unique), NullsDistinct: sc.Known(true),
		Keys: sc.Complete[sc.IndexKey](nil), Includes: sc.Complete[sc.Ref](nil),
		Predicate: sc.Absent[sc.Expression](), Options: sc.Complete[sc.Option](nil),
		Visible: sc.Known(true), Valid: sc.Known(true), Ready: sc.Known(true), Constraint: sc.Absent[sc.Ref](),
	}
	for _, ref := range columns {
		index.Keys.Items = append(index.Keys.Items, sc.IndexKey{
			Column: sc.Known(ref), Expression: sc.Absent[sc.Expression](), Opclass: sc.Absent[sc.Ref](),
			Collation: sc.Absent[sc.Ref](), Descending: sc.Absent[bool](), NullsFirst: sc.Absent[bool](),
			PrefixLength: sc.Absent[int64](), Options: sc.Complete[sc.Option](nil),
		})
	}
	return index
}

// TableIndex can only follow the new table whose typed columns validate the
// input terms. It conveys no authority to alter an existing table.
type TableIndex struct {
	Table string          `json:"table"`
	Keys  tableedit.Index `json:"keys"`
}

func IndexColumns(draft tableedit.Draft, extras []Column) []tableedit.ObservedColumn {
	columns := tableedit.DuckDBCreateColumns(draft)
	for i, col := range columns {
		for _, extra := range extras {
			if extra.Name == col.Name && len(extra.Labels) > 0 {
				columns[i].NativeType = "ENUM"
			}
		}
	}
	return columns
}

func (o Object) IndexSQL(columns []tableedit.ObservedColumn) string {
	if o.Kind() != "index" || !tableedit.Identifier(o.Index.Table) || o.Name != o.Index.Keys.Name || !tableedit.ValidDuckDBARTIndex(o.Index.Keys, columns) {
		return ""
	}
	index := o.Index.Keys
	parts := make([]string, len(index.Columns))
	for i, name := range index.Columns {
		for _, column := range columns {
			if name == column.Name && (column.NativeType == "INTERVAL" || column.DuckDBGeneratedExpression != nil) {
				return ""
			}
		}
		parts[i] = quote(name)
	}
	if index.Definition != nil {
		terms, ok := tableedit.DuckDBARTTerms(index.Definition, columns)
		if !ok {
			return ""
		}
		for i, term := range terms {
			if term.Function != "" {
				parts[i] = "(system.main." + term.Function + "(" + parts[i] + "))"
			}
		}
	}
	verb := "CREATE INDEX "
	if index.Unique {
		verb = "CREATE UNIQUE INDEX "
	}
	return o.withComments(verb + quote(o.Name) + " ON \"main\"." + quote(o.Index.Table) + " (" + strings.Join(parts, ", ") + ");")
}
