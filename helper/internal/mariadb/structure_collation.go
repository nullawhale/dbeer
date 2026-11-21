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
	if !mariaDBCollationChange(change) || change.Collation.Schema != "" || !mariaDBIndependentCollation(change.Collation.Name) {
		return "", errMariaDBCollationScope
	}
	return mariaDBVarcharEncodingReview(b, change, false)
}

func mariaDBVarcharEncodingReview(b tableedit.Baseline, change tableedit.ColumnChange, convertCharset bool) (string, error) {
	scope := errMariaDBCollationScope
	if convertCharset {
		scope = errMariaDBCharsetScope
	}
	selected, tokens, err := mariaDBIndependentVarcharSource(b, change.Name, scope)
	if err != nil {
		return "", err
	}
	if b.Facts.Table.Collation.Value == nil || b.Facts.Table.Collation.Value.Name == change.Collation.Name ||
		selected.Collation.Value.Name == change.Collation.Name {
		return "", scope
	}
	sourceCharset := *selected.Charset.Value
	if convertCharset {
		width := *selected.Type.Value.Modifiers.Value.Length
		if sourceCharset == *change.Charset || !mariaDBCharsetPair(sourceCharset, selected.Collation.Value.Name) ||
			width < 1 || width > 255 || !mariaDBStructureIdentityGrants(b) || !mariaDBStructureModeHas(b, "NO_ENGINE_SUBSTITUTION") ||
			mariaDBStructureModeHas(b, "NO_DIR_IN_CREATE") {
			return "", scope
		}
		for _, option := range b.Facts.Table.Options.Items {
			if option.Name != "comment" && !(option.Name == "createOptions" && strings.EqualFold(option.Value, "row_format=DYNAMIC")) {
				return "", scope
			}
		}
	} else if sourceCharset != "utf8mb4" || !mariaDBIndependentCollation(selected.Collation.Value.Name) {
		return "", scope
	}
	// Preserve the native column definition around the exact encoding slots.
	begin, collation, end := tokens[0].start, tokens[9], tokens[len(tokens)-1].end
	decl := b.NativeDefinition
	definition := decl[begin:collation.start] + change.Collation.Name + decl[collation.end:end]
	suffix := ", ALGORITHM=INSTANT, LOCK=NONE;"
	if convertCharset {
		charset := tokens[7]
		definition = QuoteIdentifier(change.Name) + decl[tokens[0].end:charset.start] + *change.Charset +
			decl[charset.end:collation.start] + change.Collation.Name + decl[collation.end:end]
		suffix = mariaDBModifyColumnCopySuffix
	}
	return mariaDBModifyColumnPrefix(b) + definition + suffix, nil
}

func mariaDBIndependentVarcharSource(b tableedit.Baseline, name string, scope error) (sc.Column, []mariaIndexMetadataToken, error) {
	if b.NativeTargetID == "" || mariaDBCheckDropTable(b) != nil ||
		!b.Facts.Table.Options.Complete || len(b.Facts.Incoming) != 0 ||
		mariaDBStructureModeHas(b, "EMPTY_STRING_IS_NULL") || mariaDBStructureModeHas(b, "ORACLE") ||
		!mariaDBStructureModeHas(b, "STRICT_ALL_TABLES") && !mariaDBStructureModeHas(b, "STRICT_TRANS_TABLES") {
		return sc.Column{}, nil, scope
	}
	if err := tableedit.CheckRename(b, name); err != nil {
		return sc.Column{}, nil, err
	}
	selected, ok := tableedit.FindColumn(b, name)
	if !ok || selected.Type.Value == nil || selected.Type.Value.Ref.Name != "varchar" ||
		selected.Type.Value.Modifiers.Value == nil || selected.Type.Value.Modifiers.Value.Length == nil ||
		selected.Nullable.Value == nil || !*selected.Nullable.Value || selected.Visible.Value == nil || !*selected.Visible.Value ||
		selected.Comment.Value != nil && *selected.Comment.Value != "" ||
		selected.Default.Value == nil || (selected.Default.Value.Kind != "none" && selected.Default.Value.Kind != "sqlNull") ||
		selected.Charset.Value == nil || selected.Collation.Value == nil || selected.Collation.Value.Schema != "" {
		return sc.Column{}, nil, scope
	}
	for _, setting := range []sc.Option{{Name: "checkConstraintChecks", Value: "1"}, {Name: "innodbStrictMode", Value: "1"}} {
		if !slices.Contains(b.Facts.EngineContext, setting) {
			return sc.Column{}, nil, scope
		}
	}
	for _, key := range b.Keys {
		if !key.Supported || (key.Kind != "primary" && key.Kind != "unique") || slices.Contains(key.Columns, name) {
			return sc.Column{}, nil, scope
		}
	}
	for _, index := range b.Indexes {
		if !index.Supported || slices.Contains(index.Columns, name) {
			return sc.Column{}, nil, scope
		}
	}
	for _, constraint := range b.Facts.Table.Constraints.Items {
		if constraint.Kind.Value == nil || (*constraint.Kind.Value != "p" && *constraint.Kind.Value != "u") {
			return sc.Column{}, nil, scope
		}
	}
	for _, dep := range b.Facts.Table.Dependencies.Items {
		if dep.To == selected.Ref && !(dep.Kind == "catalogReference" && dep.From == b.Facts.Table.Ref) {
			return sc.Column{}, nil, scope
		}
	}
	for _, column := range b.Facts.Table.Columns.Items {
		if column.Type.Value == nil || !mariaDBBackfillRetainedType(column.Type.Value.Ref.Name) ||
			column.Generated.Value == nil || column.Generated.Value.Kind != "none" ||
			column.Identity.Value == nil || column.Identity.Value.Kind != "none" ||
			column.Default.Value == nil || (column.Default.Value.Kind != "none" && column.Default.Value.Kind != "sqlNull" && column.Default.Value.Kind != "literal") ||
			column.OnUpdate.State != "known" || column.OnUpdate.Value != nil {
			return sc.Column{}, nil, scope
		}
	}
	native, ok := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table)
	if !ok {
		return sc.Column{}, nil, scope
	}
	tokens := native.columnSource[name]
	if !mariaDBNativeTextEncodingSlots(tokens) || !mariaDBNativeWord(tokens[7], *selected.Charset.Value) ||
		!mariaDBNativeWord(tokens[9], selected.Collation.Value.Name) ||
		tokens[3].value != strconv.FormatInt(*selected.Type.Value.Modifiers.Value.Length, 10) {
		return sc.Column{}, nil, scope
	}
	for i := 1; i < len(tokens); i++ {
		if strings.TrimSpace(b.NativeDefinition[tokens[i-1].end:tokens[i].start]) != "" {
			return sc.Column{}, nil, scope
		}
	}
	return selected, tokens, nil
}

func mariaDBNativeTextEncodingSlots(ts []mariaIndexMetadataToken) bool {
	return len(ts) == 12 && ts[0].kind == "identifier" &&
		mariaDBNativeWord(ts[1], "VARCHAR") && ts[2].value == "(" && ts[3].kind == "word" && ts[4].value == ")" &&
		mariaDBNativeWord(ts[5], "CHARACTER") && mariaDBNativeWord(ts[6], "SET") && ts[7].kind == "word" &&
		mariaDBNativeWord(ts[8], "COLLATE") && ts[9].kind == "word" &&
		(mariaDBCharsetPair(strings.ToLower(ts[7].value), strings.ToLower(ts[9].value)) ||
			mariaDBNativeWord(ts[7], "utf8mb4") && mariaDBIndependentCollation(strings.ToLower(ts[9].value))) &&
		mariaDBNativeWord(ts[10], "DEFAULT") && mariaDBNativeWord(ts[11], "NULL")
}
