package duckdb

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	sc "dbeer/helper/internal/schemacompare"
)

func plainSchemaScalar(typ string) bool {
	switch typ {
	case "VARCHAR", "BLOB", "UUID", "BIT", "FLOAT", "DOUBLE", "DATE", "INTERVAL",
		"TIME", "TIME_NS", "TIME WITH TIME ZONE",
		"TIMESTAMP", "TIMESTAMP_S", "TIMESTAMP_MS", "TIMESTAMP_NS", "TIMESTAMP WITH TIME ZONE", "TIMESTAMPTZ_NS":
		return true
	}
	return false
}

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
		case "type", "sequence", "view":
			if statements := schemaObjectDefinition(capture, ref); len(statements) != 0 {
				for _, sql := range statements {
					w.Write(sql + ";\n")
				}
				return w.Finish()
			}
		case "schema":
			for _, inventory := range capture.Inventories {
				if inventory.Schema == ref.Name && inventory.Existence == "present" {
					w.Write("CREATE SCHEMA IF NOT EXISTS " + quoteSchemaPart(ref.Name) + ";\n")
					return w.Finish()
				}
			}
		case "table":
			for _, table := range capture.Tables {
				if table.Ref == ref && writeCapturedTable(w, capture, table) {
					return w.Finish()
				}
			}
		}
	}
	w.Note("This DuckDB definition has properties outside the reviewed export scope.")
	return w.Finish()
}

func writeCapturedTable(w *sc.DefinitionWriter, capture sc.Capture, table sc.Table) bool {
	if !sc.ValidName(table.Ref.Schema) || len(table.Columns.Items) == 0 || len(table.Columns.Items) > 1000 ||
		!table.Columns.Complete || !table.Options.Complete || !table.Constraints.Complete ||
		!table.Indexes.Complete || table.Indexes.State != "known" || table.Indexes.Code != "" || !table.Dependencies.Complete ||
		table.Kind.Value == nil || *table.Kind.Value != "table" || table.Storage.Value == nil || *table.Storage.Value != "permanent" ||
		table.Charset.State != "known" || table.Charset.Value != nil || table.Collation.State != "known" || table.Collation.Value != nil {
		return false
	}
	if table.Ref.Kind != "table" || table.DuckDBView != nil {
		return false
	}
	var typed []string
	var objectDependencies map[sc.Dependency]bool
	if capture.IncludesDuckDBObjects() {
		typed, objectDependencies = schemaObjectColumns(capture, table)
		if len(typed) != len(table.Columns.Items) {
			return false
		}
	}
	qualified := quoteSchemaPart(table.Ref.Schema) + "." + quoteSchemaPart(table.Ref.Name)
	columns := make(map[sc.Ref]string, len(table.Columns.Items))
	clauses := make([]string, 0, len(table.Columns.Items)+len(table.Constraints.Items))
	comments := []string{}
	for index, column := range table.Columns.Items {
		if w.Full() || column.Ref.Kind != "column" || column.Ref.Schema != table.Ref.Schema || column.Ref.Table != table.Ref.Name ||
			!sc.ValidName(column.Ref.Name) || columns[column.Ref] != "" || column.Ordinal.Value == nil || *column.Ordinal.Value != index ||
			column.Nullable.Value == nil || column.Type.Value == nil || typed == nil && !validCapturedColumn(column) {
			return false
		}
		columns[column.Ref] = column.Type.Value.Ref.Name
		name := quoteSchemaPart(column.Ref.Name)
		clause := name + " " + column.Type.Value.Ref.Name
		if typed != nil {
			clause = name + " " + typed[index]
		}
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
	foreignDependencies := map[sc.Dependency]bool{}
	for _, key := range table.Constraints.Items {
		if key.Kind.Value == nil || !key.Columns.Complete || len(key.Columns.Items) == 0 {
			return false
		}
		keyword := "PRIMARY KEY"
		switch *key.Kind.Value {
		case "p":
		case "u":
			keyword = "UNIQUE"
		case "f":
			clause := capturedForeignKeyClause(capture, table.Ref, key, columns, foreignDependencies)
			if clause == "" {
				return false
			}
			clauses = append(clauses, clause)
			continue
		default:
			return false
		}
		var names []string
		for _, column := range key.Columns.Items {
			if !schemaARTColumnType(columns[column]) {
				return false
			}
			names = append(names, quoteSchemaPart(column.Name))
		}
		clauses = append(clauses, keyword+" ("+strings.Join(names, ", ")+")")
	}
	indexes := make([]string, 0, len(table.Indexes.Items))
	indexRefs := make(map[sc.Ref]bool, len(table.Indexes.Items))
	for _, index := range table.Indexes.Items {
		if indexRefs[index.Ref] {
			return false
		}
		sql := capturedARTIndexSQL(table.Ref, qualified, index, columns)
		if sql == "" {
			return false
		}
		indexRefs[index.Ref] = true
		indexes = append(indexes, sql)
	}
	for _, dependency := range table.Dependencies.Items {
		target := dependency.To
		builtin := target.Kind == "type" && target.Schema == "duckdb" && normalizedSchemaType(target.Name)
		localMember := (target.Kind == "column" || target.Kind == "constraint") &&
			target.Schema == table.Ref.Schema && target.Table == table.Ref.Name
		localIndex := dependency.From == table.Ref && indexRefs[target]
		if dependency.Kind != "catalogReference" || dependency.State != "observed" ||
			!builtin && !localMember && !localIndex && !foreignDependencies[dependency] && !objectDependencies[dependency] {
			return false
		}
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
	for _, sql := range indexes {
		w.Write(sql)
	}
	return true
}

func capturedForeignKeyClause(capture sc.Capture, table sc.Ref, key sc.Constraint, local map[sc.Ref]string,
	dependencies map[sc.Dependency]bool) string {
	if key.Ref != (sc.Ref{Kind: "constraint", Schema: table.Schema, Table: table.Name, Name: key.Ref.Name}) ||
		!sc.ValidName(key.Ref.Name) || key.Target.Value == nil || !key.ForeignKeys.Complete ||
		len(key.ForeignKeys.Items) != len(key.Columns.Items) {
		return ""
	}
	target := *key.Target.Value
	if target != (sc.Ref{Kind: "table", Schema: table.Schema, Name: target.Name}) || !sc.ValidName(target.Name) {
		return ""
	}
	expected := sc.NewConstraint(key.Ref, "f")
	expected.Columns, expected.ForeignKeys = sc.Complete(key.Columns.Items), sc.Complete(key.ForeignKeys.Items)
	expected.Target = sc.Known(target)
	if !reflect.DeepEqual(key, expected) {
		return ""
	}
	sources, destinations := make([]string, len(key.Columns.Items)), make([]string, len(key.Columns.Items))
	targetColumns := make([]sc.Ref, len(key.Columns.Items))
	for i, pair := range key.ForeignKeys.Items {
		if pair.Source != key.Columns.Items[i] || !schemaARTColumnType(local[pair.Source]) || !sc.ValidName(pair.Target.Name) ||
			pair.Target != (sc.Ref{Kind: "column", Schema: target.Schema, Table: target.Name, Name: pair.Target.Name}) {
			return ""
		}
		sources[i], destinations[i] = quoteSchemaPart(pair.Source.Name), quoteSchemaPart(pair.Target.Name)
		targetColumns[i] = pair.Target
	}
	if !capturedReferencedKey(capture.Tables, target, targetColumns) {
		return ""
	}
	for _, ref := range append(targetColumns, target) {
		dependencies[sc.Dependency{From: key.Ref, To: ref, Kind: "catalogReference", State: "observed"}] = true
	}
	return "FOREIGN KEY (" + strings.Join(sources, ", ") + ") REFERENCES " + quoteSchemaPart(target.Schema) + "." +
		quoteSchemaPart(target.Name) + " (" + strings.Join(destinations, ", ") + ")"
}

func capturedReferencedKey(tables []sc.Table, target sc.Ref, columns []sc.Ref) bool {
	for _, table := range tables {
		if table.Ref != target || !table.Constraints.Complete {
			continue
		}
		for _, key := range table.Constraints.Items {
			if key.Kind.State == "known" && key.Kind.Value != nil && (*key.Kind.Value == "p" || *key.Kind.Value == "u") &&
				key.Columns.Complete && slices.Equal(key.Columns.Items, columns) {
				return true
			}
		}
	}
	return false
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
