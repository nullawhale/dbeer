package mariadb

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

var errMariaDBTimestampHistoryAppend = errors.New("History append requires an independent implicit TIMESTAMP(6) InnoDB table, an already effective system_versioning_alter_history=KEEP and complete reviewed lock and metadata access.")

const mariaDBTimestampHistoryAppendRisk = "The original dedicated MariaDB owner must already have system_versioning_alter_history=KEEP. Apply holds an exclusive table write lock and verifies up to 8,192 current and historical rows, 2 MiB of retained values and exact microsecond periods. MariaDB renders the new schema when querying past versions."

func mariaDBTimestampHistoryAppendSource(b tableedit.Baseline) bool {
	observed := b
	observed.MariaDBTimestampHistoryObserved = true
	if !observed.ObservedMariaDBTimestampHistory() || b.Target.Reconcile || !b.DependencyProof ||
		b.Facts == nil || !b.Facts.Proof || !mariaDBImplicitTimestampPeriods(b.Facts.Table.Options) ||
		!tableedit.MariaDBRangeTailName(b.Target.Schema) || !tableedit.MariaDBRangeTailName(b.Target.Table) ||
		(!mariaDBStructureModeHas(b, "STRICT_TRANS_TABLES") && !mariaDBStructureModeHas(b, "STRICT_ALL_TABLES")) ||
		!mariaDBStructureModeHas(b, "NO_ENGINE_SUBSTITUTION") || mariaDBStructureModeHas(b, "ORACLE") ||
		mariaDBStructureModeHas(b, "EMPTY_STRING_IS_NULL") || len(b.Facts.Incoming) != 0 || tableedit.CheckDropTable(b) != nil ||
		!mariaDBStructureIdentityGrants(b) {
		return false
	}
	for _, control := range []sc.Option{
		{Name: "systemVersioningAlterHistory", Value: "KEEP"}, {Name: "ownedTriggerCount", Value: "0"},
		{Name: "foreignKeyChecks", Value: "1"}, {Name: "innodbStrictMode", Value: "1"},
	} {
		if !slices.Contains(b.Facts.EngineContext, control) {
			return false
		}
	}
	facts := b.Facts.Table
	if facts.Kind.Value == nil || *facts.Kind.Value != "systemVersioned" || facts.Storage.Value == nil || *facts.Storage.Value != "InnoDB" ||
		!facts.Columns.Complete || len(facts.Columns.Items) != len(b.Columns) || !facts.Indexes.Complete || !facts.Constraints.Complete ||
		len(facts.Constraints.Items) != 1 || !reflect.DeepEqual(facts.Dependencies, sc.DerivedDependencies(facts)) ||
		len(b.Keys) != 1 || len(b.Indexes) == 0 {
		return false
	}
	key := b.Keys[0]
	if key.Kind != "primary" || key.Name != "PRIMARY" || !key.Supported || len(key.Columns) != 2 ||
		!tableedit.MariaDBRangeTailName(key.Columns[0]) || key.Columns[1] != "row_end" {
		return false
	}
	for _, index := range b.Indexes {
		if !index.Supported || index.Unique && (index.Name != "PRIMARY" || index.Owner != "PRIMARY" ||
			!slices.Equal(index.Columns, key.Columns[:1])) {
			return false
		}
	}
	for _, column := range facts.Columns.Items {
		if column.Type.Value == nil || !MariaDBEditableKind(column.Type.Value.Ref.Name) ||
			column.Generated.Value == nil || column.Generated.Value.Kind != "none" ||
			column.Identity.Value == nil || column.Identity.Value.Kind != "none" ||
			column.Visible.Value == nil || !*column.Visible.Value || column.Default.Value == nil ||
			column.Default.Value.Expression != nil || column.OnUpdate.State != "known" || column.OnUpdate.Value != nil ||
			strings.EqualFold(column.Ref.Name, "row_start") || strings.EqualFold(column.Ref.Name, "row_end") {
			return false
		}
	}
	_, ok := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table)
	return ok
}

func mariaDBTimestampHistoryAppendSQL(b tableedit.Baseline, d tableedit.Draft) (string, error) {
	if !d.ValidMariaDBTimestampHistoryAppend() || !mariaDBTimestampHistoryAppendSource(b) ||
		b.MariaDBTimestampHistoryAppendID == "" || len(b.Columns) >= tableedit.MaxColumns {
		return "", errMariaDBTimestampHistoryAppend
	}
	name := d.Columns[0].Name
	if strings.EqualFold(name, "row_start") || strings.EqualFold(name, "row_end") {
		return "", errMariaDBTimestampHistoryAppend
	}
	for _, old := range b.Columns {
		if strings.EqualFold(old.Name, name) {
			return "", tableedit.ErrInvalid
		}
	}
	target := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	return mariaDBDDLPrefix + "ALTER TABLE " + target + " ADD COLUMN " + QuoteIdentifier(name) + " INT DEFAULT NULL" + mariaDBPartitionAppendTail, nil
}

func (s *Session) prepareMariaDBTimestampHistoryAppend(ctx context.Context, b tableedit.Baseline, d tableedit.Draft, out tableedit.Prepared) (tableedit.Prepared, error) {
	sql, risks, err := s.StructureRender(b, d)
	if err != nil {
		return out, err
	}
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		if err := s.mariaDBInnoDBWriteLockControls(); err != nil {
			return err
		}
		current, err := s.readMariaDBStructure(b.Target, s.readStructureFacts)
		if err != nil || current.Fingerprint != b.Fingerprint {
			return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
		}
		identity, err := s.readMariaDBTableIdentity(b.Target)
		if err != nil || identity != b.MariaDBTimestampHistoryAppendID {
			return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
		}
		return nil
	})
	if response.Type != "query.result" {
		return out, errMariaDBTimestampHistoryAppend
	}
	out.SQL, out.Risks = sql, risks
	out.Conditions = []tableedit.Condition{{Operation: tableedit.Operation{Kind: "addColumn", Column: &d.Columns[0]},
		NativeTargetID: b.MariaDBTimestampHistoryAppendID, MariaDBTimestampHistoryAppend: true}}
	out.Consequences = []tableedit.Consequence{{Kind: "timestampHistory", Object: b.Target.Table,
		Message: "The new column is NULL in every existing current and historical row. Queries for past versions expose the new column while retaining the existing values and period timestamps."}}
	return out, nil
}

func (s *Session) applyMariaDBTimestampHistoryAppend(ctx context.Context, b tableedit.Baseline, sql []string, c tableedit.Condition, progress func(string)) tableedit.Execution {
	ctx, cancel := context.WithTimeout(ctx, ExecuteTimeout)
	defer cancel()
	refused := tableedit.Execution{State: "notStarted", Message: "The original history table, effective KEEP setting or exact rows could not be verified. No native ALTER was sent."}
	if len(sql) != 1 || c.Operation.Kind != "addColumn" || c.Operation.Column == nil || c.NativeTargetID != b.MariaDBTimestampHistoryAppendID {
		return refused
	}
	column := *c.Operation.Column
	expected, err := mariaDBTimestampHistoryAppendSQL(b, tableedit.Draft{AuthoringVersion: 2,
		MariaDBTimestampHistoryAppend: true, Columns: []tableedit.Column{column}})
	if err != nil || sql[0] != expected {
		return refused
	}

	var observation *tableedit.Baseline
	dispatched, acknowledged, originalPreserved := false, false, false
	const proofFailed = "MariaDB acknowledged the history append, but the original identity, retained rows or NULLs for every version could not be verified. Reconcile without retrying."
	response := s.executeWith(ctx, protocol.Command{Type: "structure.apply"}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" {
			return &adapter.ConnectionError{Category: "validation", Message: refused.Message}
		}
		if err := s.mariaDBInnoDBWriteLockControls(); err != nil {
			return err
		}
		if err := s.acquireMariaDBStructureLock(b, false); err != nil {
			return err
		}
		defer func() {
			if !s.releaseMariaDBStructureLock() {
				observation = nil
			}
		}()
		readLockedTarget := func() (tableedit.Baseline, error) {
			fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
			if err != nil || !mariaDBTimestampHistoryAppendSource(fresh) {
				return fresh, tableedit.ErrStale
			}
			fresh.MariaDBTimestampHistoryAppendID, err = s.readMariaDBTableIdentity(b.Target)
			if err != nil || fresh.MariaDBTimestampHistoryAppendID != b.MariaDBTimestampHistoryAppendID {
				return fresh, tableedit.ErrStale
			}
			return fresh, nil
		}
		fresh, err := readLockedTarget()
		if err != nil || fresh.Fingerprint != b.Fingerprint {
			return &adapter.ConnectionError{Category: "conflict", Message: refused.Message}
		}
		before, err := s.captureMariaDBTimestampHistoryRows(fresh)
		if err != nil || before.counter != nil || before.lastID == nil {
			return &adapter.ConnectionError{Category: "validation", Message: refused.Message}
		}
		warnings := false
		run := func() error {
			if progress != nil {
				progress("running")
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			dispatched = true
			result, err := s.work.client.Execute(sql[0])
			if result != nil {
				warnings = result.Warnings != 0
				result.Close()
			}
			return err
		}
		if s.structureExecuteOverride != nil {
			err = s.structureExecuteOverride(run)
		} else {
			err = run()
		}
		if err != nil {
			var native *wire.MyError
			if dispatched && !s.closed.Load() && ctx.Err() == nil && errors.As(err, &native) {
				current, observedErr := readLockedTarget()
				if observedErr == nil && current.Fingerprint == fresh.Fingerprint {
					rows, rowErr := s.captureMariaDBTimestampHistoryRows(current)
					originalPreserved = rowErr == nil && before.preserved(rows)
				}
			}
			return err
		}
		acknowledged = true
		if progress != nil {
			progress("acknowledged")
		}
		after, err := readLockedTarget()
		if warnings || err != nil || !mariaDBTypedStructurePreserved(fresh, after, c) || !mariaDBNativeStructurePreserved(fresh, after, c) {
			return &adapter.ConnectionError{Category: "validation", Message: proofFailed}
		}
		rows, err := s.captureMariaDBTimestampHistoryRows(after, column.Name)
		if err != nil || !before.preserved(rows) {
			return &adapter.ConnectionError{Category: "validation", Message: proofFailed}
		}
		q := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
		if err := s.verifyMariaDBStoredAppendValues("SELECT 1 FROM "+q+" FOR SYSTEM_TIME ALL WHERE "+QuoteIdentifier(column.Name)+" IS NOT NULL LIMIT 1",
			"The added history column was not proven NULL for every row."); err != nil {
			return err
		}
		after.MariaDBTimestampHistoryObserved = true
		observation = &after
		return nil
	})
	switch {
	case acknowledged && observation != nil:
		return tableedit.Execution{State: "applied", Observation: observation}
	case acknowledged:
		return tableedit.Execution{State: "applied", Message: proofFailed}
	case !dispatched:
		return refused
	case originalPreserved && response.Connected && !response.OutcomeUnknown:
		return tableedit.Execution{State: "failed", Message: "MariaDB rejected the append and retained the exact original history table."}
	default:
		return tableedit.Execution{State: "unknown", Message: "The history append acknowledgement is unknown. Reconcile without retrying."}
	}
}
