package mariadb

import (
	"errors"
	"fmt"

	"dbeer/helper/internal/tableedit"
)

const mariaDBCharsetCheck = "mariadb-charset-roundtrip"

var errMariaDBCharsetScope = errors.New("MariaDB charset conversion requires one independent visible, uncommented VARCHAR(1–255) DEFAULT NULL with explicit utf8mb4_bin or latin1_bin on an ordinary InnoDB table.")
var errMariaDBCharsetValues = errors.New("Some non-NULL values cannot round-trip byte-for-byte in the target character set.")

func mariaDBCharsetPair(charset, collation string) bool {
	return charset == "utf8mb4" && collation == "utf8mb4_bin" || charset == "latin1" && collation == "latin1_bin"
}

func mariaDBCharsetChange(change tableedit.ColumnChange) bool {
	return change.Charset != nil && change.Collation != nil && change.Collation.Schema == "" &&
		mariaDBCharsetPair(*change.Charset, change.Collation.Name) &&
		change == (tableedit.ColumnChange{Name: change.Name, Charset: change.Charset, Collation: change.Collation})
}

type mariaDBCharsetConversion struct {
	column, target string
}

func (c mariaDBCharsetConversion) projection() string {
	return "CONVERT(" + QuoteIdentifier(c.column) + " USING " + c.target + ")"
}

func mariaDBCharsetReview(b tableedit.Baseline, change tableedit.ColumnChange) (string, tableedit.ValidationCheck, mariaDBCharsetConversion, error) {
	if !mariaDBCharsetChange(change) {
		return "", tableedit.ValidationCheck{}, mariaDBCharsetConversion{}, errMariaDBCharsetScope
	}
	sql, err := mariaDBVarcharEncodingReview(b, change, true)
	if err != nil {
		return "", tableedit.ValidationCheck{}, mariaDBCharsetConversion{}, err
	}
	selected, _ := tableedit.FindColumn(b, change.Name)
	encoding := mariaDBCharsetConversion{column: change.Name, target: *change.Charset}
	qualified := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	count := fmt.Sprintf("SET STATEMENT lock_wait_timeout=5, max_statement_time=30 FOR\nSELECT CAST(COUNT(*) AS CHAR) FROM %s WHERE NOT (BINARY HEX(%s) <=> BINARY HEX(CONVERT(%s USING %s)));",
		qualified, QuoteIdentifier(change.Name), encoding.projection(), *selected.Charset.Value)
	return sql, tableedit.ValidationCheck{ID: mariaDBCharsetCheck, Summary: "Exact character representability for " + change.Name, SQL: &count,
		Risks: []string{"A bounded read counts values whose original native bytes differ after a two-way conversion. Apply repeats this check under the write lock."}}, encoding, nil
}

func mariaDBCharsetCandidate(b tableedit.Baseline, column tableedit.ObservedColumn) string {
	if column.Charset == nil || column.Collation == nil || !mariaDBCharsetPair(*column.Charset, column.Collation.Name) {
		return ""
	}
	target := "utf8mb4"
	if *column.Charset == target {
		target = "latin1"
	}
	change := tableedit.ColumnChange{Name: column.Name, Charset: &target, Collation: &tableedit.TypeReference{Name: target + "_bin"}}
	sql, _, _, err := mariaDBCharsetReview(b, change)
	expected := mariaDBModifyColumnPrefix(b) + QuoteIdentifier(column.Name) + " " + column.NativeType + " CHARACTER SET " +
		target + " COLLATE " + target + "_bin DEFAULT NULL" + mariaDBModifyColumnCopySuffix
	if err != nil || sql != expected {
		return ""
	}
	return *column.Charset
}
