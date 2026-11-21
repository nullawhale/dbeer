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

const mariaDBIdentityRemovalSuffix = ", ALGORITHM=INSTANT, LOCK=NONE;"
const mariaDBIdentityEnableSuffix = ", ALGORITHM=COPY, LOCK=EXCLUSIVE;"

func mariaDBIdentityChange(change tableedit.ColumnChange) bool {
	return change.Identity != nil && (change.Identity.Kind == "none" || change.Identity.Kind == "autoIncrement") &&
		mariaDBIdentityOptionsEmpty(*change.Identity) && change == (tableedit.ColumnChange{Name: change.Name, Identity: change.Identity})
}

func mariaDBIdentityChangeDefinition(b tableedit.Baseline, change tableedit.ColumnChange) (string, error) {
	scope := errors.New("Changing MariaDB AUTO_INCREMENT requires one existing visible signed INT/BIGINT single-column PRIMARY KEY on a permanent InnoDB table without expressions, triggers, foreign keys or other dependent objects.")
	if !mariaDBIdentityChange(change) || b.Target.Create || (!tableedit.MariaDBRangeTailName(b.Target.Schema) || !tableedit.MariaDBRangeTailName(b.Target.Table)) || b.Advanced != nil || b.Facts == nil || !b.Facts.Proof ||
		len(b.Facts.Incoming) != 0 || len(b.Facts.Dependents[""]) != 0 ||
		(!mariaDBStructureModeHas(b, "STRICT_ALL_TABLES") && !mariaDBStructureModeHas(b, "STRICT_TRANS_TABLES")) ||
		!mariaDBStructureModeHas(b, "NO_ENGINE_SUBSTITUTION") || mariaDBStructureModeHas(b, "NO_DIR_IN_CREATE") {
		return "", scope
	}
	facts := b.Facts.Table
	if facts.Storage.Value == nil || *facts.Storage.Value != "InnoDB" || !facts.Columns.Complete ||
		!facts.Constraints.Complete || !facts.Indexes.Complete || !facts.Options.Complete || !facts.Dependencies.Complete {
		return "", scope
	}
	for _, setting := range []sc.Option{{Name: "foreignKeyChecks", Value: "1"}, {Name: "checkConstraintChecks", Value: "1"}, {Name: "innodbStrictMode", Value: "1"}, {Name: "ownedTriggerCount", Value: "0"}} {
		if !slices.Contains(b.Facts.EngineContext, setting) {
			return "", scope
		}
	}
	for _, option := range facts.Options.Items {
		if option.Name != "comment" && !(option.Name == "createOptions" && strings.EqualFold(option.Value, "row_format=DYNAMIC")) {
			return "", scope
		}
	}
	primary := false
	for _, constraint := range facts.Constraints.Items {
		if constraint.Kind.Value == nil || (*constraint.Kind.Value != "p" && *constraint.Kind.Value != "u") {
			return "", scope
		}
		if *constraint.Kind.Value == "p" {
			if primary || !constraint.Columns.Complete || len(constraint.Columns.Items) != 1 || constraint.Columns.Items[0].Name != change.Name {
				return "", scope
			}
			primary = true
		}
	}
	if !primary {
		return "", scope
	}
	for _, index := range facts.Indexes.Items {
		if !tableedit.IndexSupported(index) {
			return "", scope
		}
	}
	for _, column := range facts.Columns.Items {
		if column.Type.Value == nil || !mariaDBBackfillRetainedType(column.Type.Value.Ref.Name) || column.Generated.Value == nil ||
			column.Generated.Value.Kind != "none" || column.Identity.Value == nil || column.Default.Value == nil ||
			column.OnUpdate.State != "known" || column.OnUpdate.Value != nil {
			return "", scope
		}
		if column.Ref.Name != change.Name && column.Identity.Value.Kind != "none" {
			return "", scope
		}
		switch column.Default.Value.Kind {
		case "none", "sqlNull", "literal":
		default:
			return "", scope
		}
	}
	enabling := change.Identity.Kind == "autoIncrement"
	previousIdentity := "autoIncrement"
	if enabling {
		previousIdentity = "none"
	}
	column, ok := tableedit.FindColumn(b, change.Name)
	if !ok || column.Type.Value == nil || column.Type.Value.Modifiers.Value == nil || column.Type.Value.Modifiers.Value.Unsigned ||
		column.Nullable.Value == nil || *column.Nullable.Value || column.Visible.Value == nil || !*column.Visible.Value ||
		column.Identity.Value == nil || column.Identity.Value.Kind != previousIdentity ||
		column.Default.Value == nil || column.Default.Value.Kind != "none" {
		return "", scope
	}
	typ, width := column.Type.Value.Ref.Name, column.Type.Value.Modifiers.Value.Length
	if typ != "int" && typ != "bigint" || width == nil {
		return "", scope
	}
	native, ok := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table)
	if !ok {
		return "", scope
	}
	tokens := native.columnSource[change.Name]
	firstAttribute := 7
	if enabling {
		withoutCounter, valid := mariaDBNativeCounterSlot(native.suffix)
		if !valid || len(withoutCounter) != len(native.suffix) {
			return "", scope
		}
	} else {
		firstAttribute = 8
	}
	if len(tokens) != firstAttribute && len(tokens) != firstAttribute+2 || !mariaDBNativeWord(tokens[1], typ) ||
		tokens[2].kind != "punct" || tokens[2].value != "(" || !mariaDBNativeWord(tokens[3], strconv.FormatInt(*width, 10)) ||
		tokens[4].kind != "punct" || tokens[4].value != ")" ||
		!mariaDBNativeWord(tokens[5], "NOT") || !mariaDBNativeWord(tokens[6], "NULL") ||
		!enabling && !mariaDBNativeWord(tokens[7], "AUTO_INCREMENT") ||
		len(tokens) == firstAttribute+2 && (!mariaDBNativeWord(tokens[firstAttribute], "COMMENT") || tokens[firstAttribute+1].kind != "string") {
		return "", scope
	}
	for i := 1; i < len(tokens); i++ {
		if strings.TrimSpace(b.NativeDefinition[tokens[i-1].end:tokens[i].start]) != "" {
			return "", scope
		}
	}
	definition := QuoteIdentifier(change.Name) + b.NativeDefinition[tokens[0].end:tokens[6].end]
	if enabling {
		definition += " AUTO_INCREMENT"
	}
	return definition + b.NativeDefinition[tokens[firstAttribute-1].end:tokens[len(tokens)-1].end], nil
}

func mariaDBIdentityChangeSQL(b tableedit.Baseline, change tableedit.ColumnChange) (string, error) {
	definition, err := mariaDBIdentityChangeDefinition(b, change)
	if err != nil {
		return "", err
	}
	target := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	suffix := mariaDBIdentityRemovalSuffix
	if change.Identity.Kind == "autoIncrement" {
		suffix = mariaDBIdentityEnableSuffix
	}
	return mariaDBDDLPrefix + "ALTER TABLE " + target + " MODIFY COLUMN " + definition + suffix, nil
}

func mariaDBIdentityRemovalCounterKnown(counter *string) bool {
	if counter == nil {
		return false
	}
	next, err := strconv.ParseUint(*counter, 10, 64)
	return err == nil && next != 0 && strconv.FormatUint(next, 10) == *counter
}

func (s *Session) prepareMariaDBIdentityChange(ctx context.Context, b tableedit.Baseline, change tableedit.ColumnChange) (tableedit.Prepared, error) {
	var out tableedit.Prepared
	sql, err := mariaDBIdentityChangeSQL(b, change)
	if err != nil {
		return out, err
	}
	if b.NativeTargetID == "" || !mariaDBStructureIdentityGrants(b) {
		return out, errors.New("The loaded table must have a native InnoDB identity and verified direct ALTER, LOCK TABLES and PROCESS privileges.")
	}
	enabling := change.Identity.Kind == "autoIncrement"
	stale := &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" {
			return &adapter.ConnectionError{Category: "validation", Message: "An idle MariaDB structure owner is required before changing AUTO_INCREMENT."}
		}
		if err := s.mariaDBInnoDBWriteLockControls(); err != nil {
			return err
		}
		if enabling {
			if err := s.mariaDBIdentityUnitAllocation(); err != nil {
				return err
			}
		}
		identity, err := s.readMariaDBTableIdentity(b.Target)
		if err != nil || identity != b.NativeTargetID {
			return stale
		}
		fresh, err := s.readMariaDBStructure(b.Target, s.readStructureFacts)
		if err != nil || fresh.Fingerprint != b.Fingerprint {
			return stale
		}
		identity, err = s.readMariaDBTableIdentity(b.Target)
		if err != nil || identity != b.NativeTargetID {
			return stale
		}
		return nil
	})
	if response.Type != "query.result" {
		if enabling && response.Category == "validation" && response.Message != "" {
			return out, errors.New(response.Message)
		}
		return out, errors.New("The loaded MariaDB InnoDB identity or standalone owner context changed or could not be verified. Load the current table before reviewing this operation.")
	}
	out.SQL = []string{sql}
	out.Conditions = []tableedit.Condition{{Operation: tableedit.Operation{Kind: "changeColumn", Change: &change}, NativeTargetID: b.NativeTargetID}}
	out.Consequences = []tableedit.Consequence{{Kind: "valueGeneration", Object: b.Target.Table + "." + change.Name, Message: "MariaDB removes the next AUTO_INCREMENT counter. Future inserts must supply an ID in strict SQL mode. Existing IDs and this owner's LAST_INSERT_ID remain unchanged."}}
	out.Risks = []string{mariaDBDDLRisk, "ALGORITHM=INSTANT prevents a rebuild or fallback. The owner holds a bounded table write lock through exact native definition and row verification (up to 100,000 rows and 32 MiB); concurrent reads and writes can be blocked."}
	if enabling {
		out.Consequences[0].Message = "MariaDB enables automatic ID allocation. The initial counter must equal one plus the greater of zero and the largest existing key at Apply. Existing keys and owner LAST_INSERT_ID remain exact. The reviewed owner and server defaults require unit allocation. Future sessions can use different settings."
		out.Risks[1] = "ALGORITHM=COPY with LOCK=EXCLUSIVE rebuilds the table and its indexes and can block readers and writers. Apply holds a bounded write lock through exact native metadata and row verification (up to 100,000 rows and 32 MiB). A zero key requires NO_AUTO_VALUE_ON_ZERO already active, and an exhausted signed integer range prevents dispatch."
	}
	return out, nil
}
