package tableedit

import (
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

// Comments follow the baseline column order. A nil element means no
// annotation. The empty string is distinct from an absent comment.
type DuckDBComments struct {
	Table   *string   `json:"table,omitempty"`
	Columns []*string `json:"columns"`
}

func validDuckDBComments(comments *DuckDBComments, count int) bool {
	if comments == nil {
		return true
	}
	if len(comments.Columns) != count {
		return false
	}
	present := false
	for _, text := range append(slices.Clone(comments.Columns), comments.Table) {
		if text == nil {
			continue
		}
		if len(*text) > 4096 || !utf8.ValidString(*text) || strings.ContainsRune(*text, 0) {
			return false
		}
		present = true
	}
	return present
}

func validDuckDBReconstructionIndexes(indexes []Index, columns []ObservedColumn) bool {
	if len(indexes) > MaxDuckDBARTIndexes {
		return false
	}
	used := make(map[string]bool, len(indexes))
	for i, index := range indexes {
		name := foldDuckDBIdentifier(index.Name)
		if i > 0 && indexes[i-1].Name >= index.Name || used[name] || !ValidDuckDBARTIndex(index, columns) {
			return false
		}
		used[name] = true
		for _, column := range columns {
			if column.DuckDBGeneratedExpression != nil && slices.Contains(index.Columns, column.Name) {
				return false
			}
		}
	}
	return true
}

// Project comments and ordered ART operands by original column identity.
// An index on a dropped column must be removed in its own reviewed operation.
func DuckDBProjectedMetadata(base Baseline, columns []ObservedColumn, edits *DuckDBColumnProjection) ([]Index, *DuckDBComments, bool) {
	if !preservedDuckDBViews(base, columns, edits) || !validDuckDBComments(base.DuckDBComments, len(base.Columns)) || !validDuckDBReconstructionIndexes(base.Indexes, base.Columns) ||
		edits != nil && len(edits.Sources) != len(columns) {
		return nil, nil, false
	}
	var annotations *DuckDBComments
	if base.DuckDBComments != nil {
		annotations = &DuckDBComments{Table: base.DuckDBComments.Table, Columns: make([]*string, len(columns))}
	}
	bySource := make(map[string]string, len(columns))
	for i, c := range columns {
		source := c.Name
		if edits != nil {
			source = edits.Sources[i]
		}
		if source == "" {
			continue
		}
		bySource[source] = c.Name
		if annotations != nil {
			if n := slices.IndexFunc(base.Columns, func(original ObservedColumn) bool { return original.Name == source }); n >= 0 {
				annotations.Columns[i] = base.DuckDBComments.Columns[n]
			}
		}
	}
	if annotations != nil && !validDuckDBComments(annotations, len(columns)) {
		annotations = nil
	}
	indexes := slices.Clone(base.Indexes)
	for i, index := range base.Indexes {
		indexes[i].Columns = slices.Clone(index.Columns)
		var terms []DuckDBARTTerm
		if index.Definition != nil {
			var ok bool
			terms, ok = DuckDBARTTerms(index.Definition, base.Columns)
			if !ok {
				return nil, nil, false
			}
		}
		for j, source := range index.Columns {
			name, ok := bySource[source]
			if !ok {
				return nil, nil, false
			}
			indexes[i].Columns[j] = name
			if terms != nil {
				terms[j].Column = name
			}
		}
		if terms != nil {
			indexes[i].Definition = DuckDBARTDefinition(terms)
		}
	}
	return indexes, annotations, validDuckDBReconstructionIndexes(indexes, columns)
}

func duckDBReconstructionMetadataMatches(before, after Baseline, edits *DuckDBColumnEdits) bool {
	var projection *DuckDBColumnProjection
	if edits != nil {
		var err error
		projection, err = edits.Project(before)
		if err != nil {
			return false
		}
	}
	indexes, annotations, ok := DuckDBProjectedMetadata(before, after.Columns, projection)
	return ok && reflect.DeepEqual(before.DuckDBViews, after.DuckDBViews) && reflect.DeepEqual(annotations, after.DuckDBComments) &&
		slices.EqualFunc(indexes, after.Indexes, func(a, b Index) bool { return reflect.DeepEqual(a, b) })
}
