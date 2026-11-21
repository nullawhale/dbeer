package mariadb

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"dbeer/helper/internal/adapter"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

const mariaDBVirtualExpressionSuffix = ", ALGORITHM=INSTANT, LOCK=NONE;"

var errMariaDBVirtualExpressionScope = errors.New("MariaDB can replace only one existing visible, uncommented signed INT or BIGINT VIRTUAL expression on an ordinary InnoDB table with complete, dependency-free metadata.")

func mariaDBVirtualExpressionColumn(ctx context.Context, b tableedit.Baseline, name string) (sc.Column, string, error) {
	outside := errMariaDBVirtualExpressionScope
	if b.Target.Create || b.NativeTargetID == "" || b.Advanced != nil || b.Facts == nil || !b.Facts.Proof ||
		b.Facts.Table.Storage.Value == nil || *b.Facts.Table.Storage.Value != "InnoDB" ||
		!b.Facts.Table.Columns.Complete || !b.Facts.Table.Indexes.Complete || !b.Facts.Table.Constraints.Complete ||
		!b.Facts.Table.Options.Complete || !b.Facts.Table.Dependencies.Complete ||
		len(b.Facts.Table.Indexes.Items)+len(b.Facts.Table.Constraints.Items)+len(b.Facts.Incoming) != 0 {
		return sc.Column{}, "", outside
	}
	selected, ok := tableedit.FindColumn(b, name)
	if !ok || selected.Generated.Value == nil || selected.Generated.Value.Kind != "virtual" || selected.Generated.Value.Expression == nil ||
		selected.Type.Value == nil || selected.Type.Value.Modifiers.Value == nil || selected.Type.Value.Modifiers.Value.Unsigned ||
		selected.Type.Value.Modifiers.Value.Zerofill || selected.Type.Value.Ref.Name != "int" && selected.Type.Value.Ref.Name != "bigint" ||
		selected.Visible.Value == nil || !*selected.Visible.Value || selected.Comment.Value != nil && *selected.Comment.Value != "" {
		return sc.Column{}, "", outside
	}
	width := selected.Type.Value.Modifiers.Value.Length
	if width == nil || *width < 1 || *width > 255 {
		return sc.Column{}, "", outside
	}
	for _, dependents := range b.Facts.Dependents {
		if len(dependents) != 0 {
			return sc.Column{}, "", outside
		}
	}
	if mariaDBStructureModeHas(b, "EMPTY_STRING_IS_NULL") || mariaDBStructureModeHas(b, "ORACLE") {
		return sc.Column{}, "", outside
	}
	if !mariaDBStructureModeHas(b, "STRICT_ALL_TABLES") && !mariaDBStructureModeHas(b, "STRICT_TRANS_TABLES") {
		return sc.Column{}, "", errors.New("Replacing a MariaDB VIRTUAL expression requires an already active strict SQL mode.")
	}
	if _, ok := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table); !ok {
		return sc.Column{}, "", outside
	}
	for _, column := range b.Facts.Table.Columns.Items {
		if column.Type.Value == nil || !mariaDBBackfillRetainedType(column.Type.Value.Ref.Name) ||
			column.Generated.Value == nil || column.Ref != selected.Ref && column.Generated.Value.Kind != "none" ||
			column.Identity.Value == nil || column.Identity.Value.Kind != "none" ||
			column.Default.Value == nil || column.Default.Value.Kind == "expression" ||
			column.OnUpdate.State != "known" || column.OnUpdate.Value != nil {
			return sc.Column{}, "", outside
		}
	}
	if _, err := mariaDBIntegerExpression(b, selected.Generated.Value.Expression.Text, name); err != nil {
		return sc.Column{}, "", outside
	}
	nativeType := selected.Type.Value.Ref.Name + "(" + strconv.FormatInt(*width, 10) + ")"
	// Exercise the same renderer without sending SQL. The paired client reviews
	// a fixed column declaration, so eligibility requires that exact shape.
	probe := tableedit.ColumnChange{Name: name, Generated: &tableedit.Generation{Storage: "virtual", Expression: "0"}}
	sql, err := mariaDBGenerationColumn(ctx, b, probe)
	if err != nil || sql != mariaDBVirtualExpressionSQL(b.Target, name, nativeType, "(0)") {
		return sc.Column{}, "", outside
	}
	return selected, nativeType, nil
}

func mariaDBVirtualExpressionSQL(target tableedit.Target, name, nativeType, slot string) string {
	qualified := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	return "ALTER TABLE " + qualified + " MODIFY COLUMN " + QuoteIdentifier(name) + " " + strings.ToUpper(nativeType) + " GENERATED ALWAYS AS (" + slot + ") VIRTUAL;"
}

func mariaDBVirtualExpressionReview(ctx context.Context, b tableedit.Baseline, change tableedit.ColumnChange) (string, string, error) {
	if change.Generated == nil || change.Generated.Storage != "virtual" || change.RenameTo != nil || change.Drop ||
		change.Type != nil || change.Nullable != nil || change.Default != nil || change.Identity != nil ||
		change.UsingExpression != nil || change.Unsigned != nil || change.Charset != nil || change.Collation != nil {
		return "", "", errMariaDBVirtualExpressionScope
	}
	selected, nativeType, err := mariaDBVirtualExpressionColumn(ctx, b, change.Name)
	if err != nil {
		return "", "", err
	}
	if err := tableedit.CheckChange(b, change); err != nil {
		return "", "", err
	}
	existing := selected.Generated.Value.Expression.Text
	if tableedit.SameCatalogExpression("mariadb", existing, change.Generated.Expression, b.Facts) {
		return "", "", errors.New("Choose a different reviewed VIRTUAL expression.")
	}
	expression, err := mariaDBIntegerExpression(b, change.Generated.Expression, change.Name)
	if err != nil {
		return "", "", err
	}
	sql, err := mariaDBGenerationColumn(ctx, b, change)
	if err != nil {
		return "", "", err
	}
	if sql != mariaDBVirtualExpressionSQL(b.Target, change.Name, nativeType, expression) {
		return "", "", errMariaDBVirtualExpressionScope
	}
	qualified := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	lower, upper := "-2147483648", "2147483647"
	if selected.Type.Value.Ref.Name == "bigint" {
		lower, upper = "-9223372036854775808", "9223372036854775807"
	}
	rangeSQL := "SELECT 1 FROM " + qualified + " WHERE " + expression + " NOT BETWEEN " + lower + " AND " + upper + " LIMIT 1"
	return mariaDBDDLPrefix + strings.TrimSuffix(sql, ";") + mariaDBVirtualExpressionSuffix, rangeSQL, nil
}

func (s *Session) checkMariaDBVirtualExpressionValues(query string) error {
	rows, err := s.work.client.Execute(query)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.RowNumber() != 0 || rows.Warnings != 0 {
		return &adapter.ConnectionError{Category: "validation", Message: "The reviewed VIRTUAL expression does not fit its unchanged signed column type for every existing row."}
	}
	return nil
}
