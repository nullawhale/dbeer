package mariadb

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

const mariaDBDecimalNarrowingCheck = "mariadb-decimal-range"

var errMariaDBDecimalNarrowingScope = errors.New("MariaDB DECIMAL narrowing requires one independent signed DECIMAL with DEFAULT NULL and explicitly DYNAMIC InnoDB. The target must narrow the integral range or scale without widening the other.")

func mariaDBDecimalDefinition(name string, typ tableedit.DataType) string {
	return fmt.Sprintf("%s decimal(%d,%d) DEFAULT NULL", QuoteIdentifier(name), typ.Precision, typ.Scale)
}

func mariaDBDecimalNarrowingReview(b tableedit.Baseline, change tableedit.ColumnChange) (string, tableedit.ValidationCheck, mariaDBStructureProjection, error) {
	refused := func() (string, tableedit.ValidationCheck, mariaDBStructureProjection, error) {
		return "", tableedit.ValidationCheck{}, mariaDBStructureProjection{}, errMariaDBDecimalNarrowingScope
	}
	if change.Type == nil || change.Type.Kind != "numeric" || !change.Type.ValidForEngine("mariadb") || change.Type.Reference != nil ||
		change != (tableedit.ColumnChange{Name: change.Name, Type: change.Type}) || b.NativeTargetID == "" ||
		mariaDBCheckDropColumn(b, change.Name) != nil || tableedit.CheckDropColumn(b, tableedit.Draft{}, change.Name) != nil ||
		mariaDBCheckDropTable(b) != nil ||
		!mariaDBStructureIdentityGrants(b) ||
		(!mariaDBStructureModeHas(b, "STRICT_ALL_TABLES") && !mariaDBStructureModeHas(b, "STRICT_TRANS_TABLES")) ||
		!mariaDBStructureModeHas(b, "NO_ENGINE_SUBSTITUTION") || mariaDBStructureModeHas(b, "NO_DIR_IN_CREATE") ||
		mariaDBStructureModeHas(b, "ORACLE") || mariaDBStructureModeHas(b, "EMPTY_STRING_IS_NULL") ||
		!slices.Contains(b.Facts.EngineContext, sc.Option{Name: "innodbStrictMode", Value: "1"}) {
		return refused()
	}
	selected, exists := tableedit.FindColumn(b, change.Name)
	if !exists || selected.Type.Value == nil || selected.Type.Value.Ref.Name != "decimal" ||
		selected.Visible.Value == nil || !*selected.Visible.Value || selected.Nullable.Value == nil || !*selected.Nullable.Value ||
		selected.Default.Value == nil || selected.Default.Value.Kind != "sqlNull" || selected.Default.Value.Expression != nil ||
		selected.OnUpdate.State != "known" || selected.OnUpdate.Value != nil ||
		selected.Type.Value.Modifiers.Value == nil || selected.Type.Value.Modifiers.Value.Unsigned || selected.Type.Value.Modifiers.Value.Zerofill {
		return refused()
	}
	old, known := tableedit.ColumnType(selected, "mariadb")
	target := *change.Type
	if !known || target.Precision >= old.Precision || target.Scale > old.Scale ||
		target.Precision-target.Scale > old.Precision-old.Scale {
		return refused()
	}
	dynamic := false
	for _, option := range b.Facts.Table.Options.Items {
		switch {
		case option.Name == "createOptions" && strings.EqualFold(option.Value, "row_format=DYNAMIC"):
			dynamic = true
		case option.Name == "comment":
		default:
			return refused()
		}
	}
	for _, index := range b.Indexes {
		if !index.Supported || slices.Contains(index.Columns, change.Name) {
			return refused()
		}
	}
	for _, key := range b.Keys {
		if !key.Supported || slices.Contains(key.Columns, change.Name) {
			return refused()
		}
	}
	clause, ok := mariaDBReorderOriginalClause(b, change.Name)
	if !dynamic || !ok || clause != mariaDBDecimalDefinition(change.Name, old) {
		return refused()
	}

	column := QuoteIdentifier(change.Name)
	bound := "1" + strings.Repeat("0", target.Precision-target.Scale)
	ql := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	query := fmt.Sprintf("SET STATEMENT lock_wait_timeout=5, max_statement_time=30 FOR\nSELECT CAST(COUNT(*) AS CHAR) FROM %s WHERE %s <= -%s OR %s >= %s OR %s <> TRUNCATE(%s,%d);",
		ql, column, bound, column, bound, column, column, target.Scale)
	check := tableedit.ValidationCheck{ID: mariaDBDecimalNarrowingCheck, Summary: "Exact decimal representability for " + change.Name, SQL: &query,
		Risks: []string{"A bounded read-lock scan counts rows outside the target decimal range or with additional nonzero fractional digits. Apply repeats the check under the write lock."}}
	// Normalize only the reviewed decimal value to its proven target scale.
	// The retained rows still distinguish SQL NULL and compare all other bytes.
	projection := mariaDBStructureProjection{column: change.Name, kind: "decimal",
		expression: fmt.Sprintf("CAST(%s AS DECIMAL(%d,%d))", column, target.Precision, target.Scale),
		warning:    errors.New("The exact decimal projection returned a warning.")}
	return mariaDBModifyColumnPrefix(b) + mariaDBDecimalDefinition(change.Name, target) + mariaDBModifyColumnCopySuffix, check, projection, nil
}
