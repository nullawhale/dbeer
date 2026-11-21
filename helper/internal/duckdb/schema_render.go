package duckdb

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	sc "dbeer/helper/internal/schemacompare"
)

func plainSchemaScalar(typ string) bool { return typ == "VARCHAR" || typ == "BLOB" }

func normalizedSchemaType(native string) bool {
	if plainSchemaScalar(native) {
		return true
	}
	switch native {
	case "BOOLEAN", "TINYINT", "SMALLINT", "INTEGER", "BIGINT", "HUGEINT", "UTINYINT", "USMALLINT", "UINTEGER", "UBIGINT", "UHUGEINT":
		return true
	}
	content, ok := strings.CutPrefix(native, "DECIMAL(")
	if !ok {
		return false
	}
	content, ok = strings.CutSuffix(content, ")")
	if !ok {
		return false
	}
	p, s, ok := strings.Cut(content, ",")
	precision, precisionErr := strconv.Atoi(p)
	scale, scaleErr := strconv.Atoi(s)
	return ok && precisionErr == nil && scaleErr == nil && precision > 0 && precision <= 38 && scale >= 0 && scale <= precision &&
		fmt.Sprintf("DECIMAL(%d,%d)", precision, scale) == native
}

func quoteSchemaPart(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func RenderSchemaDefinition(ctx context.Context, capture sc.Capture, ref sc.Ref) (sc.Definition, error) {
	w := &sc.DefinitionWriter{Context: ctx}
	if capture.Context.Engine == "duckdb" && sc.ValidName(ref.Name) {
		switch ref.Kind {
		case "schema":
			for _, inventory := range capture.Inventories {
				if inventory.Schema == ref.Name && inventory.Existence == "present" {
					w.Write("CREATE SCHEMA IF NOT EXISTS " + quoteSchemaPart(ref.Name) + ";\n")
					return w.Finish()
				}
			}
		case "table":
			for _, table := range capture.Tables {
				if table.Ref == ref && writeCapturedTable(w, table) {
					return w.Finish()
				}
			}
		}
	}
	w.Note("This DuckDB definition has properties outside the reviewed export scope.")
	return w.Finish()
}

func writeCapturedTable(w *sc.DefinitionWriter, table sc.Table) bool {
	if !sc.ValidName(table.Ref.Schema) || len(table.Columns.Items) == 0 || len(table.Columns.Items) > 1000 ||
		!table.Columns.Complete || !table.Options.Complete || !table.Constraints.Complete ||
		!table.Indexes.Complete || len(table.Indexes.Items) != 0 || !table.Dependencies.Complete ||
		table.Kind.Value == nil || *table.Kind.Value != "table" || table.Storage.Value == nil || *table.Storage.Value != "permanent" ||
		table.Charset.State != "known" || table.Charset.Value != nil || table.Collation.State != "known" || table.Collation.Value != nil {
		return false
	}
	for _, dependency := range table.Dependencies.Items {
		target := dependency.To
		builtin := target.Kind == "type" && target.Schema == "duckdb" && normalizedSchemaType(target.Name)
		localMember := (target.Kind == "column" || target.Kind == "constraint") &&
			target.Schema == table.Ref.Schema && target.Table == table.Ref.Name
		if dependency.Kind != "catalogReference" || dependency.State != "observed" || !builtin && !localMember {
			return false
		}
	}
	qualified := quoteSchemaPart(table.Ref.Schema) + "." + quoteSchemaPart(table.Ref.Name)
	columns := make(map[sc.Ref]bool, len(table.Columns.Items))
	clauses := make([]string, 0, len(table.Columns.Items)+len(table.Constraints.Items))
	comments := []string{}
	for index, column := range table.Columns.Items {
		if w.Full() || column.Ref.Kind != "column" || column.Ref.Schema != table.Ref.Schema || column.Ref.Table != table.Ref.Name ||
			!sc.ValidName(column.Ref.Name) || columns[column.Ref] || column.Ordinal.Value == nil || *column.Ordinal.Value != index ||
			column.Nullable.Value == nil || column.Type.Value == nil || !validCapturedColumn(column) {
			return false
		}
		columns[column.Ref] = true
		name := quoteSchemaPart(column.Ref.Name)
		clause := name + " " + column.Type.Value.Ref.Name
		if !*column.Nullable.Value {
			clause += " NOT NULL"
		}
		clauses = append(clauses, clause)
		if comment := column.Comment.Value; comment != nil {
			if !schemaCommentValid(*comment) {
				return false
			}
			comments = append(comments, "COMMENT ON COLUMN "+qualified+"."+name+" IS '"+strings.ReplaceAll(*comment, "'", "''")+"';\n")
		}
	}
	// The capture is canonicalized for Git. DuckDB assigns synthetic names
	// from the table and key columns, so the generated keywords are sufficient.
	for _, key := range table.Constraints.Items {
		if key.Kind.Value == nil || !key.Columns.Complete || len(key.Columns.Items) == 0 {
			return false
		}
		keyword := "PRIMARY KEY"
		switch *key.Kind.Value {
		case "p":
		case "u":
			keyword = "UNIQUE"
		default:
			return false
		}
		var names []string
		for _, column := range key.Columns.Items {
			if !columns[column] {
				return false
			}
			names = append(names, quoteSchemaPart(column.Name))
		}
		clauses = append(clauses, keyword+" ("+strings.Join(names, ", ")+")")
	}
	for _, option := range table.Options.Items {
		if option.Name != "comment" || !schemaCommentValid(option.Value) {
			return false
		}
		comments = append(comments, "COMMENT ON TABLE "+qualified+" IS '"+strings.ReplaceAll(option.Value, "'", "''")+"';\n")
	}
	w.Write("CREATE TABLE " + qualified + " (\n  " + strings.Join(clauses, ",\n  ") + "\n);\n")
	for _, comment := range comments {
		w.Write(comment)
	}
	return true
}

func validCapturedColumn(column sc.Column) bool {
	typ := column.Type.Value
	if plainSchemaScalar(typ.Ref.Name) && (column.Type.State != "known" || typ.Modifiers.State != "known" ||
		typ.Modifiers.Value == nil || *typ.Modifiers.Value != (sc.TypeModifiers{}) || typ.LabelEncoding != "" ||
		!typ.Labels.Complete || column.CollationProperties != nil) {
		return false
	}
	return typ.Kind == "builtin" && typ.Ref.Kind == "type" && typ.Ref.Schema == "duckdb" && normalizedSchemaType(typ.Ref.Name) &&
		typ.Element == nil && len(typ.Arguments) == 0 && len(typ.Labels.Items) == 0 &&
		column.Visible.Value != nil && *column.Visible.Value && column.Default.Value != nil && column.Default.Value.Kind == "none" &&
		column.Generated.Value != nil && column.Generated.Value.Kind == "none" && column.Identity.Value != nil && column.Identity.Value.Kind == "none" &&
		column.OnUpdate.Value == nil && column.Charset.State == "known" && column.Charset.Value == nil &&
		column.Collation.State == "known" && column.Collation.Value == nil
}

func schemaCommentValid(value string) bool {
	return len(value) <= 16_384 && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}
