package mariadb

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

func mariaDBCollationChange(c tableedit.ColumnChange) bool {
	return c.Collation != nil && c == (tableedit.ColumnChange{Name: c.Name, Collation: c.Collation})
}

func mariaDBIndependentCollation(name string) bool {
	return name == "utf8mb4_bin" || name == "utf8mb4_unicode_ci"
}

var errMariaDBCollationScope = errors.New("MariaDB collation review requires one independent visible, uncommented VARCHAR with DEFAULT NULL and an explicit utf8mb4_bin or utf8mb4_unicode_ci declaration on an ordinary InnoDB table.")

func mariaDBCollationReview(b tableedit.Baseline, change tableedit.ColumnChange) (string, error) {
	if !mariaDBCollationChange(change) || change.Collation.Schema != "" || !mariaDBIndependentCollation(change.Collation.Name) ||
		b.NativeTargetID == "" || mariaDBCheckDropTable(b) != nil ||
		!b.Facts.Table.Options.Complete || b.Facts.Table.Collation.Value == nil ||
		b.Facts.Table.Collation.Value.Name == change.Collation.Name ||
		len(b.Facts.Incoming) != 0 ||
		mariaDBStructureModeHas(b, "EMPTY_STRING_IS_NULL") || mariaDBStructureModeHas(b, "ORACLE") ||
		!mariaDBStructureModeHas(b, "STRICT_ALL_TABLES") && !mariaDBStructureModeHas(b, "STRICT_TRANS_TABLES") {
		return "", errMariaDBCollationScope
	}
	if err := tableedit.CheckRename(b, change.Name); err != nil {
		return "", err
	}
	selected, ok := tableedit.FindColumn(b, change.Name)
	if !ok || selected.Type.Value == nil || selected.Type.Value.Ref.Name != "varchar" ||
		selected.Type.Value.Modifiers.Value == nil || selected.Type.Value.Modifiers.Value.Length == nil ||
		selected.Nullable.Value == nil || !*selected.Nullable.Value || selected.Visible.Value == nil || !*selected.Visible.Value ||
		selected.Comment.Value != nil && *selected.Comment.Value != "" ||
		selected.Default.Value == nil || (selected.Default.Value.Kind != "none" && selected.Default.Value.Kind != "sqlNull") ||
		selected.Charset.Value == nil || *selected.Charset.Value != "utf8mb4" ||
		selected.Collation.Value == nil || selected.Collation.Value.Schema != "" ||
		!mariaDBIndependentCollation(selected.Collation.Value.Name) || selected.Collation.Value.Name == change.Collation.Name {
		return "", errMariaDBCollationScope
	}
	for _, setting := range []sc.Option{{Name: "checkConstraintChecks", Value: "1"}, {Name: "innodbStrictMode", Value: "1"}} {
		if !slices.Contains(b.Facts.EngineContext, setting) {
			return "", errMariaDBCollationScope
		}
	}
	for _, key := range b.Keys {
		if !key.Supported || (key.Kind != "primary" && key.Kind != "unique") || slices.Contains(key.Columns, change.Name) {
			return "", errMariaDBCollationScope
		}
	}
	for _, index := range b.Indexes {
		if !index.Supported || slices.Contains(index.Columns, change.Name) {
			return "", errMariaDBCollationScope
		}
	}
	for _, constraint := range b.Facts.Table.Constraints.Items {
		if constraint.Kind.Value == nil || (*constraint.Kind.Value != "p" && *constraint.Kind.Value != "u") {
			return "", errMariaDBCollationScope
		}
	}
	for _, dep := range b.Facts.Table.Dependencies.Items {
		if dep.To == selected.Ref && !(dep.Kind == "catalogReference" && dep.From == b.Facts.Table.Ref) {
			return "", errMariaDBCollationScope
		}
	}
	for _, column := range b.Facts.Table.Columns.Items {
		if column.Type.Value == nil || !mariaDBBackfillRetainedType(column.Type.Value.Ref.Name) ||
			column.Generated.Value == nil || column.Generated.Value.Kind != "none" ||
			column.Identity.Value == nil || column.Identity.Value.Kind != "none" ||
			column.Default.Value == nil || (column.Default.Value.Kind != "none" && column.Default.Value.Kind != "sqlNull" && column.Default.Value.Kind != "literal") ||
			column.OnUpdate.State != "known" || column.OnUpdate.Value != nil {
			return "", errMariaDBCollationScope
		}
	}
	native, ok := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table)
	if !ok {
		return "", errMariaDBCollationScope
	}
	tokens := native.columnSource[change.Name]
	if !mariaDBNativeCollationSlot(tokens) || !mariaDBNativeWord(tokens[9], selected.Collation.Value.Name) ||
		tokens[3].value != strconv.FormatInt(*selected.Type.Value.Modifiers.Value.Length, 10) {
		return "", errMariaDBCollationScope
	}
	for i := 1; i < len(tokens); i++ {
		if strings.TrimSpace(b.NativeDefinition[tokens[i-1].end:tokens[i].start]) != "" {
			return "", errMariaDBCollationScope
		}
	}
	// Replay the exact visible column declaration with only the collation token replaced.
	begin, slot, end := tokens[0].start, tokens[9], tokens[len(tokens)-1].end
	definition := b.NativeDefinition[begin:slot.start] + change.Collation.Name + b.NativeDefinition[slot.end:end]
	qualified := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	return mariaDBDDLPrefix + "ALTER TABLE " + qualified + " MODIFY COLUMN " + definition + ", ALGORITHM=INSTANT, LOCK=NONE;", nil
}

func mariaDBNativeCollationSlot(ts []mariaIndexMetadataToken) bool {
	return len(ts) == 12 && ts[0].kind == "identifier" &&
		mariaDBNativeWord(ts[1], "VARCHAR") && ts[2].value == "(" && ts[3].kind == "word" && ts[4].value == ")" &&
		mariaDBNativeWord(ts[5], "CHARACTER") && mariaDBNativeWord(ts[6], "SET") && mariaDBNativeWord(ts[7], "utf8mb4") &&
		mariaDBNativeWord(ts[8], "COLLATE") && ts[9].kind == "word" && mariaDBIndependentCollation(strings.ToLower(ts[9].value)) &&
		mariaDBNativeWord(ts[10], "DEFAULT") && mariaDBNativeWord(ts[11], "NULL")
}
