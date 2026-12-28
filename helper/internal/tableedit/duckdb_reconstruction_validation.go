package tableedit

import (
	"context"
	"strconv"
	"strings"
)

// DuckDBReconstructionChecks renders only typed, read-only observations. It
// never runs a conversion, changes a draft, or authorizes a rebuild.
func DuckDBReconstructionChecks(base Baseline, draft Draft) []ValidationCheck {
	if _, err := DuckDBReconstructionColumns(base, draft); err != nil {
		return nil
	}
	quote := func(s string) string { return "\"" + strings.ReplaceAll(s, "\"", "\"\"") + "\"" }
	target := func(t Target) string {
		return quote(base.DuckDBCatalog) + "." + quote(t.Schema) + "." + quote(t.Table)
	}
	table := target(base.Target)
	var checks []ValidationCheck
	add := func(kind, summary, query string) {
		checks = append(checks, ValidationCheck{
			ID:      "duckdb-" + kind + "-" + strconv.Itoa(len(checks)+1),
			Summary: summary, SQL: &query, Risks: []string{"This read can scan the entire table. Apply rechecks the original rows and constraints separately."},
		})
	}
	count := "SELECT system.main.count(*) FROM " + table + " WHERE "
	if key := DuckDBReconstructionKey(draft); key != nil && key.Action != "drop" {
		var names, nonnull, comparisons []string
		for i, k := range key.Columns {
			name := quote(k)
			names = append(names, name)
			nonnull = append(nonnull, name+" IS NOT NULL")
			if key.Kind == "foreign" {
				comparisons = append(comparisons, "p."+quote(key.ReferenceColumns[i])+" = c."+name)
			}
		}
		if key.Kind == "foreign" {
			add("foreign", "Count complete foreign keys with no matching parent.",
				"SELECT system.main.count(*) FROM "+table+" AS c WHERE "+strings.Join(nonnull, " AND ")+
					" AND NOT EXISTS (SELECT 1 FROM "+target(*key.Reference)+" AS p WHERE "+strings.Join(comparisons, " AND ")+")")
		} else {
			add("unique", "Count all rows in duplicate non-NULL key groups.",
				"SELECT system.main.count(*) FROM (SELECT system.main.count(*) OVER (PARTITION BY "+
					strings.Join(names, ", ")+") AS copies FROM "+table+" WHERE "+strings.Join(nonnull, " AND ")+") AS grouped_keys WHERE copies > 1")
		}
		return checks
	}
	for _, change := range draft.Changes {
		name := quote(change.Name)
		if change.Drop {
			add("drop", "Count non-NULL values that dropping "+name+" will discard.", count+name+" IS NOT NULL")
			continue
		}
		if change.Type != nil {
			var source ObservedColumn
			for _, column := range base.Columns {
				if column.Name == change.Name {
					source = column
					break
				}
			}
			native := DuckDBScalarNativeType(*change.Type)
			if !duckDBNumericType(source.NativeType) || !duckDBNumericType(native) {
				return nil
			}
			add("cast", "Count values in "+name+" that overflow or change when converted to "+native+".",
				count+"TRY_CAST(TRY_CAST("+name+" AS "+native+") AS "+source.NativeType+") IS DISTINCT FROM "+name)
		}
		if change.Nullable != nil && !*change.Nullable {
			add("required", "Count NULL values that violate the new requirement on "+name+".", count+name+" IS NULL")
		}
	}
	return checks
}

// CheckedDuckDBPreview preserves the original wire contract unless this
// particular preview explicitly opts in to the additional observations.
func (s *Store) CheckedDuckDBPreview(ctx context.Context, a Adapter, id string, d Draft) (Reply, error) {
	return s.previewContext(ctx, a, id, d, true)
}
