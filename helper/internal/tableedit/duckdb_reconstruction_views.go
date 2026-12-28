package tableedit

import (
	"reflect"
	"slices"
	"strings"
)

// Columns are source names in projection order. The durable proof covers
// the view definition (including aliases), projected types and annotations.
// Stored SQL is never sent back as a command or evaluated by the preview.
type DuckDBReconstructionView struct {
	Name             string   `json:"name"`
	Table            string   `json:"table"`
	Columns          []string `json:"columns"`
	DefinitionDigest string   `json:"definitionDigest"`
}

func duckDBProjectionName(name string) bool {
	if len(name) == 0 || len(name) > 63 || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

func validDuckDBViews(base Baseline) bool {
	if base.DuckDBViews == nil {
		return true
	}
	if len(base.DuckDBViews) == 0 || len(base.DuckDBViews) > 16 {
		return false
	}
	previous := ""
	for _, view := range base.DuckDBViews {
		if view.Name <= previous || !duckDBProjectionName(view.Name) || !duckDBProjectionName(view.Table) ||
			view.Name == view.Table || strings.EqualFold(view.Name, base.Target.Table) || !IsDigest(view.DefinitionDigest) ||
			len(view.Columns) == 0 || len(view.Columns) > DuckDBCreateMaxColumns {
			return false
		}
		previous = view.Name
		for i, col := range view.Columns {
			if !duckDBProjectionName(col) || slices.Contains(view.Columns[:i], col) {
				return false
			}
			if strings.EqualFold(view.Table, base.Target.Table) && (view.Table != base.Target.Table ||
				!slices.ContainsFunc(base.Columns, func(c ObservedColumn) bool {
					return c.Name == col && c.DuckDBGeneratedExpression == nil
				})) {
				return false
			}
		}
	}
	for _, view := range base.DuckDBViews {
		if slices.ContainsFunc(base.DuckDBViews, func(other DuckDBReconstructionView) bool { return other.Name == view.Table }) {
			return false
		}
	}
	return true
}

// Dropping a column and adding a different column with the same spelling
// must not silently retarget a view. Track original identities as well as types.
func preservedDuckDBViews(base Baseline, columns []ObservedColumn, edits *DuckDBColumnProjection) bool {
	if !validDuckDBViews(base) || edits != nil && len(edits.Sources) != len(columns) {
		return false
	}
	for _, view := range base.DuckDBViews {
		if view.Table != base.Target.Table {
			continue
		}
		for _, name := range view.Columns {
			original := slices.IndexFunc(base.Columns, func(c ObservedColumn) bool { return c.Name == name })
			next := slices.IndexFunc(columns, func(c ObservedColumn) bool { return c.Name == name })
			if original < 0 || next < 0 || edits != nil && edits.Sources[next] != name || !reflect.DeepEqual(base.Columns[original], columns[next]) {
				return false
			}
		}
	}
	return true
}
