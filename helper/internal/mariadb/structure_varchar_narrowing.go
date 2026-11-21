package mariadb

import (
	"errors"
	"strconv"

	"dbeer/helper/internal/tableedit"
)

const mariaDBVarcharNarrowingCheck = "mariadb-varchar-length"

var errMariaDBVarcharNarrowingScope = errors.New("MariaDB VARCHAR narrowing requires one independent utf8mb4_bin column with DEFAULT NULL, an original length between 2 and 63, and explicitly DYNAMIC InnoDB with verified strict COPY controls.")

func mariaDBVarcharNarrowingReview(b tableedit.Baseline, change tableedit.ColumnChange) (string, tableedit.ValidationCheck, error) {
	var check tableedit.ValidationCheck
	oldLength, collation, err := mariaDBVarcharLengthSource(b, change, errMariaDBVarcharNarrowingScope)
	if err != nil {
		return "", check, err
	}
	length := change.Type.Length
	if collation != "utf8mb4_bin" || length >= oldLength || oldLength > 63 ||
		!mariaDBStructureModeHas(b, "NO_ENGINE_SUBSTITUTION") || mariaDBStructureModeHas(b, "NO_DIR_IN_CREATE") {
		return "", check, errMariaDBVarcharNarrowingScope
	}
	definition := mariaDBVarcharLengthDefinition(change.Name, length, collation)
	q := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	count := "SET STATEMENT lock_wait_timeout=5, max_statement_time=30 FOR\nSELECT CAST(COUNT(*) AS CHAR) FROM " + q +
		" WHERE CHAR_LENGTH(" + QuoteIdentifier(change.Name) + ") > " + strconv.Itoa(length) + ";"
	check = tableedit.ValidationCheck{ID: mariaDBVarcharNarrowingCheck, Summary: "Existing-value character length for " + change.Name, SQL: &count,
		Risks: []string{"A bounded read-lock scan counts exact non-NULL values longer than the target, including trailing spaces. Apply repeats this check under the write lock."}}
	return mariaDBModifyColumnPrefix(b) + definition + mariaDBModifyColumnCopySuffix, check, nil
}
