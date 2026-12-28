//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"strings"

	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

func artBuiltinName(name string) bool {
	switch name {
	case "lower", "upper", "trim", "length", "year":
		return true
	}
	return false
}

// Accept only the complete native serialization of qualified built-ins. An
// unqualified function could refer to a database-local macro with that name.
func parseARTExpressions(table sc.Ref, name string, unique bool, ddl string, columns map[string]sc.Ref) []tableedit.DuckDBARTTerm {
	rest := schemaARTBody(table, name, unique, ddl)
	seen := map[sc.Ref]bool{}
	computed := false
	var terms []tableedit.DuckDBARTTerm
	for rest != "" && len(terms) < tableedit.DuckDBCreateMaxColumns {
		var term tableedit.DuckDBARTTerm
		if body, ok := strings.CutPrefix(rest, `("system".main.`); ok {
			function, tail := schemaARTIdentifier(body)
			if !artBuiltinName(function) {
				return nil
			}
			term.Function = function
			rest, ok = strings.CutPrefix(tail, "(")
			if !ok {
				return nil
			}
			computed = true
		}
		input, tail := schemaARTIdentifier(rest)
		ref, exists := columns[foldCatalogIdentifier(input)]
		if !exists || seen[ref] {
			return nil
		}
		seen[ref] = true
		term.Column = ref.Name
		terms = append(terms, term)
		if term.Function != "" {
			var ok bool
			tail, ok = strings.CutPrefix(tail, "))")
			if !ok {
				return nil
			}
		}
		if computed && tail == ");" {
			return terms
		}
		var ok bool
		rest, ok = strings.CutPrefix(tail, ", ")
		if !ok {
			return nil
		}
	}
	return nil
}

// DuckDBARTTerms has already validated each function against its input type.
func renderARTExpressions(terms []tableedit.DuckDBARTTerm) []string {
	keys := make([]string, len(terms))
	for i, term := range terms {
		keys[i] = quoteCatalogIdentifier(term.Column)
		if term.Function != "" {
			if !artBuiltinName(term.Function) {
				return nil
			}
			keys[i] = "(system.main." + term.Function + "(" + keys[i] + "))"
		}
	}
	return keys
}

// Compute in DuckDB so case folding, date extraction and tuple equality use
// exactly the same implementation as CREATE INDEX. Skip tuples containing NULL.
func (s *Session) checkARTExpressions(ctx context.Context, base tableedit.Baseline, edit tableedit.IndexEdit) bool {
	if edit.Definition == nil {
		return true
	}
	terms, ok := tableedit.DuckDBARTTerms(edit.Definition, base.Columns)
	if !ok {
		return false
	}
	keys := renderARTExpressions(terms)
	qualified := catalogRelation{database: base.DuckDBCatalog}.name(base.Target.Schema, base.Target.Table, true)
	filter := " FROM " + qualified + " WHERE " + strings.Join(keys, " IS NOT NULL AND ") + " IS NOT NULL"
	if !edit.Unique {
		_, _, err := s.catalogQuery(ctx, "SELECT system.main.count(*)"+filter)
		return err == nil
	}
	_, rows, err := s.catalogQuery(ctx, "SELECT 1"+filter+" GROUP BY "+strings.Join(keys, ", ")+" HAVING system.main.count(*) > 1 LIMIT 1")
	return err == nil && len(rows) == 0
}
