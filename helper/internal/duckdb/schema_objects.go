//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	sc "dbeer/helper/internal/schemacompare"
)

// Read only catalog records. In particular a view need not be safe to run
// (or even bind), and a sequence must not be advanced during a comparison.
type schemaObjects struct {
	logicalObjects
	tables  []sc.Table
	invalid bool
}

func (o *schemaObjects) read(ctx context.Context, owner *Session) error {
	if err := o.logicalObjects.read(ctx, owner); err != nil {
		return err
	}
	metadata := o.logicalObjects
	metadata.Views = nil
	if !metadata.valid(nil) || len(o.Views) > logicalMaxColumns {
		return errLogicalScope
	}
	return nil
}

func schemaRef(kind, name string) sc.Ref {
	return sc.Ref{Kind: kind, Name: name, Schema: "main"}
}

func (o *schemaObjects) inventory(inv *sc.Inventory) {
	inv.DuckDBObjects = true
	if o.invalid {
		inv.Tables.Complete, inv.Tables.State, inv.Tables.Code = false, "unsupported", "duckdbObjectScope"
		return
	}
	for _, t := range o.Types {
		inv.Types.Items = append(inv.Types.Items, schemaRef("type", t.Name))
	}
	for _, v := range o.Views {
		inv.Tables.Items = append(inv.Tables.Items, schemaRef("view", v.Name))
	}
}

func schemaEnum(t logicalEnum) sc.TypeDefinition {
	return sc.TypeDefinition{Ref: schemaRef("type", t.Name), Kind: sc.Known("enum"), Labels: sc.Complete(t.Labels),
		Base: sc.Absent[sc.TypeUse](), Default: sc.Absent[sc.Default](), Nullable: sc.Absent[bool](),
		Checks: sc.Complete[sc.Constraint](nil), Attributes: sc.Complete[sc.Column](nil), Comment: t.Comment}
}

func schemaSequence(s logicalSequence) sc.Sequence {
	value := func(n int64) sc.Fact[string] { return sc.Known(strconv.FormatInt(n, 10)) }
	return sc.Sequence{Ref: schemaRef("sequence", s.Name), Type: sc.Known(sc.TypeUse{Kind: "builtin",
		Ref: sc.Ref{Kind: "type", Schema: "duckdb", Name: "BIGINT"}, Modifiers: sc.Known(sc.TypeModifiers{}), Labels: sc.Complete[string](nil)}),
		Start: value(s.Next), Increment: value(s.Increment), Min: value(s.Minimum), Max: value(s.Maximum),
		Cache: sc.Absent[string](), Cycle: sc.Known(s.Cycle), Owner: sc.Absent[sc.Ref](), DuckDBComment: s.Comment}
}

func schemaView(v logicalView) sc.Table {
	definition := sc.DuckDBView{Source: schemaRef("table", v.Table), Columns: []sc.DuckDBProjection{}, All: v.All, Comment: v.Comment}
	for _, p := range v.Columns {
		definition.Columns = append(definition.Columns, sc.DuckDBProjection{Column: p.Column, Alias: p.Alias})
	}
	view := sc.Table{Ref: schemaRef("view", v.Name), Kind: sc.Known("view"), Storage: sc.Known("permanent"),
		DuckDBView: &definition, Charset: sc.Absent[string](), Collation: sc.Absent[sc.Ref](),
		Options: sc.Complete[sc.Option](nil), Columns: sc.Complete[sc.Column](nil), Constraints: sc.Complete[sc.Constraint](nil),
		Indexes: sc.Complete[sc.Index](nil), Dependencies: sc.Complete[sc.Dependency](nil)}
	view.Dependencies = sc.DerivedDependencies(view)
	return view
}

func (o *schemaObjects) publish(sink sc.Sink) error {
	if o.invalid {
		return nil
	}
	for _, t := range o.Types {
		if err := sink.Type(schemaEnum(t)); err != nil {
			return err
		}
	}
	for _, s := range o.Sequences {
		if err := sink.Sequence(schemaSequence(s)); err != nil {
			return err
		}
	}
	for _, v := range o.Views {
		view := schemaView(v)
		if !schemaViewSupported(o.tables, v) {
			view.Dependencies.Complete, view.Dependencies.State, view.Dependencies.Code = false, "unsupported", "duckdbViewScope"
			if err := sink.Issue(sc.Issue{Ref: &view.Ref, Property: "definition", Code: "duckdbViewScope",
				Message: "The source table or columns of this view could not be established.", BlocksEquality: true, Planning: "manual"}); err != nil {
				return err
			}
		}
		if err := sink.Table(view); err != nil {
			return err
		}
	}
	return nil
}

func schemaViewSupported(tables []sc.Table, view logicalView) bool {
	for _, table := range tables {
		if table.Ref != schemaRef("table", view.Table) || table.DuckDBView != nil || len(table.Columns.Items) == 0 {
			continue
		}
		base := logicalTable{Name: view.Table}
		for _, c := range table.Columns.Items {
			base.Columns = append(base.Columns, logicalColumn{Name: c.Ref.Name})
		}
		return (logicalObjects{Views: []logicalView{view}}).valid([]logicalTable{base})
	}
	return false
}

func (o *schemaObjects) column(c *sc.Column, row []any) bool {
	column := logicalColumn{Name: c.Ref.Name, Type: c.Type.Value.Ref.Name, Nullable: *c.Nullable.Value}
	if labels := parseLogicalLabels(column.Type); labels != nil {
		column.Type, column.Labels = "ENUM", labels
		c.Type.Value.Ref.Name = "ENUM"
		c.Type.Value.Labels = sc.Complete(labels)
	} else if !normalizedSchemaType(column.Type) {
		return false
	}
	if row[6] == true {
		raw, ok := row[7].(string)
		if !ok || row[5] != raw {
			return false
		}
		g := column.parseGenerated(raw)
		if g == nil || g.Source == "" || !slices.Contains([]string{"copy", "lower", "upper", "+", "-", "*"}, g.Operation) {
			return false
		}
		parent := c.Ref
		parent.Name = g.Source
		c.Generated = sc.Known(sc.Generated{Kind: "virtual", Expression: &sc.Expression{Text: g.sql(), Dependencies: sc.Complete([]sc.Ref{parent})}})
	} else if row[6] != false || row[7] != nil {
		return false
	} else if row[5] != nil {
		raw, ok := row[5].(string)
		d := column.parseDefault(raw)
		if !ok || d == nil || !d.valid(column, o.logicalObjects) {
			return false
		}
		c.Default = sc.Known(schemaDefault(*d))
	}
	return true
}

func schemaDefault(d logicalDefault) sc.Default {
	result := sc.Default{Kind: d.Kind}
	if d.Kind == "sequence" {
		ref := schemaRef("sequence", strings.TrimPrefix(d.Value, "main."))
		result.Sequence = &ref
	}
	if d.Value != "" || d.Kind == "literal" {
		result.Value = &d.Value
	}
	return result
}

// Recreate the safe expression tree from closed catalog facts, including
// the exact local column reference. Never interpolate captured SQL.
func schemaExpressions(t sc.Table, objects logicalObjects) (logicalTable, bool) {
	table := logicalTable{Name: t.Ref.Name}
	for _, c := range t.Columns.Items {
		if c.Type.Value == nil || c.Nullable.Value == nil || c.Default.Value == nil || c.Generated.Value == nil {
			return table, false
		}
		column := logicalColumn{Name: c.Ref.Name, Type: c.Type.Value.Ref.Name, Nullable: *c.Nullable.Value}
		if column.Type == "ENUM" {
			column.Labels = c.Type.Value.Labels.Items
		} else if !normalizedSchemaType(column.Type) {
			return table, false
		}
		if d := c.Default.Value; d.Kind != "none" {
			def := logicalDefault{Kind: d.Kind}
			if d.Value != nil {
				def.Value = *d.Value
			}
			if !reflect.DeepEqual(c.Default, sc.Known(schemaDefault(def))) {
				return table, false
			}
			column.Default = &def
		} else if !reflect.DeepEqual(c.Default, sc.Known(sc.Default{Kind: "none"})) {
			return table, false
		}
		if g := c.Generated.Value; g.Kind != "none" {
			if g.Kind != "virtual" || g.Expression == nil || c.Generated.State != "known" || c.Generated.Code != "" {
				return table, false
			}
			expr := g.Expression
			generated := column.parseGenerated("CAST(" + expr.Text + " AS " + column.Type + ")")
			if generated == nil || generated.Source == "" || len(expr.Collations)+len(expr.Functions)+len(expr.Operators) != 0 {
				return table, false
			}
			parent := c.Ref
			parent.Name = generated.Source
			if !reflect.DeepEqual(expr.Dependencies, sc.Complete([]sc.Ref{parent})) || generated.sql() != expr.Text {
				return table, false
			}
			column.Generated = generated
		} else if !reflect.DeepEqual(c.Generated, sc.Known(sc.Generated{Kind: "none"})) {
			return table, false
		}
		table.Columns = append(table.Columns, column)
	}
	return table, table.validExpressions(objects)
}

func (o *schemaObjects) validExpressions(table sc.Table) bool {
	_, ok := schemaExpressions(table, o.logicalObjects)
	return ok
}

func typedSequence(sequence sc.Sequence) (logicalSequence, bool) {
	s := logicalSequence{Name: sequence.Ref.Name, Comment: sequence.DuckDBComment}
	if sequence.Cycle.Value == nil {
		return s, false
	}
	s.Cycle = *sequence.Cycle.Value
	for _, pair := range []struct {
		value *string
		dest  *int64
	}{
		{sequence.Start.Value, &s.Next}, {sequence.Min.Value, &s.Minimum}, {sequence.Max.Value, &s.Maximum}, {sequence.Increment.Value, &s.Increment},
	} {
		if pair.value == nil {
			return s, false
		}
		value, err := strconv.ParseInt(*pair.value, 10, 64)
		if err != nil {
			return s, false
		}
		*pair.dest = value
	}
	expected := schemaSequence(s)
	if sequence.Type.Value != nil && len(sequence.Type.Value.Arguments) == 0 {
		expected.Type.Value.Arguments = sequence.Type.Value.Arguments
	}
	return s, reflect.DeepEqual(sequence, expected) && (logicalObjects{Sequences: []logicalSequence{s}}).valid(nil)
}

func typedEnum(t sc.TypeDefinition) (logicalEnum, bool) {
	value := logicalEnum{Name: t.Ref.Name, Labels: t.Labels.Items, Comment: t.Comment}
	return value, reflect.DeepEqual(t, schemaEnum(value)) && (logicalObjects{Types: []logicalEnum{value}}).valid(nil)
}

func typedView(t sc.Table, tables []sc.Table) (logicalView, bool) {
	var v logicalView
	if t.DuckDBView == nil {
		return v, false
	}
	def := t.DuckDBView
	v = logicalView{Name: t.Ref.Name, Table: def.Source.Name, All: def.All, Comment: def.Comment}
	for _, p := range def.Columns {
		v.Columns = append(v.Columns, logicalProjection{Column: p.Column, Alias: p.Alias})
	}
	return v, reflect.DeepEqual(t, schemaView(v)) && schemaViewSupported(tables, v)
}

func schemaObjectDefinition(c sc.Capture, ref sc.Ref) []string {
	if !c.IncludesDuckDBObjects() {
		return nil
	}
	for _, t := range c.Types {
		if t.Ref == ref {
			if value, ok := typedEnum(t); ok {
				return (logicalObjects{Types: []logicalEnum{value}}).beforeTables()
			}
		}
	}
	for _, s := range c.Sequences {
		if s.Ref == ref {
			if value, ok := typedSequence(s); ok {
				return (logicalObjects{Sequences: []logicalSequence{value}}).beforeTables()
			}
		}
	}
	for _, t := range c.Tables {
		if t.Ref == ref {
			if value, ok := typedView(t, c.Tables); ok {
				return (logicalObjects{Views: []logicalView{value}}).afterTables()
			}
		}
	}
	return nil
}

func schemaObjectColumns(c sc.Capture, t sc.Table) ([]string, map[sc.Dependency]bool) {
	if !c.IncludesDuckDBObjects() || t.DuckDBView != nil || t.Ref.Kind != "table" || t.Ref.Schema != "main" {
		return nil, nil
	}
	var objects logicalObjects
	for _, s := range c.Sequences {
		sequence, valid := typedSequence(s)
		if !valid {
			return nil, nil
		}
		objects.Sequences = append(objects.Sequences, sequence)
	}
	table, valid := schemaExpressions(t, objects)
	if !valid {
		return nil, nil
	}
	parts := make([]string, len(table.Columns))
	deps := map[sc.Dependency]bool{}
	for i, column := range table.Columns {
		native := column.Type
		actual := t.Columns.Items[i]
		check := actual
		check.Type = sc.Known(sc.TypeUse{Kind: "builtin", Ref: sc.Ref{Kind: "type", Schema: "duckdb", Name: native},
			Modifiers: sc.Known(sc.TypeModifiers{}), Labels: sc.Complete(column.Labels)})
		if len(actual.Type.Value.Arguments) == 0 {
			check.Type.Value.Arguments = actual.Type.Value.Arguments
		}
		if !reflect.DeepEqual(actual.Type, check.Type) {
			return nil, nil
		}
		if native == "ENUM" {
			native = logicalEnumSQL(column.Labels)
			check.Type = sc.Known(sc.TypeUse{Kind: "builtin", Ref: sc.Ref{Kind: "type", Schema: "duckdb", Name: "VARCHAR"},
				Modifiers: sc.Known(sc.TypeModifiers{}), Labels: sc.Complete[string](nil)})
			deps[sc.Dependency{From: actual.Ref, To: actual.Type.Value.Ref, Kind: "catalogReference", State: "observed"}] = true
		}
		check.Default, check.Generated = sc.Known(sc.Default{Kind: "none"}), sc.Known(sc.Generated{Kind: "none"})
		if !validCapturedColumn(check) {
			return nil, nil
		}
		parts[i] = native
		if column.Generated != nil {
			parts[i] += fmt.Sprintf(" GENERATED ALWAYS AS (%s)", column.Generated.sql())
		}
		if column.Default != nil {
			parts[i] += " DEFAULT " + column.Default.sql(native)
			if sequence := actual.Default.Value.Sequence; sequence != nil {
				deps[sc.Dependency{From: actual.Ref, To: *sequence, Kind: "catalogReference", State: "observed"}] = true
			}
		}
	}
	return parts, deps
}
