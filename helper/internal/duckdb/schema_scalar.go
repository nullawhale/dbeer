//go:build cgo && darwin && arm64

package duckdb

import (
	"strings"
	"unicode/utf8"
)

// The catalog type name omits column collation. Native CREATE text retains
// explicit collations, including those inherited by CREATE TABLE AS SELECT.
func duckDBPlainScalarDefinition(ddl string, excluded ...string) bool {
	if len(ddl) > 256<<10 || !utf8.ValidString(ddl) || strings.ContainsRune(ddl, 0) ||
		!strings.HasPrefix(ddl, "CREATE TABLE ") || !strings.HasSuffix(ddl, ");") {
		return false
	}
	for i := 0; i < len(ddl); {
		ch := ddl[i]
		if ch == '\'' || ch == '"' {
			i++
			for {
				end := strings.IndexByte(ddl[i:], ch)
				if end < 0 {
					return false
				}
				i += end + 1
				if i == len(ddl) || ddl[i] != ch {
					break
				}
				i++
			}
		} else if schemaDDLWordByte(ch) {
			start := i
			for i < len(ddl) && schemaDDLWordByte(ddl[i]) {
				i++
			}
			word := ddl[start:i]
			if strings.EqualFold(word, "COLLATE") {
				return false
			}
			for _, keyword := range excluded {
				if strings.EqualFold(word, keyword) {
					return false
				}
			}
		} else {
			if strings.HasPrefix(ddl[i:], "--") || strings.HasPrefix(ddl[i:], "/*") {
				return false
			}
			i++
		}
	}
	return true
}

func schemaDDLWordByte(ch byte) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' ||
		ch >= '0' && ch <= '9' || ch == '_' || ch == '$' || ch >= utf8.RuneSelf
}
