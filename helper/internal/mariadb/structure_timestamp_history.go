package mariadb

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func mariaDBTimestampHistoryCreateReady(b tableedit.Baseline) bool {
	return b.Engine == "mariadb" && b.Target.Create && !b.Target.Reconcile && b.Facts != nil &&
		b.Facts.Table.Charset.Value != nil && b.Facts.Table.Collation.Value != nil && b.Facts.Table.Storage.Value != nil &&
		*b.Facts.Table.Storage.Value == "InnoDB" && mariaDBStructureModeHas(b, "NO_ENGINE_SUBSTITUTION") &&
		!mariaDBStructureModeHas(b, "ORACLE") && !mariaDBStructureModeHas(b, "EMPTY_STRING_IS_NULL")
}

func (s *Session) prepareMariaDBTimestampHistory(ctx context.Context, b tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	sql, risks, err := s.StructureRender(b, draft)
	if err != nil {
		return tableedit.Prepared{}, err
	}
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		return s.readMariaDBExplicitCreateEngine("InnoDB")
	})
	if response.Type != "query.result" {
		return tableedit.Prepared{}, errors.New("System-versioned creation requires the requested InnoDB engine without substitution.")
	}
	return tableedit.Prepared{
		SQL: sql, Risks: risks,
		Conditions:   []tableedit.Condition{{Operation: tableedit.Operation{Kind: "create", Key: &draft.Keys[0]}, Columns: draft.Columns, MariaDBTimestampHistory: true}},
		Consequences: []tableedit.Consequence{{Kind: "timestampHistory", Object: b.Target.Table, Message: "MariaDB adds an implicit microsecond system period. Updates and deletes retain previous rows and can increase storage usage."}},
	}, nil
}

func mariaDBTimestampHistoryPreserved(before, after tableedit.Baseline, condition tableedit.Condition) bool {
	if !mariaDBTimestampHistoryCreateReady(before) || after.Target != tableedit.StepTarget(before.Target, condition) ||
		!after.ObservedMariaDBTimestampHistory() || after.Facts == nil || condition.Operation.Key == nil || len(condition.Operation.Key.Columns) != 1 {
		return false
	}
	facts := after.Facts.Table
	if facts.Kind.Value == nil || *facts.Kind.Value != "systemVersioned" || !mariaDBImplicitTimestampPeriods(facts.Options) ||
		!facts.Columns.Complete || !facts.Indexes.Complete || !facts.Constraints.Complete || facts.Storage.Value == nil ||
		*facts.Storage.Value != "InnoDB" || facts.Charset.Value == nil || *facts.Charset.Value != *before.Facts.Table.Charset.Value ||
		facts.Collation.Value == nil || *facts.Collation.Value != *before.Facts.Table.Collation.Value ||
		len(facts.Indexes.Items) != 1 || len(facts.Constraints.Items) != 1 || len(after.Indexes) != 1 || len(after.Keys) != 1 ||
		len(facts.Columns.Items) != len(condition.Columns) || len(after.Columns) != len(condition.Columns) {
		return false
	}
	for i, wanted := range condition.Columns {
		actual := facts.Columns.Items[i]
		if actual.Ref.Name != wanted.Name || actual.Ordinal.Value == nil || *actual.Ordinal.Value != i || after.Columns[i].Name != wanted.Name {
			return false
		}
	}
	primary := condition.Operation.Key.Columns[0]
	index, key := after.Indexes[0], after.Keys[0]
	// The physical primary constraint includes ROW_END. SHOW CREATE and the
	// logical index model expose only the authored key column.
	if key.Kind != "primary" || key.Name != "PRIMARY" || !key.Supported || !slices.Equal(key.Columns, []string{primary, "row_end"}) ||
		index.Name != "PRIMARY" || index.Owner != "PRIMARY" || !index.Unique || !index.Supported ||
		!slices.Equal(index.Columns, []string{primary}) {
		return false
	}
	mode := mariaDBStructureMode(after)
	native, ok := mariaDBNativeStructure(after.NativeDefinition, mode, after.Target.Table)
	clause, keyOK := mariaIndexMetadataTokens("PRIMARY KEY ("+QuoteIdentifier(primary)+")", mode, 0)
	suffix, suffixOK := mariaIndexMetadataTokens("ENGINE=InnoDB DEFAULT CHARSET="+*facts.Charset.Value+" COLLATE="+facts.Collation.Value.Name+" WITH SYSTEM VERSIONING", mode, 0)
	if !ok || !keyOK || !suffixOK || len(native.objects) != 1 ||
		!slices.Equal(native.objects[mariaDBNativeObjectKey("key", "PRIMARY")].tokens, mariaDBNativeTokens(clause)) ||
		!slices.Equal(native.suffix, mariaDBNativeTokens(suffix)) {
		return false
	}
	after.Keys, after.Indexes = nil, nil
	return tableedit.VerifyTransition(before, after, condition, func(col sc.Column, value tableedit.Default) bool {
		return mariaDBDefaultMatches(col, value, after.Facts)
	})
}

func mariaDBImplicitTimestampPeriods(options sc.Collection[sc.Option]) bool {
	if !options.Complete || options.State != "known" || len(options.Items) != 2 {
		return false
	}
	want := map[string]MariaDBPeriodColumn{
		"systemPeriod:ROW START": {Name: "ROW_START", NativeType: "timestamp(6)", DataType: "timestamp", Generated: "ROW START", Implicit: true},
		"systemPeriod:ROW END":   {Name: "ROW_END", NativeType: "timestamp(6)", DataType: "timestamp", Generated: "ROW END", Implicit: true},
	}
	for _, option := range options.Items {
		period, ok := want[option.Name]
		if !ok {
			return false
		}
		exact, err := json.Marshal(period)
		if err != nil || option.Value != string(exact) {
			return false
		}
		delete(want, option.Name)
	}
	return len(want) == 0
}
