package mariadb

import (
	"context"
	"errors"
	"slices"
	"strings"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

type mariaDBStoredAppend struct {
	sql, rangeCheck, valueCheck string
}

var errMariaDBStoredAppend = errors.New("MariaDB can append one nullable signed INT or BIGINT STORED expression to a fully observed ordinary InnoDB table with strict mode and complete native locking and dictionary access.")

func mariaDBStoredAppendReview(b tableedit.Baseline, column tableedit.Column) (mariaDBStoredAppend, error) {
	var review mariaDBStoredAppend
	if b.Target.Create || b.NativeTargetID == "" || mariaDBCheckDropTable(b) != nil || !mariaDBStructureIdentityGrants(b) ||
		!mariaDBStructureModeHas(b, "STRICT_ALL_TABLES") && !mariaDBStructureModeHas(b, "STRICT_TRANS_TABLES") ||
		mariaDBStructureModeHas(b, "ORACLE") || mariaDBStructureModeHas(b, "EMPTY_STRING_IS_NULL") ||
		!column.Valid() || !column.Nullable || (column.Type.Kind != "integer" && column.Type.Kind != "bigint") ||
		column.Default.Kind != "none" || column.Identity != nil || column.Generated == nil || column.Generated.Storage != "stored" ||
		len(b.Columns) >= tableedit.MaxColumns {
		return review, errMariaDBStoredAppend
	}
	for _, old := range b.Facts.Table.Columns.Items {
		if strings.EqualFold(old.Ref.Name, column.Name) || old.Type.Value == nil || !mariaDBBackfillRetainedType(old.Type.Value.Ref.Name) ||
			old.Generated.Value == nil || old.Generated.Value.Kind != "none" || old.Identity.Value == nil || old.Identity.Value.Kind != "none" ||
			old.Default.Value == nil || old.Default.Value.Kind == "expression" || old.OnUpdate.State != "known" || old.OnUpdate.Value != nil {
			return review, errMariaDBStoredAppend
		}
		if old.Type.Value.Ref.Name == "int" || old.Type.Value.Ref.Name == "bigint" {
			if mods := old.Type.Value.Modifiers.Value; mods == nil || mods.Unsigned || mods.Zerofill {
				return review, errMariaDBStoredAppend
			}
		}
	}
	if _, ok := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table); !ok {
		return review, errMariaDBStoredAppend
	}
	expression, err := mariaDBIntegerExpression(b, column.Generated.Expression, column.Name)
	if err != nil {
		return review, err
	}
	declaration, err := mariaDBStructureColumn(column)
	if err != nil {
		return review, err
	}
	q := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	minimum, maximum := "-2147483648", "2147483647"
	if column.Type.Kind == "bigint" {
		minimum, maximum = "-9223372036854775808", "9223372036854775807"
	}
	selectPrefix := "SET STATEMENT max_statement_time=30 FOR\nSELECT 1 FROM " + q + " WHERE "
	return mariaDBStoredAppend{
		sql:        mariaDBDDLPrefix + "ALTER TABLE " + q + " ADD COLUMN " + declaration + ", ALGORITHM=COPY, LOCK=EXCLUSIVE;",
		rangeCheck: selectPrefix + expression + " NOT BETWEEN " + minimum + " AND " + maximum + " LIMIT 1",
		valueCheck: selectPrefix + "NOT (" + QuoteIdentifier(column.Name) + " <=> " + expression + ") LIMIT 1",
	}, nil
}

func prepareMariaDBStoredAppend(b tableedit.Baseline, draft tableedit.Draft, prepared tableedit.Prepared) (tableedit.Prepared, error) {
	if !draft.MariaDBStoredAppend || !draft.ValidMariaDBStoredAppend() {
		return prepared, errMariaDBStoredAppend
	}
	review, err := mariaDBStoredAppendReview(b, draft.Columns[0])
	if err != nil {
		return prepared, err
	}
	prepared.SQL = []string{review.sql}
	prepared.Conditions = []tableedit.Condition{{Operation: tableedit.Operation{Kind: "addColumn", Column: &draft.Columns[0]}, NativeTargetID: b.NativeTargetID, MariaDBStoredAppend: true}}
	prepared.Consequences = []tableedit.Consequence{{Kind: "valueGeneration", Object: draft.Columns[0].Name,
		Message: "Existing rows receive stored results from the reviewed expression. Subsequent native writes recompute that value."}}
	prepared.Risks = append(prepared.Risks, "Apply uses COPY and an exclusive write lock. It checks representability before rebuilding and verifies every bounded existing row and generated result while holding the lock.")
	return prepared, nil
}

// MariaDB drops redundant operand parentheses from its generated-column
// catalog. Compare postfix signatures without changing operand order or grouping.
func mariaDBStoredAppendExpressionSignature(b tableedit.Baseline, raw, name string) []string {
	if _, err := mariaDBIntegerExpression(b, raw, name); err != nil {
		return nil
	}
	tokens, ok := mariaIndexMetadataTokens(raw, mariaDBStructureMode(b), 0)
	if !ok {
		return nil
	}
	precedence := func(kind, value string) int {
		if kind != "punct" {
			return 0
		}
		switch value {
		case "+", "-":
			return 1
		case "*":
			return 2
		default:
			return 0
		}
	}
	signature := make([]string, 0, len(tokens))
	pos := 0
	var parse func(int)
	parse = func(minimum int) {
		token := tokens[pos]
		pos++
		switch {
		case token.kind == "punct" && token.value == "(":
			parse(1)
			pos++ // matched closing parenthesis, already checked by the integer grammar
		case token.kind == "punct":
			parse(3)
			signature = append(signature, "unary:"+token.value)
		default:
			signature = append(signature, token.kind+":"+token.value)
		}
		for pos < len(tokens) {
			operator := tokens[pos]
			level := precedence(operator.kind, operator.value)
			if level < minimum {
				break
			}
			pos++
			parse(level + 1)
			signature = append(signature, "binary:"+operator.value)
		}
	}
	parse(1)
	if pos != len(tokens) {
		return nil
	}
	return signature
}

func mariaDBStoredAppendPreserved(before, after tableedit.Baseline, condition tableedit.Condition) bool {
	column := *condition.Operation.Column
	actual, ok := tableedit.FindColumn(after, column.Name)
	if !ok || actual.Generated.Value == nil || actual.Generated.Value.Expression == nil {
		return false
	}
	native := actual.Generated.Value.Expression.Text
	expected := mariaDBStoredAppendExpressionSignature(before, column.Generated.Expression, column.Name)
	if len(expected) == 0 || !slices.Equal(expected, mariaDBStoredAppendExpressionSignature(before, native, column.Name)) {
		return false
	}
	column.Generated = &tableedit.Generation{Storage: "stored", Expression: native}
	condition.Operation.Column = &column
	return mariaDBTypedStructurePreserved(before, after, condition) && mariaDBNativeStructurePreserved(before, after, condition)
}

func (s *Session) verifyMariaDBStoredAppendValues(query string, message string) error {
	result, err := s.work.client.Execute(query)
	if err != nil {
		return err
	}
	defer result.Close()
	if result.RowNumber() != 0 || result.ColumnNumber() != 1 || result.Warnings != 0 {
		return &adapter.ConnectionError{Category: "validation", Message: message}
	}
	return nil
}

func (s *Session) applyMariaDBStoredAppend(ctx context.Context, b tableedit.Baseline, sql []string, condition tableedit.Condition, progress func(string)) tableedit.Execution {
	ctx, cancel := context.WithTimeout(ctx, ExecuteTimeout)
	defer cancel()
	column := condition.Operation.Column
	if len(sql) != 1 || condition.Operation.Kind != "addColumn" || column == nil || condition.NativeTargetID != b.NativeTargetID {
		return tableedit.Execution{State: "notStarted", Message: errMariaDBStoredAppend.Error()}
	}
	review, err := mariaDBStoredAppendReview(b, *column)
	if err != nil || review.sql != sql[0] {
		return tableedit.Execution{State: "notStarted", Message: errMariaDBStoredAppend.Error()}
	}
	dispatched, acknowledged, originalPreserved := false, false, false
	var observation *tableedit.Baseline
	message := ""
	response := s.executeWith(ctx, protocol.Command{Type: "structure.apply"}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" {
			return tableedit.ErrUnsupported
		}
		if err := s.mariaDBInnoDBWriteLockControls(); err != nil {
			return err
		}
		locked := false
		defer func() {
			if locked && !s.releaseMariaDBStructureLock() && acknowledged {
				message = "MariaDB acknowledged the stored-column COPY, but release of the write lock could not be verified."
				observation = nil
			}
		}()
		var rows *mariaDBStructureRows
		matchesOriginal := func() bool {
			fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
			nativeID, identityErr := s.readMariaDBTableIdentity(b.Target)
			return err == nil && fresh.Fingerprint == b.Fingerprint && identityErr == nil && nativeID == b.NativeTargetID
		}
		execute := func() error {
			if err := s.acquireMariaDBStructureLock(b, false); err != nil {
				return err
			}
			locked = true
			if !matchesOriginal() {
				return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
			}
			if err := s.verifyMariaDBStoredAppendValues(review.rangeCheck, "The reviewed STORED expression exceeds the signed target range."); err != nil {
				message = "The reviewed STORED expression could not be evaluated within its signed target range. No native DDL was sent."
				return err
			}
			var err error
			rows, err = s.captureMariaDBStructureRows(b)
			if err != nil {
				return err
			}
			if progress != nil {
				progress("running")
			}
			if ctx.Err() != nil {
				return &adapter.ConnectionError{Category: "cancelled", Message: "Cancelled before the stored-column COPY."}
			}
			dispatched = true
			result, err := s.work.client.Execute(sql[0])
			if result != nil {
				if result.Warnings != 0 {
					message = "MariaDB acknowledged the stored-column COPY with warnings. Reconcile before further work."
				}
				result.Close()
			}
			return err
		}
		var executionError error
		if s.structureExecuteOverride != nil {
			executionError = s.structureExecuteOverride(execute)
		} else {
			executionError = execute()
		}
		if executionError != nil {
			var native *wire.MyError
			if dispatched && errors.As(executionError, &native) && ctx.Err() == nil && !s.closed.Load() && matchesOriginal() {
				fresh, err := s.captureMariaDBStructureRows(b)
				originalPreserved = err == nil && rows.preserved(fresh)
			}
			return executionError
		}
		acknowledged = true
		if progress != nil {
			progress("acknowledged")
		}
		fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
		if err != nil || !tableedit.ValidBaseline(fresh) || !mariaDBStoredAppendPreserved(b, fresh, condition) {
			message = "MariaDB acknowledged the stored-column COPY, but the retained definitions could not be verified."
			return err
		}
		fresh.NativeTargetID, err = s.readMariaDBTableIdentity(b.Target)
		if err != nil || fresh.NativeTargetID == b.NativeTargetID {
			message = "MariaDB acknowledged the stored-column COPY, but the rebuilt dictionary table identity could not be verified."
			return err
		}
		after, err := s.captureMariaDBStructureRows(fresh, column.Name)
		if err != nil || !rows.preserved(after) {
			message = "MariaDB acknowledged the stored-column COPY, but the exact original rows could not be verified."
			return err
		}
		if err := s.verifyMariaDBStoredAppendValues(review.valueCheck, "The stored results differ from the reviewed expression."); err != nil {
			message = "MariaDB acknowledged the stored-column COPY, but the exact STORED results could not be verified."
			return err
		}
		if message == "" {
			observation = &fresh
		}
		return nil
	})
	switch {
	case acknowledged:
		return tableedit.Execution{State: "applied", Message: message, Observation: observation}
	case !dispatched:
		if message == "" {
			message = "No native stored-column COPY was sent (" + response.Category + "). Reconcile and review the current target."
		}
		return tableedit.Execution{State: "notStarted", Message: message}
	case originalPreserved && response.Connected && !response.OutcomeUnknown:
		return tableedit.Execution{State: "failed", Message: "MariaDB rejected the stored-column COPY and retained the original definition and exact rows."}
	default:
		return tableedit.Execution{State: "unknown", Message: "The stored-column COPY outcome could not be verified. Reconcile without retrying."}
	}
}
