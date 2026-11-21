package mariadb

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func mariaDBSignednessChange(c tableedit.ColumnChange) bool {
	return c.Unsigned != nil && c == (tableedit.ColumnChange{Name: c.Name, Unsigned: c.Unsigned})
}

const mariaDBIntegerNarrowingCheck = "mariadb-bigint-int-range"
const mariaDBModifyColumnCopySuffix = ", ALGORITHM=COPY, LOCK=EXCLUSIVE;"

func mariaDBModifyColumnPrefix(b tableedit.Baseline) string {
	return mariaDBDDLPrefix + "ALTER TABLE " + QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table) + " MODIFY COLUMN "
}

func mariaDBIntegerNarrowingDefinition(b tableedit.Baseline, name string) string {
	integer := tableedit.DataType{Kind: "integer"}
	sql, _, err := mariaDBIntegerConversionReview(b, tableedit.ColumnChange{Name: name, Type: &integer})
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(sql, mariaDBModifyColumnPrefix(b)), mariaDBModifyColumnCopySuffix)
}

func mariaDBIntegerNarrowing(c tableedit.ColumnChange) bool {
	return c.Type != nil && *c.Type == (tableedit.DataType{Kind: "integer"}) && c == (tableedit.ColumnChange{Name: c.Name, Type: c.Type})
}

func mariaDBConversionFailure(checkID string) string {
	if checkID == mariaDBCharsetCheck {
		return errMariaDBCharsetValues.Error()
	}
	if checkID == mariaDBIntegerNarrowingCheck {
		return "Existing non-NULL values exceed the signed INT range."
	}
	if checkID == mariaDBVarcharNarrowingCheck {
		return "Existing non-NULL values exceed the target VARCHAR character length."
	}
	if checkID == mariaDBDecimalNarrowingCheck {
		return "Existing values are outside the requested DECIMAL range or require fractional rounding."
	}
	return "Existing non-NULL values exceed the target signedness range."
}

func mariaDBIntegerConversionReview(b tableedit.Baseline, change tableedit.ColumnChange) (string, tableedit.ValidationCheck, error) {
	var check tableedit.ValidationCheck
	narrowing := mariaDBIntegerNarrowing(change)
	if !narrowing && !mariaDBSignednessChange(change) || b.Target.Create || b.Advanced != nil || b.Facts == nil || !b.Facts.Proof ||
		b.Facts.Table.Storage.Value == nil || *b.Facts.Table.Storage.Value != "InnoDB" ||
		!b.Facts.Table.Options.Complete || !b.Facts.Table.Dependencies.Complete || len(b.Facts.Incoming) != 0 {
		return "", check, errors.New("MariaDB integer conversion requires one independent integer column on an ordinary InnoDB table with complete dependency evidence.")
	}
	if narrowing && (b.NativeTargetID == "" || !mariaDBStructureIdentityGrants(b)) {
		return "", check, errors.New("MariaDB integer narrowing requires the loaded InnoDB identity and verified direct ALTER, LOCK TABLES and PROCESS privileges.")
	}
	if err := tableedit.CheckConversion(b, change); err != nil {
		return "", check, err
	}
	for _, setting := range []sc.Option{{Name: "foreignKeyChecks", Value: "1"}, {Name: "checkConstraintChecks", Value: "1"}, {Name: "innodbStrictMode", Value: "1"}, {Name: "ownedTriggerCount", Value: "0"}} {
		if !slices.Contains(b.Facts.EngineContext, setting) {
			return "", check, errors.New("MariaDB integer conversion requires active InnoDB strict mode and constraint enforcement, with no owned triggers.")
		}
	}
	if !mariaDBStructureModeHas(b, "STRICT_ALL_TABLES") && !mariaDBStructureModeHas(b, "STRICT_TRANS_TABLES") ||
		mariaDBStructureModeHas(b, "EMPTY_STRING_IS_NULL") || mariaDBStructureModeHas(b, "ORACLE") {
		return "", check, errors.New("MariaDB integer conversion requires an already active compatible strict SQL mode.")
	}
	for _, constraint := range b.Facts.Table.Constraints.Items {
		if constraint.Kind.Value == nil || *constraint.Kind.Value != "p" && *constraint.Kind.Value != "u" {
			return "", check, errors.New("MariaDB integer conversion requires a table without foreign keys, CHECK expressions or unmodeled constraints.")
		}
	}
	for _, index := range b.Indexes {
		if !index.Supported {
			return "", check, errors.New("A retained MariaDB index lacks a complete native preservation proof.")
		}
	}
	for _, column := range b.Facts.Table.Columns.Items {
		if column.Type.Value == nil || !mariaDBBackfillRetainedType(column.Type.Value.Ref.Name) ||
			column.Generated.Value == nil || column.Generated.Value.Kind != "none" || column.Identity.Value == nil || column.Identity.Value.Kind != "none" ||
			column.OnUpdate.State != "known" || column.OnUpdate.Value != nil || column.Default.Value == nil ||
			column.Default.Value.Kind != "none" && column.Default.Value.Kind != "sqlNull" && column.Default.Value.Kind != "literal" {
			return "", check, errors.New("A retained MariaDB column has an automatic expression, identity or a type outside this exact row preservation proof.")
		}
	}
	column, _ := tableedit.FindColumn(b, change.Name)
	for _, dependency := range b.Facts.Table.Dependencies.Items {
		owned := dependency.Kind == "catalogReference" && dependency.From == b.Facts.Table.Ref
		if dependency.To == column.Ref && !owned {
			return "", check, errors.New("The selected column has a native dependency that requires an explicit repair.")
		}
	}
	typ := *column.Type.Value
	mods := typ.Modifiers.Value
	if narrowing {
		if typ.Ref.Name != "bigint" || mods.Unsigned || mods.Length == nil || *mods.Length != 20 {
			return "", check, errors.New("Select an independent signed BIGINT with its standard native width.")
		}
	} else if typ.Ref.Name != "int" && typ.Ref.Name != "bigint" || mods.Length == nil || mods.Unsigned == *change.Unsigned {
		return "", check, errors.New("Select an existing INT or BIGINT column and a different signedness.")
	}
	native, ok := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table)
	if !ok {
		return "", check, tableedit.ErrUnsupported
	}
	tokens := native.columnSource[change.Name]
	if _, ok := mariaDBNativeUnsignedSlot(tokens); !ok || !mariaDBNativeWord(tokens[1], typ.Ref.Name) ||
		strconv.FormatInt(*mods.Length, 10) != tokens[3].value {
		return "", check, tableedit.ErrUnsupported
	}
	for i := 1; i < len(tokens); i++ {
		if strings.TrimSpace(b.NativeDefinition[tokens[i-1].end:tokens[i].start]) != "" {
			return "", check, tableedit.ErrUnsupported
		}
	}
	unsigned := len(tokens) > 5 && mariaDBNativeWord(tokens[5], "UNSIGNED")
	if unsigned != mods.Unsigned {
		return "", check, tableedit.ErrUnsupported
	}
	attributes := tokens[5:]
	if unsigned {
		attributes = attributes[1:]
	}
	if column.Nullable.Value == nil || len(attributes) < 2 || !mariaDBNativeWord(attributes[1], "NULL") {
		return "", check, tableedit.ErrUnsupported
	}
	nullability := "NOT"
	if *column.Nullable.Value {
		nullability = "DEFAULT"
	}
	if !mariaDBNativeWord(attributes[0], nullability) || len(attributes) != 2 &&
		(len(attributes) != 4 || !mariaDBNativeWord(attributes[2], "COMMENT") || attributes[3].kind != "string") {
		return "", check, tableedit.ErrUnsupported
	}
	// Replay the owning SHOW CREATE clause with only the reviewed type or sign slot changed.
	begin, insertAt, after := tokens[0].start, tokens[4].end, tokens[len(tokens)-1].end
	q := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	id, definition, bound := "mariadb-signedness-range", "", ""
	if narrowing {
		id = mariaDBIntegerNarrowingCheck
		definition = b.NativeDefinition[begin:tokens[1].start] + "INT" + b.NativeDefinition[insertAt:after]
		if len(definition) > 8192 {
			return "", check, tableedit.ErrUnsupported
		}
		bound = " NOT BETWEEN -2147483648 AND 2147483647"
	} else {
		replacement, retainAt := " UNSIGNED", insertAt
		if unsigned {
			replacement, retainAt = "", tokens[5].end
		}
		definition = b.NativeDefinition[begin:insertAt] + replacement + b.NativeDefinition[retainAt:after]
		bound = " > 2147483647"
		if typ.Ref.Name == "bigint" {
			bound = " > 9223372036854775807"
		}
		if *change.Unsigned {
			bound = " < 0"
		}
	}
	// DECIMAL(20,0) represents every source integer, including UINT64_MAX.
	count := "SET STATEMENT lock_wait_timeout=5, max_statement_time=30 FOR\nSELECT CAST(COUNT(*) AS CHAR) FROM " + q +
		" WHERE CAST(" + QuoteIdentifier(change.Name) + " AS DECIMAL(20,0))" + bound + ";"
	check = tableedit.ValidationCheck{ID: id, Summary: "Existing-value representability for " + change.Name, SQL: &count,
		Risks: []string{"A scan under a bounded table read lock returns the exact count of non-NULL values outside the target range. Apply checks the same range again under the table write lock."}}
	return mariaDBModifyColumnPrefix(b) + definition + mariaDBModifyColumnCopySuffix, check, nil
}

func (s *Session) mariaDBConversionCount(check tableedit.ValidationCheck) (string, error) {
	sql := *check.SQL
	r, err := s.work.client.Execute(sql)
	if err != nil {
		return "", err
	}
	defer r.Close()
	if r.RowNumber() != 1 || r.ColumnNumber() != 1 {
		return "", tableedit.ErrUnsupported
	}
	count, err := r.GetString(0, 0)
	n, parseErr := strconv.ParseUint(count, 10, 64)
	if err != nil || parseErr != nil || strconv.FormatUint(n, 10) != count ||
		r.Warnings != 0 && (check.ID != mariaDBCharsetCheck || n == 0) {
		return "", tableedit.ErrUnsupported
	}
	return strings.Clone(count), nil
}

func (s *Session) StructureValidate(ctx context.Context, b tableedit.Baseline, plan tableedit.Plan) []tableedit.ValidationResult {
	if len(plan.ValidationChecks) != 1 {
		return nil
	}
	check := plan.ValidationChecks[0]
	result := tableedit.ValidationResult{ID: check.ID, State: "notStarted"}
	if check.UnavailableReason != nil {
		result.State, result.Message = "unavailable", *check.UnavailableReason
		return []tableedit.ValidationResult{result}
	}
	if len(plan.Conditions) != 1 || plan.Conditions[0].Operation.Kind != "changeColumn" || plan.Conditions[0].Operation.Change == nil {
		return []tableedit.ValidationResult{result}
	}
	condition := plan.Conditions[0]
	charset := mariaDBCharsetChange(*condition.Operation.Change)
	var retained tableedit.ValidationCheck
	var err error
	if charset {
		_, retained, _, err = mariaDBCharsetReview(b, *condition.Operation.Change)
	} else if condition.MariaDBVarcharNarrowing {
		_, retained, err = mariaDBVarcharNarrowingReview(b, *condition.Operation.Change)
	} else if condition.MariaDBDecimalNarrowing {
		_, retained, _, err = mariaDBDecimalNarrowingReview(b, *condition.Operation.Change)
	} else {
		_, retained, err = mariaDBIntegerConversionReview(b, *condition.Operation.Change)
	}
	if err != nil || check.ID != retained.ID || check.SQL == nil || *check.SQL != *retained.SQL {
		return []tableedit.ValidationResult{result}
	}
	narrowing := check.ID == mariaDBIntegerNarrowingCheck
	varcharNarrowing := check.ID == mariaDBVarcharNarrowingCheck
	decimalNarrowing := check.ID == mariaDBDecimalNarrowingCheck
	identityBound := narrowing || varcharNarrowing || decimalNarrowing || charset
	if narrowing != condition.MariaDBIntegerNarrowing || varcharNarrowing != condition.MariaDBVarcharNarrowing || decimalNarrowing != condition.MariaDBDecimalNarrowing ||
		identityBound && condition.NativeTargetID != b.NativeTargetID {
		return []tableedit.ValidationResult{result}
	}
	s.executeWith(ctx, protocol.Command{Type: "structure.validate"}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" {
			return tableedit.ErrUnsupported
		}
		if err := s.acquireMariaDBStructureLock(b, true); err != nil {
			return err
		}
		defer func() {
			if !s.releaseMariaDBStructureLock() {
				result.State, result.InvalidRows, result.Message = "failed", nil, "The read-lock release could not be verified. The owner was closed."
			}
		}()
		fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
		if err != nil {
			return err
		}
		if fresh.Fingerprint != b.Fingerprint {
			return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
		}
		if identityBound {
			identity, err := s.readMariaDBTableIdentity(b.Target)
			if err != nil || identity != condition.NativeTargetID {
				return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
			}
		}
		count, err := s.mariaDBConversionCount(retained)
		if err != nil {
			return err
		}
		result.InvalidRows = &count
		result.State = "passed"
		if count != "0" {
			result.State, result.Message = "failed", mariaDBConversionFailure(check.ID)
		}
		return nil
	})
	if ctx.Err() != nil {
		result.State, result.InvalidRows, result.Message = "cancelled", nil, "The read-only conversion check was cancelled."
	} else if result.State == "notStarted" {
		result.State, result.Message = "failed", "The read-only conversion check could not verify this preview."
	}
	return []tableedit.ValidationResult{result}
}

var _ tableedit.ValidationAdapter = (*Session)(nil)
