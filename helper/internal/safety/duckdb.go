package safety

var duckDBReadFunctions = names("RANGE GENERATE_SERIES UNNEST LIST ARRAY_AGG LIST_VALUE STRUCT_PACK MAP MAP_FROM_ENTRIES UNION_VALUE ENCODE DECODE HEX UNHEX FROM_HEX TYPEOF DATE_TRUNC DATE_PART CURRENT_DATABASE CURRENT_SCHEMA")

func classifyDuckDB(tokens []token, depth int) (Kind, string) {
	switch tokens[0].text {
	case "WITH":
		return classifyWith("duckdb", tokens, depth)
	case "SELECT", "VALUES":
		if len(tokens) > 1 {
			return inspectQuery("duckdb", tokens, depth)
		}
	case "SHOW", "DESCRIBE", "DESC":
		if words(tokens, "SHOW", "ALL", "TABLES") {
			return Read, "read"
		}
		name := tokens[1:]
		if len(name) != 1 && len(name) != 3 && len(name) != 5 {
			break
		}
		for i, part := range name {
			if i%2 == 0 && !isName(part) || i%2 != 0 && part.text != "." {
				return Unknown, "unsupported_duckdb_statement"
			}
		}
		return Read, "read"
	}
	return Unknown, "unsupported_duckdb_statement"
}
