package mariadb

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

var errMariaDBVarcharWidenScope = errors.New("The locked MariaDB VARCHAR review requires one independent visible utf8mb4 VARCHAR with DEFAULT NULL, explicitly DYNAMIC InnoDB, strict SQL mode, verified lock and dictionary privileges, and an increase within the original VARCHAR byte-length class.")

func mariaDBVarcharWidenCandidate(b tableedit.Baseline, column tableedit.ObservedColumn) string {
	if !column.Nullable || column.EditableType == nil || column.EditableType.Kind != "varchar" ||
		column.Collation == nil || !mariaDBIndependentCollation(column.Collation.Name) {
		return ""
	}
	typ := tableedit.DataType{Kind: "varchar", Length: column.EditableType.Length + 1}
	if _, err := mariaDBVarcharWidenSQL(b, tableedit.ColumnChange{Name: column.Name, Type: &typ}); err != nil {
		return ""
	}
	return column.Collation.Name
}

func mariaDBVarcharLengthDefinition(name string, length int, collation string) string {
	return QuoteIdentifier(name) + " varchar(" + strconv.Itoa(length) + ") CHARACTER SET utf8mb4 COLLATE " + collation + " DEFAULT NULL"
}

func mariaDBVarcharWidenSQL(b tableedit.Baseline, change tableedit.ColumnChange) (string, error) {
	oldLength, collation, err := mariaDBVarcharLengthSource(b, change, errMariaDBVarcharWidenScope)
	if err != nil {
		return "", err
	}
	// utf8mb4 takes at most four bytes per character. The InnoDB
	// length field changes size when its declared capacity exceeds 255 bytes.
	if change.Type.Length <= oldLength || (oldLength <= 255/4) != (change.Type.Length <= 255/4) {
		return "", errMariaDBVarcharWidenScope
	}
	definition := mariaDBVarcharLengthDefinition(change.Name, change.Type.Length, collation)
	return mariaDBModifyColumnPrefix(b) + definition + ", ALGORITHM=INSTANT, LOCK=NONE;", nil
}

func mariaDBVarcharLengthSource(b tableedit.Baseline, change tableedit.ColumnChange, scope error) (int, string, error) {
	if change.Type == nil || change.Type.Kind != "varchar" || !change.Type.Valid() ||
		change != (tableedit.ColumnChange{Name: change.Name, Type: change.Type}) {
		return 0, "", tableedit.ErrInvalid
	}
	selected, tokens, err := mariaDBIndependentVarcharSource(b, change.Name, scope)
	if err != nil {
		return 0, "", err
	}
	old, ok := tableedit.ColumnType(selected)
	if !ok || old.Kind != "varchar" || *selected.Charset.Value != "utf8mb4" || !mariaDBStructureIdentityGrants(b) {
		return 0, "", scope
	}
	dynamic := false
	for _, option := range b.Facts.Table.Options.Items {
		switch {
		case option.Name == "createOptions" && strings.EqualFold(option.Value, "row_format=DYNAMIC"):
			dynamic = true
		case option.Name == "comment":
		default:
			return 0, "", scope
		}
	}
	collation := selected.Collation.Value.Name
	if !dynamic || b.NativeDefinition[tokens[0].start:tokens[len(tokens)-1].end] != mariaDBVarcharLengthDefinition(change.Name, old.Length, collation) {
		return 0, "", scope
	}
	return old.Length, collation, nil
}

func (s *Session) prepareMariaDBVarcharWiden(ctx context.Context, b tableedit.Baseline, change tableedit.ColumnChange, out tableedit.Prepared) (tableedit.Prepared, error) {
	sql, err := mariaDBVarcharWidenSQL(b, change)
	if err != nil {
		return out, err
	}
	reviewed := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" {
			return tableedit.ErrUnsupported
		}
		if err := s.mariaDBInnoDBWriteLockControls(); err != nil {
			return err
		}
		id, err := s.readMariaDBTableIdentity(b.Target)
		if err != nil || id != b.NativeTargetID {
			return tableedit.ErrStale
		}
		return nil
	})
	if reviewed.Type != "query.result" {
		return out, errors.New("Review this VARCHAR change on an idle, standalone MariaDB owner with the original InnoDB table identity.")
	}
	out.SQL = []string{sql}
	out.Conditions = []tableedit.Condition{{
		MariaDBVarcharWiden: true,
		NativeTargetID:      b.NativeTargetID,
		Operation:           tableedit.Operation{Kind: "changeColumn", Change: &change},
	}}
	out.Risks = append(out.Risks, "Apply holds a bounded table write lock, verifies the original InnoDB identity and native definition, and compares up to 100,000 rows and 32 MiB of exact values. ALGORITHM=INSTANT forbids a rebuild.")
	return out, nil
}
