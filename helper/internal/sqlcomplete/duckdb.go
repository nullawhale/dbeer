package sqlcomplete

import (
	"strconv"
	"strings"

	"dbeer/helper/internal/duckscalar"
)

// Metadata and text are supplied by the editor. No server lookup or implicit
// cross-catalog qualification is allowed during offline completion.
func duckDBJoinEdges(left, right Relation, from, to string, add func(string, string, string)) {
	if left.Kind != "table" || right.Kind != "table" || left.Schema == "" || right.Schema == "" ||
		left.ColumnTypeEntries == nil || right.ColumnTypeEntries == nil {
		return
	}
	for _, key := range left.ForeignKeys {
		if !keyTarget(key, right) || len(key.Columns) == 0 || len(key.Columns) > 32 ||
			key.Origin != "logical" && (key.Origin != "declared" || left.Schema != right.Schema) {
			continue
		}
		parts := make([]string, 0, len(key.Columns))
		for _, pair := range key.Columns {
			typ := left.nativeType(pair.Source)
			if typ == "" || typ != right.nativeType(pair.Target) ||
				!duckDBColumnIdentity(left, pair.Source) || !duckDBColumnIdentity(right, pair.Target) ||
				!duckDBJoinType(typ) {
				break
			}
			a := quoteIdentifier(from, "duckdb") + "." + quoteIdentifier(pair.Source, "duckdb")
			b := quoteIdentifier(to, "duckdb") + "." + quoteIdentifier(pair.Target, "duckdb")
			// Native text keys use byte identity even with a display collation.
			if typ == "VARCHAR" {
				a += " COLLATE \"binary\""
				b += " COLLATE \"binary\""
			}
			parts = append(parts, a+" = "+b)
		}
		if len(parts) == len(key.Columns) {
			add(strings.Join(parts, " AND "), renderJoinPredicate(key, from, to, "duckdb", func(value string) string { return value }), keyDetail(key))
		}
	}
}

func duckDBColumnIdentity(relation Relation, name string) bool {
	matches := 0
	folded := sqliteIdentifierFold(name)
	for _, column := range relation.Columns {
		if sqliteIdentifierFold(column) == folded {
			if column != name {
				return false
			}
			matches++
		}
	}
	return matches == 1
}

func duckDBJoinType(typ string) bool {
	if duckscalar.ValueKind(typ) != "" {
		return true
	}
	switch typ {
	case "INTEGER", "BIGINT", "BLOB", "VARCHAR":
		return true
	}
	if !strings.HasPrefix(typ, "DECIMAL(") || !strings.HasSuffix(typ, ")") {
		return false
	}
	width, scale, ok := strings.Cut(typ[8:len(typ)-1], ",")
	w, e1 := strconv.Atoi(width)
	s, e2 := strconv.Atoi(scale)
	return ok && e1 == nil && e2 == nil && w > 0 && w <= 38 && s >= 0 && s <= w && strconv.Itoa(w) == width && strconv.Itoa(s) == scale
}
