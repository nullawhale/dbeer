package schemaimport

import (
	"context"
	"reflect"
	"strconv"
	"strings"

	"dbeer/helper/internal/duckdb/schemadraft"
	"dbeer/helper/internal/schemabundle"
	sc "dbeer/helper/internal/schemacompare"
)

// Only existing, complete v3 main-schema files are editable. A parser can
// propose facts, never SQL. Re-render *all* definitions from those facts so
// even unchanged dependencies, quoting and statement boundaries must match.
func importDuckDBDefinitions(ctx context.Context, capture sc.Capture, files []SQLFile, render sc.DefinitionRenderer) (sc.Capture, error) {
	var zero sc.Capture
	if !capture.IncludesDuckDBObjects() || len(capture.Issues) > 0 || len(capture.Inventories) != 1 || capture.Inventories[0].Schema != "main" || render == nil {
		return zero, ErrUnsupported
	}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if !file.Changed {
			continue
		}
		if file.Missing || file.Ref == nil || file.Ref.Schema != "main" {
			return zero, ErrUnsupported
		}
		ts, err := lex(ctx, file.SQL, "duckdb", true)
		if err != nil {
			return zero, err
		}
		parts, err := statements(ts)
		if err != nil || len(parts) == 0 || len(parts) > 128 || !editDuckDBObject(&capture, *file.Ref, file.SQL, parts) {
			return zero, ErrUnsupported
		}
	}
	capture, err := schemabundle.Canonical(ctx, capture)
	if err != nil {
		return zero, err
	}
	if !duckDBReferencesMatch(capture) {
		return zero, ErrUnsupported
	}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if file.Ref == nil {
			return zero, ErrUnsupported
		}
		def, err := render(ctx, capture, *file.Ref)
		if err != nil || def.Limited || def.SQL != file.SQL {
			return zero, ErrUnsupported
		}
	}
	return capture, nil
}

func duckDBReferencesMatch(c sc.Capture) bool {
	columns := map[sc.Ref]sc.Column{}
	indexes := map[string]bool{}
	for _, table := range c.Tables {
		for _, col := range table.Columns.Items {
			columns[col.Ref] = col
		}
		for _, index := range table.Indexes.Items {
			id := asciiLower(index.Ref.Name)
			if indexes[id] {
				return false
			}
			indexes[id] = true
		}
	}
	for _, table := range c.Tables {
		for _, key := range table.Constraints.Items {
			if key.Kind.Value == nil {
				return false
			}
			for _, ref := range key.Columns.Items {
				col, ok := columns[ref]
				if !ok || col.Generated.Value == nil || col.Generated.Value.Kind != "none" || col.Nullable.Value == nil ||
					*key.Kind.Value == "p" && *col.Nullable.Value {
					return false
				}
			}
			for _, pair := range key.ForeignKeys.Items {
				local, ok := columns[pair.Source]
				target, found := columns[pair.Target]
				if !ok || !found || !reflect.DeepEqual(local.Type, target.Type) {
					return false
				}
			}
		}
	}
	return true
}

func editDuckDBObject(capture *sc.Capture, ref sc.Ref, sql string, parts [][]token) bool {
	c := cursor{ts: parts[0], engine: "duckdb"}
	if !c.take("CREATE") || !c.take(asciiUpper(ref.Kind)) {
		return false
	}
	schema, name, err := c.qualified("")
	if err != nil || schema != ref.Schema || name != ref.Name {
		return false
	}
	var comment *string
	if ref.Kind != "table" && len(parts) != 1 {
		if len(parts) != 2 {
			return false
		}
		owner, value, ok := duckDBComment(parts[1])
		if !ok || owner != ref {
			return false
		}
		comment = &value
	}
	switch ref.Kind {
	case "table", "view":
		for i := range capture.Tables {
			table := &capture.Tables[i]
			if table.Ref != ref {
				continue
			}
			if ref.Kind == "table" {
				if !editDuckDBTable(table, &c, sql, parts[1:]) {
					return false
				}
			} else {
				if !editDuckDBView(table, &c) {
					return false
				}
				table.DuckDBView.Comment = comment
			}
			table.Dependencies = sc.DerivedDependencies(*table)
			return true
		}
	case "type":
		for i := range capture.Types {
			t := &capture.Types[i]
			if t.Ref != ref {
				continue
			}
			if !c.take("AS") {
				return false
			}
			labels := duckDBEnum(&c)
			t.Comment = comment
			t.Labels = sc.Complete(labels)
			return labels != nil && c.i == len(c.ts)
		}
	case "sequence":
		for i := range capture.Sequences {
			s := &capture.Sequences[i]
			if s.Ref != ref {
				continue
			}
			if !c.take("INCREMENT") {
				return false
			}
			for _, item := range []struct {
				name string
				dest *sc.Fact[string]
			}{
				{"BY", &s.Increment}, {"MINVALUE", &s.Min}, {"MAXVALUE", &s.Max}, {"START", &s.Start},
			} {
				if !c.take(item.name) {
					return false
				}
				start := c.i
				c.take("-")
				if c.i >= len(c.ts) || c.ts[c.i].kind != 'n' {
					return false
				}
				number := sql[c.ts[start].start:c.ts[c.i].end]
				if _, err := strconv.ParseInt(number, 10, 64); err != nil {
					return false
				}
				*item.dest = sc.Known(number)
				c.i++
			}
			s.DuckDBComment = comment
			s.Cycle = sc.Known(!c.take("NO"))
			return c.take("CYCLE") && c.i == len(c.ts)
		}
	}
	return false
}

// Unlike a missing statement, an empty literal is an observed comment.
// Resolve its owner from the qualified name before the final byte check.
func duckDBComment(ts []token) (sc.Ref, string, bool) {
	var zero sc.Ref
	c := cursor{ts: ts, engine: "duckdb"}
	if !c.take("COMMENT") || !c.take("ON") || c.i == len(ts) || ts[c.i].kind != 'w' {
		return zero, "", false
	}
	kind := asciiLower(ts[c.i].value)
	c.i++
	schema, name, err := c.qualified("")
	if err != nil || schema != "main" {
		return zero, "", false
	}
	ref := sc.Ref{Kind: kind, Name: name, Schema: schema}
	if kind == "column" {
		if !c.take(".") {
			return zero, "", false
		}
		ref.Table = name
		ref.Name, err = c.ident()
		if err != nil {
			return zero, "", false
		}
	}
	if !c.take("IS") || c.i+1 != len(ts) || ts[c.i].kind != 's' {
		return zero, "", false
	}
	return ref, ts[c.i].value, true
}

func duckDBEnum(c *cursor) []string {
	if !c.take("ENUM") {
		return nil
	}
	body, err := c.group()
	if err != nil {
		return nil
	}
	values, err := commaTerms(body)
	if err != nil || len(values) > 32 {
		return nil
	}
	var labels []string
	for _, v := range values {
		if len(v) != 1 || v[0].kind != 's' {
			return nil
		}
		labels = append(labels, v[0].value)
	}
	return labels
}

func editDuckDBView(table *sc.Table, c *cursor) bool {
	v := table.DuckDBView
	if v == nil || !c.take("AS") || !c.take("SELECT") {
		return false
	}
	v.All = c.take("*")
	v.Columns = []sc.DuckDBProjection{}
	if !v.All {
		for {
			name, err := c.ident()
			if err != nil || len(v.Columns) >= 16 {
				return false
			}
			item := sc.DuckDBProjection{Column: name}
			if c.take("AS") {
				item.Alias, err = c.ident()
				if err != nil {
					return false
				}
			}
			v.Columns = append(v.Columns, item)
			if !c.take(",") {
				break
			}
		}
	}
	if !c.take("FROM") {
		return false
	}
	schema, name, err := c.qualified("")
	if err != nil || schema != "main" || c.i != len(c.ts) {
		return false
	}
	v.Source = sc.Ref{Kind: "table", Schema: schema, Name: name}
	return true
}

func editDuckDBTable(t *sc.Table, c *cursor, sql string, tail [][]token) bool {
	body, err := c.group()
	if err != nil || c.i != len(c.ts) {
		return false
	}
	terms, err := commaTerms(body)
	if err != nil {
		return false
	}
	// Preserve the original constraint clauses with their synthetic catalog
	// names. Rebuild columns by name, never carry facts over by ordinal.
	n := len(terms) - len(t.Constraints.Items)
	if n < 1 || n > 1000 {
		return false
	}
	seen := map[string]bool{}
	columns := map[string]sc.Ref{}
	ordinals := map[sc.Ref]int{}
	t.Columns = sc.Complete[sc.Column](nil)
	for i, term := range terms[:n] {
		if len(term) < 2 || term[0].kind != 'q' {
			return false
		}
		name := term[0].value
		if seen[asciiLower(name)] || !sc.ValidName(name) {
			return false
		}
		seen[asciiLower(name)] = true
		col := sc.Column{Ref: sc.Ref{Kind: "column", Schema: "main", Table: t.Ref.Name, Name: name}, Ordinal: sc.Known(i),
			Identity: sc.Known(sc.Identity{Kind: "none"}), Charset: sc.Absent[string](), Collation: sc.Absent[sc.Ref](),
			Visible: sc.Known(true), Comment: sc.Absent[string](), OnUpdate: sc.Absent[sc.Expression]()}
		if !editDuckDBColumn(&col, sql, term[1:]) {
			return false
		}
		t.Columns.Items = append(t.Columns.Items, col)
		columns[name] = col.Ref
		ordinals[col.Ref] = i
	}
	t.Options = sc.Complete[sc.Option](nil)
	t.Indexes = sc.Complete[sc.Index](nil)
	for _, statement := range tail {
		if statement[0].is("COMMENT") {
			ref, value, ok := duckDBComment(statement)
			if !ok {
				return false
			}
			option := sc.Option{Name: "comment", Value: value}
			switch ref.Kind {
			case "table":
				if ref != t.Ref || len(t.Options.Items) != 0 {
					return false
				}
				t.Options.Items = append(t.Options.Items, option)
			case "column":
				i, found := ordinals[ref]
				if !found || t.Columns.Items[i].Comment.Value != nil {
					return false
				}
				t.Columns.Items[i].Comment = sc.Known(value)
			case "index":
				if len(t.Indexes.Items) == 0 {
					return false
				}
				last := &t.Indexes.Items[len(t.Indexes.Items)-1]
				if ref.Name != last.Ref.Name || len(last.Options.Items) != 0 {
					return false
				}
				last.Options.Items = append(last.Options.Items, option)
			default:
				return false
			}
			continue
		}
		idx, ok := duckDBIndex(t.Ref, columns, statement)
		if !ok {
			return false
		}
		t.Indexes.Items = append(t.Indexes.Items, idx)
	}
	return true
}

func duckDBIndex(table sc.Ref, columns map[string]sc.Ref, ts []token) (sc.Index, bool) {
	var zero sc.Index
	c := cursor{ts: ts, engine: "duckdb"}
	if !c.take("CREATE") {
		return zero, false
	}
	unique := c.take("UNIQUE")
	if !c.take("INDEX") {
		return zero, false
	}
	name, err := c.ident()
	if err != nil || !c.take("ON") {
		return zero, false
	}
	schema, relation, err := c.qualified("")
	if err != nil || schema != table.Schema || relation != table.Name {
		return zero, false
	}
	body, err := c.group()
	if err != nil || c.i != len(c.ts) {
		return zero, false
	}
	terms, err := commaTerms(body)
	if err != nil || len(terms) > len(columns) {
		return zero, false
	}
	keys := make([]sc.Ref, len(terms))
	functions := make([]string, len(terms))
	for i, term := range terms {
		if len(term) == 10 && term[0].raw == "(" && term[1].raw == "system" && term[3].raw == "main" && term[5].kind == 'w' {
			functions[i] = term[5].value
			term = term[7:8]
		}
		if len(term) != 1 || term[0].kind != 'q' {
			return zero, false
		}
		ref, ok := columns[term[0].value]
		if !ok {
			return zero, false
		}
		keys[i] = ref
	}
	index := schemadraft.Index(table, name, unique, keys)
	for i, fn := range functions {
		if fn != "" {
			index.Keys.Items[i].Options.Items = []sc.Option{{Name: "duckDBFunction", Value: fn}}
		}
	}
	return index, true
}

func editDuckDBColumn(column *sc.Column, sql string, ts []token) bool {
	required := len(ts) > 2 && ts[len(ts)-2].is("NOT") && ts[len(ts)-1].is("NULL")
	if required {
		ts = ts[:len(ts)-2]
	}
	column.Nullable = sc.Known(!required)
	column.Generated = sc.Known(sc.Generated{Kind: "none"})
	column.Default = sc.Known(sc.Default{Kind: "none"})
	c := cursor{ts: ts, engine: "duckdb"}
	typ := sc.TypeUse{Ref: sc.Ref{Kind: "type", Schema: "duckdb"}, Kind: "builtin", Modifiers: sc.Known(sc.TypeModifiers{}), Labels: sc.Complete[string](nil)}
	if ts[0].is("ENUM") {
		labels := duckDBEnum(&c)
		if labels == nil {
			return false
		}
		typ.Ref.Name = "ENUM"
		typ.Labels = sc.Complete(labels)
	} else {
		for c.i < len(ts) && !ts[c.i].is("GENERATED") && !ts[c.i].is("DEFAULT") {
			c.i++
		}
		if c.i == 0 {
			return false
		}
		typ.Ref.Name = sql[ts[0].start:ts[c.i-1].end]
	}
	column.Type = sc.Known(typ)
	if c.i == len(ts) {
		return true
	}
	if c.take("GENERATED") {
		if !c.take("ALWAYS") || !c.take("AS") {
			return false
		}
		expr, err := c.group()
		if err != nil || len(expr) == 0 || c.i != len(ts) {
			return false
		}
		ref := column.Ref
		ref.Name = ""
		for _, part := range expr {
			if part.kind == 'q' {
				if ref.Name != "" {
					return false
				}
				ref.Name = part.value
			}
		}
		if !sc.ValidName(ref.Name) {
			return false
		}
		text := sql[expr[0].start:expr[len(expr)-1].end]
		column.Generated = sc.Known(sc.Generated{Kind: "virtual", Expression: &sc.Expression{Text: text, Dependencies: sc.Complete([]sc.Ref{ref})}})
		return true
	}
	if !c.take("DEFAULT") || c.i == len(ts) {
		return false
	}
	value := ts[c.i:]
	raw := sql[value[0].start:value[len(value)-1].end]
	var d sc.Default
	switch raw {
	case "NULL":
		d.Kind = "null"
	case "CURRENT_DATE":
		d.Kind = "today"
	case "CURRENT_TIMESTAMP":
		d.Kind = "timestamp"
	case "now()":
		d.Kind = "now"
	case "true", "false":
		d.Kind = "boolean"
		d.Value = &raw
	default:
		switch {
		case len(value) == 1 && value[0].kind == 's':
			d.Kind = "literal"
			d.Value = &value[0].value
		case len(value) == 4 && value[0].is("NEXTVAL") && value[2].kind == 's':
			d.Kind = "sequence"
			d.Value = &value[2].value
			d.Sequence = &sc.Ref{Kind: "sequence", Schema: "main", Name: strings.TrimPrefix(*d.Value, "main.")}
		case len(value) >= 6 && value[0].is("CAST") && value[2].kind == 's':
			d.Kind = "temporal"
			if typ.Ref.Name == "HUGEINT" || typ.Ref.Name == "UHUGEINT" {
				d.Kind = "number"
			}
			d.Value = &value[2].value
		case len(value) == 1 && value[0].kind == 'n' || len(value) == 2 && value[0].raw == "-" && value[1].kind == 'n':
			d.Kind = "number"
			d.Value = &raw
		default:
			return false
		}
	}
	column.Default = sc.Known(d)
	return true
}
