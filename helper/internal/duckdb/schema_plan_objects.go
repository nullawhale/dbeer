package duckdb

import (
	"slices"
	"strconv"
	"strings"

	"dbeer/helper/internal/duckdb/schemadraft"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/syncplan"
	"dbeer/helper/internal/tableedit"
)

// The managed migration shape permits scalar columns, validated defaults and
// virtual expressions. Additional type dictionaries and sequence links only
// belong to a review-only SQL object, never to a stripped-down migration.
func schemaPlanColumn(column sc.Column, extras *[]schemadraft.Column) (tableedit.Column, bool) {
	var result tableedit.Column
	if column.Comment.State != "known" || column.Comment.Value != nil || column.Type.State != "known" || column.Type.Value == nil || column.Nullable.Value == nil ||
		column.Default.Value == nil || column.Generated.Value == nil {
		return result, false
	}
	native := column.Type.Value.Ref.Name
	result.Name, result.Nullable = column.Ref.Name, *column.Nullable.Value
	if native == "ENUM" {
		if extras == nil {
			return result, false
		}
		*extras = append(*extras, schemadraft.Column{Name: result.Name, Labels: column.Type.Value.Labels.Items})
		native = "VARCHAR"
	}
	typ, ok := tableedit.DuckDBScalarDataType(native)
	if !ok {
		return result, false
	}
	result.Type = typ
	def := column.Default.Value
	result.Default = tableedit.Default{Kind: "none"}
	switch def.Kind {
	case "none":
	case "sequence":
		if extras == nil || def.Sequence == nil || def.Value == nil || strings.TrimPrefix(*def.Value, "main.") != def.Sequence.Name {
			return result, false
		}
		*extras = append(*extras, schemadraft.Column{Name: result.Name, Sequence: *def.Value})
	case "null", "boolean":
		result.Default = tableedit.Default{Kind: def.Kind, Value: def.Value}
	case "literal", "temporal":
		result.Default = tableedit.Default{Kind: "text", Value: def.Value}
	case "number":
		result.Default = tableedit.Default{Kind: "numeric", Value: def.Value}
	case "today", "timestamp", "now":
		value := map[string]string{"today": "CURRENT_DATE", "timestamp": "CURRENT_TIMESTAMP", "now": "now()"}[def.Kind]
		result.Default = tableedit.Default{Kind: "expression", Value: &value}
	default:
		return result, false
	}
	generated := column.Generated.Value
	if generated.Kind != "none" {
		if generated.Kind != "virtual" || generated.Expression == nil {
			return result, false
		}
		result.Generated = &tableedit.Generation{Storage: "virtual", Expression: generated.Expression.Text}
	}
	return result, true
}

func schemaPlanObject(c sc.Capture, ref sc.Ref) *schemadraft.Object {
	rendered := schemaObjectDefinition(c, ref)
	if len(rendered) == 0 || len(rendered) > 2 {
		return nil
	}
	o := &schemadraft.Object{Name: ref.Name}
	switch ref.Kind {
	case "type":
		for _, t := range c.Types {
			if t.Ref == ref {
				o.Labels = t.Labels.Items
				o.Comment = t.Comment
			}
		}
	case "sequence":
		for _, s := range c.Sequences {
			if s.Ref != ref || s.Cycle.Value == nil {
				continue
			}
			seq := &schemadraft.Sequence{Cycle: *s.Cycle.Value}
			for _, pair := range []struct {
				source *string
				dest   *int64
			}{
				{s.Start.Value, &seq.Start}, {s.Min.Value, &seq.Minimum}, {s.Max.Value, &seq.Maximum}, {s.Increment.Value, &seq.Increment},
			} {
				if pair.source == nil {
					return nil
				}
				n, err := strconv.ParseInt(*pair.source, 10, 64)
				if err != nil {
					return nil
				}
				*pair.dest = n
			}
			o.Sequence = seq
			o.Comment = s.DuckDBComment
		}
	case "view":
		for _, t := range c.Tables {
			if t.Ref == ref {
				o.View = t.DuckDBView
			}
		}
	}
	if o.Statement() != strings.Join(rendered, ";\n")+";" {
		return nil
	}
	return o
}

// Preserve the native ordinal for each column comment. An empty string is
// distinct from no comment, including on an otherwise ordinary scalar table.
func schemaReviewTable(t sc.Table, draft tableedit.Draft, extras []schemadraft.Column) *schemadraft.Object {
	table := &schemadraft.Table{Draft: draft, Columns: extras}
	object := &schemadraft.Object{Name: t.Ref.Name, Table: table}
	if len(t.Options.Items) == 1 {
		object.Comment = &t.Options.Items[0].Value
	}
	for i, column := range t.Columns.Items {
		if column.Comment.Value != nil {
			if table.ColumnComments == nil {
				table.ColumnComments = make([]*string, len(t.Columns.Items))
			}
			table.ColumnComments[i] = column.Comment.Value
		}
	}
	if object.Comment == nil && table.ColumnComments == nil && len(extras) == 0 {
		return nil
	}
	return object
}

func addSchemaObject(plan *syncplan.Plan, object *schemadraft.Object, dependencies []string) string {
	id := "create_" + strconv.Itoa(len(plan.Steps)+1)
	plan.Steps = append(plan.Steps, syncplan.Step{ID: id, Title: "Create " + object.Kind() + " main." + object.Name, SQL: object.Statement(),
		Reason: "SQL review only. This object cannot be saved as a managed migration.", Selected: true, DependsOn: dependencies, DuckDBObject: object})
	return id
}

func schemaPlanTypeSteps(plan *syncplan.Plan, report sc.Report, additional map[sc.Ref]bool, manual map[string]string) map[string]string {
	// An existing different sequence is never implicitly accepted as the
	// provider of the source's default.
	sequences := map[string]string{}
	for _, t := range report.Source.Types {
		if !additional[t.Ref] {
			continue
		}
		object := schemaPlanObject(report.Source, t.Ref)
		if object == nil || slices.ContainsFunc(report.Target.Types, func(target sc.TypeDefinition) bool {
			return schemadraft.Fold(t.Ref.Name) == schemadraft.Fold(target.Ref.Name)
		}) {
			manual[t.Ref.Name] = "The enum definition or destination name requires separate review."
			continue
		}
		addSchemaObject(plan, object, []string{})
	}
	for _, s := range report.Source.Sequences {
		if !additional[s.Ref] {
			continue
		}
		object := schemaPlanObject(report.Source, s.Ref)
		if object == nil || slices.ContainsFunc(report.Target.Sequences, func(target sc.Sequence) bool {
			return schemadraft.Fold(s.Ref.Name) == schemadraft.Fold(target.Ref.Name)
		}) {
			manual[s.Ref.Name] = "The sequence definition or destination name requires separate review."
			continue
		}
		sequences[s.Ref.Name] = addSchemaObject(plan, object, []string{})
	}
	return sequences
}

func schemaPlanViews(plan *syncplan.Plan, report sc.Report, additional map[sc.Ref]bool, done map[string]string, targets map[string]sc.Table, manual map[string]string) {
	for _, v := range report.Source.Tables {
		if v.Ref.Kind != "view" || !additional[v.Ref] {
			continue
		}
		object := schemaPlanObject(report.Source, v.Ref)
		if object != nil && object.View != nil && targets[schemadraft.Fold(v.Ref.Name)].Ref.Name == "" {
			source := object.View.Source.Name
			if id := done[source]; id != "" {
				addSchemaObject(plan, object, []string{id})
				continue
			}
			target, exists := targets[source]
			if exists && target.Ref == object.View.Source && manual[source] == "" {
				addSchemaObject(plan, object, []string{})
				continue
			}
		}
		manual[v.Ref.Name] = "The view definition, name or source table requires separate review."
	}
}

// Index creation is SQL-only, so a table can still be selected separately
// for a fresh, reviewed migration. Existing relations are never altered.
func schemaPlanIndexes(plan *syncplan.Plan, report sc.Report, done map[string]string, manual map[string]string) {
	if !report.Source.IncludesDuckDBObjects() {
		return
	}
	occupied := map[string]bool{}
	columnsByID := map[string][]tableedit.ObservedColumn{}
	for _, step := range plan.Steps {
		if object := step.DuckDBCreate; object != nil {
			columnsByID[step.ID] = schemadraft.IndexColumns(object.Draft, nil)
		} else if definition := step.DuckDBObject; definition != nil && definition.Table != nil {
			columnsByID[step.ID] = schemadraft.IndexColumns(definition.Table.Draft, definition.Table.Columns)
		}
	}
	for _, t := range report.Target.Tables {
		for _, idx := range t.Indexes.Items {
			occupied[schemadraft.Fold(idx.Ref.Name)] = true
		}
	}
	for _, t := range report.Source.Tables {
		parent := done[t.Ref.Name]
		if parent == "" || len(t.Indexes.Items) == 0 {
			continue
		}
		columns := columnsByID[parent]
		for _, idx := range t.Indexes.Items {
			key := schemadraft.Fold(idx.Ref.Name)
			var comment *string
			if len(idx.Options.Items) == 1 && idx.Options.Items[0].Name == "comment" {
				comment = &idx.Options.Items[0].Value
				idx.Options = sc.Complete[sc.Option](nil)
			}
			item, ok := schemaARTDefinition(idx, columns)
			object := &schemadraft.Object{Name: idx.Ref.Name, Comment: comment, Index: &schemadraft.TableIndex{Table: t.Ref.Name, Keys: item}}
			sql := object.IndexSQL(columns)
			if !ok || occupied[key] || sql == "" {
				manual[idx.Ref.Name] = "The index definition or destination name requires separate review."
				continue
			}
			occupied[key] = true
			id := "create_" + strconv.Itoa(len(plan.Steps)+1)
			plan.Steps = append(plan.Steps, syncplan.Step{ID: id, Title: "Create index main." + idx.Ref.Name, SQL: sql,
				Reason: "SQL review only. Review the index after creating its parent table.", Selected: true, DependsOn: []string{parent}, DuckDBObject: object})
		}
	}
}
