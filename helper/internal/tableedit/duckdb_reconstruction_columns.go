package tableedit

import (
	"reflect"
	"slices"
	"strings"
)

const DuckDBDropColumnRisk = "Dropping columns permanently deletes their values. Verify the omitted columns before applying."
const DuckDBRequireColumnRisk = "Every existing row must satisfy the new NOT NULL constraints. A NULL cancels the entire rebuild."
const DuckDBKeyRemovalRisk = "Replacing or removing a constraint can allow values that the original constraint rejected."

// DuckDBColumnEdits is retained in the private proof. Only this typed subset
// of the shared v4 intent can reach the table-copy transaction.
type DuckDBColumnEdits struct {
	Columns []Column
	Changes []ColumnChange
}

func (edits DuckDBColumnEdits) Draft() Draft {
	return Draft{AuthoringVersion: 4, AllowDestructive: true, Columns: edits.Columns, Changes: edits.Changes}
}

func DuckDBReconstructionEdits(d Draft) *DuckDBColumnEdits {
	edits := DuckDBColumnEdits{Columns: d.Columns, Changes: d.Changes}
	if d.AuthoringVersion != 4 || len(d.Columns) > DuckDBCreateMaxColumns || len(d.Changes) > DuckDBCreateMaxColumns ||
		!reflect.DeepEqual(d, edits.Draft()) || !d.Valid() {
		return nil
	}
	for _, column := range d.Columns {
		// Existing rows receive the displayed value in the same transaction.
		// A required column without a value uses the separate backfill flow.
		if _, ok := DuckDBColumnDefinition(column, d.Columns); !ok || column.Generated != nil ||
			!column.Nullable && column.Default.Kind == "none" {
			return nil
		}
	}
	for _, c := range d.Changes {
		if c != (ColumnChange{Name: c.Name, RenameTo: c.RenameTo, Type: c.Type, Nullable: c.Nullable, Drop: c.Drop, Default: c.Default}) ||
			c.Type != nil && !duckDBNumericType(DuckDBScalarNativeType(*c.Type)) {
			return nil
		}
	}
	return &edits
}

// Source is empty for typed NULL. Renames address original columns by their
// exact catalog spelling and preserve every local key operand in place.
type DuckDBColumnProjection struct {
	Columns []ObservedColumn
	Sources []string
	Casts   []bool
	Keys    []Key
}

func (edits DuckDBColumnEdits) Project(base Baseline) (*DuckDBColumnProjection, error) {
	if !base.DuckDBReconstruction || !ValidBaseline(base) || DuckDBReconstructionEdits(edits.Draft()) == nil {
		return nil, ErrUnsupported
	}
	protected := make(map[string]bool)
	for _, key := range base.Keys {
		for _, name := range key.Columns {
			protected[name] = true
		}
	}
	changes := make(map[string]ColumnChange)
	for _, change := range edits.Changes {
		changes[change.Name] = change
	}
	old, ok := duckDBStoredColumns(base.Columns)
	if !ok {
		return nil, ErrUnsupported
	}
	projection := &DuckDBColumnProjection{Keys: slices.Clone(base.Keys)}
	renamed := make(map[string]string)
	names := make(map[string]bool)
	add := func(column ObservedColumn, source string, cast bool) bool {
		name := foldDuckDBIdentifier(column.Name)
		if names[name] || len(projection.Columns) >= DuckDBCreateMaxColumns {
			return false
		}
		names[name] = true
		projection.Columns = append(projection.Columns, column)
		projection.Sources = append(projection.Sources, source)
		projection.Casts = append(projection.Casts, cast)
		return true
	}
	for _, column := range base.Columns {
		source := column.Name
		change := changes[source]
		delete(changes, source)
		if protected[source] && (change.Drop || change.Type != nil) {
			return nil, ErrUnsupported
		}
		if change.Drop {
			continue
		}
		if column.DuckDBGeneratedExpression != nil && (change.Default != nil || change.Nullable != nil || change.Type != nil) {
			return nil, ErrUnsupported
		}
		if change.Type != nil {
			target := DuckDBScalarNativeType(*change.Type)
			if !duckDBNumericType(column.NativeType) || target == column.NativeType {
				return nil, ErrUnsupported
			}
			column.NativeType = target
		}
		if change.Nullable != nil {
			if column.Nullable == *change.Nullable || *change.Nullable && duckDBPrimaryCount(base.Keys) == 1 && slices.Contains(base.Keys[0].Columns, source) {
				return nil, ErrUnsupported
			}
			column.Nullable = *change.Nullable
		}
		if change.Default != nil {
			typ, ok := DuckDBScalarDataType(column.NativeType)
			if !ok {
				return nil, ErrUnsupported
			}
			expr, ok := DuckDBDefaultExpression(Column{Name: column.Name, Type: typ, Nullable: column.Nullable, Default: *change.Default})
			if !ok {
				return nil, ErrUnsupported
			}
			var replacement *string
			if expr != "" {
				replacement = &expr
			}
			if reflect.DeepEqual(column.DefaultExpression, replacement) {
				return nil, ErrUnsupported
			}
			column.DefaultExpression = replacement
		}
		if change.RenameTo != nil {
			column.Name = *change.RenameTo
			renamed[source] = column.Name
		}
		if !add(column, source, change.Type != nil) {
			return nil, ErrUnsupported
		}
	}
	if len(changes) != 0 || len(projection.Columns)+len(edits.Columns) == 0 {
		return nil, ErrUnsupported
	}
	for i, c := range projection.Columns {
		if c.DuckDBGeneratedExpression == nil {
			continue
		}
		sourceIndex := slices.IndexFunc(old, func(x Column) bool { return x.Name == projection.Sources[i] })
		if sourceIndex < 0 {
			return nil, ErrUnsupported
		}
		source, ok := DuckDBGeneratedSource(old[sourceIndex], old)
		if !ok || !slices.Contains(projection.Sources, source) {
			return nil, ErrUnsupported
		}
		if to, ok := renamed[source]; ok {
			updated := strings.Replace(*c.DuckDBGeneratedExpression, duckDBColumnIdentifier(source), duckDBColumnIdentifier(to), 1)
			projection.Columns[i].DuckDBGeneratedExpression = &updated
		}
	}
	for _, column := range DuckDBCreateColumns(Draft{Columns: edits.Columns}) {
		if !add(column, "", false) {
			return nil, ErrUnsupported
		}
	}
	for i, key := range projection.Keys {
		operands := slices.Clone(key.Columns)
		for j, name := range operands {
			if replacement, ok := renamed[name]; ok {
				operands[j] = replacement
			}
		}
		projection.Keys[i].Columns = operands
	}
	if !validDuckDBCreatedDefinition(base.Target, projection.Columns, projection.Keys) {
		return nil, ErrUnsupported
	}
	if _, _, ok := DuckDBProjectedMetadata(base, projection.Columns, projection); !ok {
		return nil, ErrUnsupported
	}
	return projection, nil
}
