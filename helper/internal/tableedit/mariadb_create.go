package tableedit

import "strings"

func (d Draft) MariaDBTimestampHistoryCreate() bool {
	if !d.MariaDBTimestampHistory || d.AuthoringVersion != 3 || d.MariaDBCreateEngine != "" || d.DropTable ||
		d.RenameTable != nil || d.NeedsAuthoringV5() || len(d.Columns) == 0 || len(d.Changes)+len(d.Indexes) != 0 || len(d.Keys) != 1 {
		return false
	}
	key := d.Keys[0]
	if key.Action != "add" || key.Kind != "primary" || key.Name != "PRIMARY" || len(key.Columns) != 1 ||
		key.Reference != nil || len(key.ReferenceColumns) != 0 || key.OnUpdate != "" || key.OnDelete != "" {
		return false
	}
	primary := false
	for _, column := range d.Columns {
		if !column.Valid() || (column.Type.Kind != "integer" && column.Type.Kind != "bigint") ||
			(column.Default.Kind != "none" && column.Default.Kind != "null") || column.Generated != nil || column.Identity != nil ||
			strings.EqualFold(column.Name, "row_start") || strings.EqualFold(column.Name, "row_end") {
			return false
		}
		primary = primary || column.Name == key.Columns[0] && !column.Nullable && column.Default.Kind == "none"
	}
	return primary
}

func (b Baseline) ObservedMariaDBTimestampHistory() bool {
	a := b.Advanced
	if b.Engine != "mariadb" || b.Target.Create || !b.MariaDBTimestampHistoryObserved || a == nil || !a.Valid(b.Engine) ||
		a.Scope != "operation" || a.Nontransactional || a.FamilyCount != 1 || len(a.Kinds) != 1 ||
		a.Kinds[0] != "mariaDBSystemVersioned" || len(a.Relations) != 1 || a.Relations[0].Target != b.Target ||
		a.Relations[0].Kind != "table" || a.Relations[0].StorageEngine != "InnoDB" {
		return false
	}
	for _, op := range a.Operations {
		if op.Available {
			return false
		}
	}
	return true
}

// MariaDBExplicitCreateEngine limits the reviewed create-only storage choice.
func MariaDBExplicitCreateEngine(engine string) bool {
	return engine == "MyISAM" || engine == "Aria"
}

func (d Draft) MariaDBExplicitCreate() bool {
	if !MariaDBExplicitCreateEngine(d.MariaDBCreateEngine) || d.AuthoringVersion != 2 || d.DropTable || d.RenameTable != nil ||
		d.NeedsAuthoringV5() || len(d.Columns) == 0 || len(d.Changes)+len(d.Keys)+len(d.Indexes) != 0 {
		return false
	}
	for _, column := range d.Columns {
		if (column.Type.Kind != "integer" && column.Type.Kind != "bigint") || column.Default.Kind != "none" ||
			column.Generated != nil || column.Identity != nil {
			return false
		}
	}
	return true
}

// ObservedExplicitMariaDBCreate admits only read-only evidence of the selected
// new table kind. It never opens an advanced authoring operation.
func (b Baseline) ObservedExplicitMariaDBCreate(engine string) bool {
	a := b.Advanced
	if !MariaDBExplicitCreateEngine(engine) || b.Engine != "mariadb" || b.Target.Create || a == nil ||
		!a.Valid(b.Engine) || a.Scope != "operation" || !a.Nontransactional || a.FamilyCount != 1 || len(a.Kinds) != 1 ||
		len(a.Relations) != 1 || a.Relations[0].Target != b.Target || a.Relations[0].Kind != "table" ||
		a.Relations[0].StorageEngine != engine || a.Kinds[0] != "mariaDB"+engine {
		return false
	}
	for _, op := range a.Operations {
		if op.Available {
			return false
		}
	}
	return true
}
