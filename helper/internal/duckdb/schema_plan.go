package duckdb

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"dbeer/helper/internal/duckdb/schemadraft"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/syncplan"
	"dbeer/helper/internal/tableedit"
)

// Accept the exact normalized capture used by the comparison. Neither SQL
// previews nor bundle definition files are inputs to this renderer.
func schemaPlanCapture(c sc.Capture) bool {
	if c.Context.Engine != "duckdb" || c.Context.Visibility != "complete" || len(c.Inventories) != 1 || len(c.Issues) != 0 || (!c.IncludesDuckDBObjects() && len(c.Types)+len(c.Sequences) != 0) || len(c.Types) > 16 || len(c.Sequences) > 16 {
		return false
	}
	inv := c.Inventories[0]
	if inv.Schema != "main" || inv.Existence != "present" || !inv.Tables.Complete || inv.Tables.State != "known" || len(inv.Tables.Items) != len(c.Tables) ||
		!inv.Types.Complete || inv.Types.State != "known" || len(inv.Types.Items) != len(c.Types) {
		return false
	}
	names := map[string]bool{}
	for _, table := range c.Tables {
		ref := table.Ref
		name := schemadraft.Fold(ref.Name)
		if names[name] || ref.Kind != "table" && (!c.IncludesDuckDBObjects() || ref.Kind != "view") || ref != (sc.Ref{Schema: "main", Kind: ref.Kind, Name: ref.Name}) || !slices.Contains(inv.Tables.Items, ref) {
			return false
		}
		names[name] = true
	}
	for _, typ := range c.Types {
		if !slices.Contains(inv.Types.Items, typ.Ref) || len(schemaObjectDefinition(c, typ.Ref)) == 0 {
			return false
		}
	}
	for _, seq := range c.Sequences {
		if len(schemaObjectDefinition(c, seq.Ref)) == 0 {
			return false
		}
	}
	return true
}

func schemaCreateDraft(ctx context.Context, capture sc.Capture, table sc.Table, extras *[]schemadraft.Column) (tableedit.Draft, bool) {
	var draft tableedit.Draft
	if len(table.Columns.Items) > tableedit.DuckDBCreateMaxColumns || len(table.Options.Items) > 1 ||
		(len(table.Options.Items) > 0 || len(table.Indexes.Items) > 0) && !capture.IncludesDuckDBObjects() ||
		!writeCapturedTable(&sc.DefinitionWriter{Context: ctx}, capture, table) {
		return draft, false
	}
	draft.AuthoringVersion = 2
	for _, column := range table.Columns.Items {
		if column.Comment.Value != nil {
			if column.Comment.State != "known" || !capture.IncludesDuckDBObjects() {
				return draft, false
			}
			// schemaReviewTable retains the comment by ordinal, outside the managed draft.
			column.Comment = sc.Absent[string]()
		}
		c, ok := schemaPlanColumn(column, extras)
		if !ok {
			return draft, false
		}
		draft.Columns = append(draft.Columns, c)
	}
	return schemaDraftKeys(table, draft)
}

func schemaDraftKeys(table sc.Table, draft tableedit.Draft) (tableedit.Draft, bool) {
	counts := map[string]int{}
	for _, constraint := range table.Constraints.Items {
		if constraint.Kind.Value == nil || constraint.Ref.Table != table.Ref.Name || constraint.Ref.Schema != "main" || constraint.Ref.Kind != "constraint" {
			return draft, false
		}
		kind := map[string]string{"p": "primary", "u": "unique", "f": "foreign"}[*constraint.Kind.Value]
		counts[kind]++
		key := tableedit.KeyEdit{Action: "add", Kind: kind, Name: tableedit.DuckDBKeyName(kind, counts[kind])}
		for _, column := range constraint.Columns.Items {
			key.Columns = append(key.Columns, column.Name)
		}
		if kind == "foreign" {
			if constraint.Target.Value == nil {
				return draft, false
			}
			key.Reference = &tableedit.Target{Schema: "main", Table: constraint.Target.Value.Name}
			key.OnDelete, key.OnUpdate = "NO ACTION", "NO ACTION"
			for _, pair := range constraint.ForeignKeys.Items {
				key.ReferenceColumns = append(key.ReferenceColumns, pair.Target.Name)
			}
		} else {
			expected := sc.NewConstraint(constraint.Ref, *constraint.Kind.Value)
			expected.Columns = sc.Complete(constraint.Columns.Items)
			if !reflect.DeepEqual(expected, constraint) {
				return draft, false
			}
		}
		if kind == "primary" {
			draft.Keys = slices.Insert(draft.Keys, 0, key)
		} else {
			draft.Keys = append(draft.Keys, key)
		}
	}
	return draft, tableedit.ValidDuckDBCreateConstraints(draft, tableedit.Target{Schema: "main", Table: table.Ref.Name, Create: true})
}

func RenderSynchronizationSchema(ctx context.Context, report sc.Report) (syncplan.Plan, error) {
	s := report.Summary
	var empty syncplan.Plan
	m := s.Mappings
	if s.Engine != "duckdb" || !s.Complete || s.IndeterminateObjects != 0 || s.IssueCount != 0 || len(report.Issues) != 0 || s.SourceOnlyObjects < 1 ||
		s.Target.Origin != nil || s.DifferenceCount != int64(len(report.Differences)) || !reflect.DeepEqual(s.Source, report.Source.Context) || !reflect.DeepEqual(s.Target, report.Target.Context) ||
		report.Source.IncludesDuckDBObjects() != report.Target.IncludesDuckDBObjects() || !schemaPlanCapture(report.Source) || !schemaPlanCapture(report.Target) ||
		!m.Valid() || !slices.Equal(m.Schemas, []sc.NamePair{{Source: "main", Target: "main"}}) || len(m.Tables)+len(m.Types) != 0 {
		return empty, syncplan.ErrInvalid
	}
	if origin := s.Source.Origin; origin != nil && (!origin.Valid() || origin.ManualObjects != 0 ||
		origin.Kind != "bundle" && !(origin.Kind == "editedBundle" && report.Source.IncludesDuckDBObjects())) {
		return empty, syncplan.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	plan := syncplan.New("schema", "duckdb", s.ModelDigest)
	plan.Warnings = []string{"Direction: source to target. Only missing tables in main can be created.",
		"The comparison excludes views. Review names and existing dependencies on the destination before applying changes.",
		"This is a historical draft. A managed DuckDB migration requires a fresh preview and approval."}
	if report.Source.IncludesDuckDBObjects() {
		plan.Warnings[0] = "Direction: source to target. Only missing objects in main can be created."
		plan.Warnings[1] = "Review sequence starts and view dependencies. SQL-only objects are excluded from managed migrations."
	}
	targets := map[string]sc.Table{}
	for _, t := range report.Target.Tables {
		targets[schemadraft.Fold(t.Ref.Name)] = t
	}
	creates := map[string]bool{}
	additional := map[sc.Ref]bool{}
	manual := map[string]string{}
	for _, diff := range report.Differences {
		if diff.Kind == "sourceOnly" && diff.Property == "tables" && diff.SourceRef != nil && diff.SourceRef.Kind == "table" && diff.TargetRef == nil && diff.Planning == "structured" {
			creates[diff.SourceRef.Name] = true
			continue
		}
		if diff.Kind == "sourceOnly" && diff.SourceRef != nil && diff.TargetRef == nil && diff.Planning == "structured" && report.Source.IncludesDuckDBObjects() &&
			slices.Contains([]string{"type", "sequence", "view"}, diff.SourceRef.Kind) {
			additional[*diff.SourceRef] = true
			continue
		}
		ref := diff.TargetRef
		if ref == nil {
			ref = diff.SourceRef
		}
		if ref == nil {
			return empty, syncplan.ErrInvalid
		}
		name := ref.Table
		if name == "" {
			name = ref.Name
		}
		manual[name] = "Existing objects and changes other than CREATE require separate review."
	}
	if int64(len(creates)+len(additional)) != s.SourceOnlyObjects {
		return empty, syncplan.ErrInvalid
	}
	sequences := schemaPlanTypeSteps(&plan, report, additional, manual)
	planned := map[string]tableedit.Draft{}
	extraColumns := map[string][]schemadraft.Column{}
	reviewOnly := map[string]*schemadraft.Object{}
	sequenceDependencies := map[string][]string{}
	done := map[string]string{}
	var pending []string
	for _, t := range report.Source.Tables {
		if t.Ref.Kind != "table" || !creates[t.Ref.Name] {
			continue
		}
		name := t.Ref.Name
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		extras := []schemadraft.Column{}
		d, ok := schemaCreateDraft(ctx, report.Source, t, &extras)
		if targets[schemadraft.Fold(name)].Ref.Name != "" {
			manual[name] = "A table already uses this name under DuckDB identifier rules."
		} else if !ok {
			manual[name] = "This table has unsupported types, indexes, comments or constraints."
		} else if object := schemaReviewTable(t, d, extras); object != nil {
			deps := []string{}
			ready := object.Statement() != ""
			for _, extra := range extras {
				if extra.Sequence == "" {
					continue
				}
				if id := sequences[strings.TrimPrefix(extra.Sequence, "main.")]; id != "" {
					if !slices.Contains(deps, id) {
						deps = append(deps, id)
					}
				} else {
					ready = false
				}
			}
			if ready {
				reviewOnly[name] = object
				extraColumns[name], sequenceDependencies[name] = extras, deps
				planned[name] = d
				pending = append(pending, name)
			} else {
				manual[name] = "The enum, sequence default or key requires separate review."
			}
		} else {
			planned[name] = d
			pending = append(pending, name)
		}
	}
	slices.Sort(pending)
	// Resolve only exact, ordered primary or unique keys. A dependency on a
	// missing, manual or cyclic parent cannot become a runnable CREATE.
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		next := -1
		for i, name := range pending {
			draft := planned[name]
			deps := append([]string{}, sequenceDependencies[name]...)
			ready := true
			for _, key := range draft.Keys {
				if key.Kind != "foreign" {
					continue
				}
				parent := key.Reference.Table
				parentDraft, newTable := planned[parent]
				parentExtras := extraColumns[parent]
				if newTable {
					id, found := done[parent]
					if !found {
						ready = false
						break
					}
					if !slices.Contains(deps, id) {
						deps = append(deps, id)
					}
				} else {
					target, found := targets[schemadraft.Fold(parent)]
					if !found || target.Ref.Name != parent || creates[parent] {
						ready = false
						break
					}
					parentDraft, found = schemaCreateDraft(ctx, report.Target, target, &parentExtras)
					if !found {
						ready = false
						break
					}
				}
				if schemadraft.HasEnum(parentExtras, key.ReferenceColumns) || !tableedit.DuckDBMatchesPlannedKey(parentDraft, draft, key) {
					ready = false
					break
				}
			}
			if !ready {
				continue
			}
			next = i
			if object := reviewOnly[name]; object != nil {
				done[name] = addSchemaObject(&plan, object, deps)
				break
			}
			id := "create_" + strconv.Itoa(len(plan.Steps)+1)
			object := tableedit.MigrationObject{ID: id, Target: tableedit.Target{Schema: "main", Table: name, Create: true}, Draft: draft, After: deps}
			plan.Steps = append(plan.Steps, syncplan.Step{ID: id, Title: "Create main." + name, SQL: schemadraft.Statement(object), DependsOn: deps, Selected: true, DuckDBCreate: &object})
			done[name] = id
			break
		}
		if next < 0 {
			for _, name := range pending {
				manual[name] = "The referenced parent and its ordered key cannot be established."
			}
			break
		}
		pending = slices.Delete(pending, next, next+1)
	}
	schemaPlanIndexes(&plan, report, done, manual)
	schemaPlanViews(&plan, report, additional, done, targets, manual)
	var names []string
	for name := range manual {
		names = append(names, name)
	}
	slices.Sort(names)
	for i, name := range names {
		plan.Steps = append(plan.Steps, syncplan.Step{ID: "manual_" + strconv.Itoa(i+1), Title: "Review main." + name, Manual: true, Reason: manual[name], DependsOn: []string{}})
	}
	if err := plan.Validate(); err != nil {
		return empty, err
	}
	return plan, ctx.Err()
}
