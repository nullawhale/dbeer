package syncplan

import (
	"dbeer/helper/internal/duckdb/schemadraft"
	"dbeer/helper/internal/tableedit"
	"slices"
	"strings"
)

const DuckDBSchemaCreateCapability = "duckdbSchemaCreatePlanV1"

// Bind every SQL step to exactly one typed CREATE. A dependency on another
// new parent must use that parent's exact spelling and ordered key.
func (p Plan) validDuckDBCreates() bool {
	targets := make(map[string]*tableedit.MigrationObject)
	objects := map[string]string{}
	relations := map[string]string{}
	indexColumns := map[string][]tableedit.ObservedColumn{}
	extraColumns := map[string][]schemadraft.Column{}
	sequenceDependencies := map[string][]string{}
	for _, step := range p.Steps {
		object := step.DuckDBCreate
		if p.Engine != "duckdb" {
			if object != nil || step.DuckDBObject != nil {
				return false
			}
			continue
		}
		if p.Kind != "schema" || step.Destructive || step.Manual != (object == nil && step.DuckDBObject == nil) {
			return false
		}
		if extra := step.DuckDBObject; extra != nil {
			key := extra.Kind() + ":" + extra.Name
			sql := extra.Statement()
			if extra.Index != nil {
				key = "index:" + schemadraft.Fold(extra.Name)
				sql = extra.IndexSQL(indexColumns[extra.Index.Table])
			}
			if object != nil || objects[key] != "" || step.SQL == "" || step.SQL != sql || !tableedit.ID(step.ID) {
				return false
			}
			objects[key] = step.ID
			if extra.Table != nil {
				indexColumns[extra.Name] = schemadraft.IndexColumns(extra.Table.Draft, extra.Table.Columns)
				extraColumns[extra.Name] = extra.Table.Columns
				targets[extra.Name] = &tableedit.MigrationObject{ID: step.ID, Target: tableedit.Target{Schema: "main", Table: extra.Name, Create: true},
					Draft: extra.Table.Draft, After: step.DependsOn}
			}
			if extra.Table != nil || extra.View != nil {
				if relations[extra.Name] != "" {
					return false
				}
				relations[extra.Name] = step.ID
			}
			continue
		}
		if object == nil {
			continue
		}
		key := schemadraft.Fold(object.Target.Table)
		if relations[key] != "" || object.ID != step.ID || !tableedit.ID(object.ID) || object.After == nil || !slices.Equal(object.After, step.DependsOn) ||
			step.SQL == "" || step.SQL != schemadraft.Statement(*object) {
			return false
		}
		indexColumns[object.Target.Table] = schemadraft.IndexColumns(object.Draft, nil)
		targets[key] = object
		relations[key] = step.ID
	}
	if p.Engine != "duckdb" {
		return true
	}
	if p.Kind != "schema" || len(p.Steps) == 0 {
		return false
	}
	for _, step := range p.Steps {
		extra := step.DuckDBObject
		if extra == nil {
			continue
		}
		var required []string
		if extra.Table != nil {
			for _, column := range extra.Table.Columns {
				if column.Sequence == "" {
					continue
				}
				id := objects["sequence:"+strings.TrimPrefix(column.Sequence, "main.")]
				if id == "" {
					return false
				}
				if !slices.Contains(required, id) {
					required = append(required, id)
				}
			}
			sequenceDependencies[step.ID] = required
			continue
		}
		if extra.Index != nil {
			parent := relations[schemadraft.Fold(extra.Index.Table)]
			if parent == "" {
				return false
			}
			required = append(required, parent)
		}
		if extra.View != nil {
			name := extra.View.Source.Name
			if id := relations[name]; id != "" {
				if objects["view:"+name] != "" || targets[name] != nil && targets[name].Target.Table != name {
					return false
				}
				required = append(required, id)
			}
		}
		if !slices.Equal(required, step.DependsOn) {
			return false
		}
	}
	for _, object := range targets {
		required := sequenceDependencies[object.ID]
		for _, key := range object.Draft.Keys {
			if key.Kind != "foreign" {
				continue
			}
			parent := targets[schemadraft.Fold(key.Reference.Table)]
			if parent == nil {
				if relations[schemadraft.Fold(key.Reference.Table)] != "" {
					return false
				}
				continue
			}
			if parent.Target.Table != key.Reference.Table || schemadraft.HasEnum(extraColumns[parent.Target.Table], key.ReferenceColumns) ||
				!tableedit.DuckDBMatchesPlannedKey(parent.Draft, object.Draft, key) {
				return false
			}
			if !slices.Contains(required, parent.ID) {
				required = append(required, parent.ID)
			}
		}
		if !slices.Equal(object.After, required) {
			return false
		}
	}
	return true
}
