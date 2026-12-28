// Package schemadraft renders the restricted DuckDB CREATE intent used by
// comparison plans. It has no connection or execution capability.
package schemadraft

import (
	"dbeer/helper/internal/tableedit"
	"strings"
)

func Fold(name string) string {
	bytes := []byte(name)
	for i, b := range bytes {
		if b >= 'A' && b <= 'Z' {
			bytes[i] = b + 32
		}
	}
	return string(bytes)
}

func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
func names(columns []string) string {
	parts := make([]string, len(columns))
	for i, c := range columns {
		parts[i] = quote(c)
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// A historical plan names the main schema only. A managed owner will
// resolve its own catalog and generate a new, fully qualified preview.
func Statement(object tableedit.MigrationObject) string {
	return create(object, nil)
}

func create(object tableedit.MigrationObject, extra []Column) string {
	target, draft := object.Target, object.Draft
	if !target.Valid() || target.Schema != "main" || !target.Create || target.Reconcile || object.DuckDBAppendColumns != nil || !tableedit.ValidDuckDBCreateConstraints(draft, target) {
		return ""
	}
	var parts []string
	for _, column := range draft.Columns {
		sql, valid := tableedit.DuckDBColumnDefinition(column, draft.Columns)
		if !valid {
			return ""
		}
		if len(extra) > 0 && extra[0].Name == column.Name {
			sql = extendedColumn(column, extra[0], sql)
			if sql == "" {
				return ""
			}
			extra = extra[1:]
		}
		parts = append(parts, sql)
	}
	if len(extra) != 0 {
		return ""
	}
	for _, key := range draft.Keys {
		switch key.Kind {
		case "primary":
			parts = append(parts, "PRIMARY KEY "+names(key.Columns))
		case "unique":
			parts = append(parts, "UNIQUE "+names(key.Columns))
		case "foreign":
			parts = append(parts, "FOREIGN KEY "+names(key.Columns)+" REFERENCES "+quote(key.Reference.Table)+" "+names(key.ReferenceColumns))
		default:
			return ""
		}
	}
	return "CREATE TABLE " + quote(target.Schema) + "." + quote(target.Table) + " (" + strings.Join(parts, ", ") + ");"
}
