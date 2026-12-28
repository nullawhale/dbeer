//go:build cgo && darwin && arm64

package duckdb

import (
	"strings"

	"dbeer/helper/internal/tableedit"
)

// A CREATE observation can include more facts than a plain editable table.
// This query is used only with the exact typed intent inside its transaction.
const reviewedCreateDefinition = reviewedReconstructionTarget + reviewedTableColumnIdentity + `
    c.column_default, COALESCE(system.main.list_position(p.ordinals, c.column_index - 1), 0)::BIGINT,
    system.main.len(p.ordinals)::BIGINT, c.is_generated, c.generation_expression` +
	reviewedStoredTableColumns + reviewedChangeNoSecondaryIndexes +
	` AND NOT EXISTS (SELECT 1 FROM target_constraints WHERE constraint_type NOT IN ('PRIMARY KEY','NOT NULL','UNIQUE','FOREIGN KEY'))`

func observedDuckDBColumn(c tableedit.Column, columns []tableedit.Column, defaultValue, generated, expression any) bool {
	if c.Generated == nil {
		expected, ok := tableedit.DuckDBDefaultExpression(c)
		return ok && generated == false && expression == nil && (expected == "" && defaultValue == nil || expected != "" && defaultValue == expected)
	}
	source, ok := tableedit.DuckDBGeneratedSource(c, columns)
	expr, isText := expression.(string)
	if !ok || !isText || generated != true || defaultValue != expr {
		return false
	}

	// DuckDB displays a virtual column with a cast to its declared type.
	// The catalog can omit quotes around a simple identifier.
	native := tableedit.DuckDBScalarNativeType(c.Type)
	want := "CAST(" + c.Generated.Expression + " AS " + native + ")"
	if expr == want {
		return true
	}
	for i := range len(source) {
		if !schemaDDLWordByte(source[i]) || i == 0 && source[i] >= '0' && source[i] <= '9' {
			return false
		}
	}
	return expr == strings.Replace(want, quoteCatalogIdentifier(source), source, 1)
}
