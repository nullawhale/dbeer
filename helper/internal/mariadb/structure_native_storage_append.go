package mariadb

import (
	"context"
	"errors"
	"slices"
	"strings"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func mariaDBNativeStorageAppendEngine(b tableedit.Baseline) string {
	if b.Facts != nil && b.Facts.Table.Storage.Value != nil {
		engine := *b.Facts.Table.Storage.Value
		if b.ObservedExplicitMariaDBCreate(engine) {
			return engine
		}
	}
	return ""
}

const mariaDBNativeStorageAppendShape = "MariaDB COPY supports one new nullable signed INT with DEFAULT NULL on the exact plain Aria PAGE or MyISAM FIXED storage shape."

func mariaDBNativeStorageAppendSource(b tableedit.Baseline) error {
	engine := mariaDBNativeStorageAppendEngine(b)
	if engine == "" {
		return errors.New(mariaDBNativeStorageAppendShape)
	}
	if !mariaDBStructureModeHas(b, "NO_ENGINE_SUBSTITUTION") || !mariaDBStructureModeHas(b, "STRICT_ALL_TABLES") && !mariaDBStructureModeHas(b, "STRICT_TRANS_TABLES") ||
		mariaDBStructureModeHas(b, "ORACLE") || mariaDBStructureModeHas(b, "EMPTY_STRING_IS_NULL") || mariaDBStructureModeHas(b, "NO_DIR_IN_CREATE") {
		return errors.New("MariaDB storage append requires already active strict and NO_ENGINE_SUBSTITUTION modes with complete native definition visibility.")
	}
	facts := b.Facts
	if !facts.Proof || !facts.Table.Dependencies.Complete || !facts.Table.Options.Complete || len(facts.Incoming) != 0 ||
		!slices.Contains(facts.EngineContext, sc.Option{Name: "ownedTriggerCount", Value: "0"}) {
		return errors.New("MariaDB storage append requires complete native dependency visibility and a trigger-free table.")
	}
	for _, dependencies := range facts.Dependents {
		if len(dependencies) != 0 {
			return errors.New("MariaDB storage append requires an independent table for the reviewed rebuild.")
		}
	}
	if facts.Table.Charset.Value == nil || facts.Table.Collation.Value == nil || len(facts.Table.Columns.Items) != len(b.Columns) {
		return errors.New(mariaDBNativeStorageAppendShape)
	}
	retained := make([]tableedit.Column, len(b.Columns))
	for i, old := range b.Columns {
		typed := facts.Table.Columns.Items[i]
		typ, ok := tableedit.ColumnType(typed, "mariadb")
		if !ok || typ.Kind != "integer" && typ.Kind != "bigint" || old.Name != typed.Ref.Name {
			return errors.New(mariaDBNativeStorageAppendShape)
		}
		retained[i] = tableedit.Column{Name: old.Name, Type: typ, Nullable: old.Nullable}
	}
	if !mariaDBPlainStorageDefinition(b, engine, retained, *facts.Table.Charset.Value, facts.Table.Collation.Value.Name) {
		return errors.New(mariaDBNativeStorageAppendShape)
	}
	return nil
}

func mariaDBNativeStorageAppendSQL(b tableedit.Baseline, column tableedit.Column) (string, error) {
	if !column.Valid() || column.Type != (tableedit.DataType{Kind: "integer"}) || !column.Nullable ||
		column.Default.Kind != "null" || column.Generated != nil || column.Identity != nil || len(b.Columns) >= tableedit.MaxColumns {
		return "", errors.New(mariaDBNativeStorageAppendShape)
	}
	if err := mariaDBNativeStorageAppendSource(b); err != nil {
		return "", err
	}
	for _, old := range b.Columns {
		if strings.EqualFold(old.Name, column.Name) {
			return "", tableedit.ErrInvalid
		}
	}
	q := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	return mariaDBDDLPrefix + "ALTER TABLE " + q + " ADD COLUMN " + QuoteIdentifier(column.Name) + " INT NULL DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE;", nil
}

func prepareMariaDBNativeStorageAppend(b tableedit.Baseline, d tableedit.Draft, out tableedit.Prepared) (tableedit.Prepared, error) {
	if !d.AllowDestructive || d.DropTable || d.RenameTable != nil || d.MariaDBCreateEngine != "" || d.NeedsAuthoringV5() ||
		len(d.Columns) != 1 || len(d.Changes)+len(d.Keys)+len(d.Indexes) != 0 {
		return out, errors.New("Review the MariaDB storage rebuild as one standalone append with explicit permission.")
	}
	sql, err := mariaDBNativeStorageAppendSQL(b, d.Columns[0])
	if err != nil {
		return out, err
	}
	out.SQL = []string{sql}
	out.Conditions = []tableedit.Condition{{Operation: tableedit.Operation{Kind: "addColumn", Column: &d.Columns[0]}, MariaDBNativeStorageAppend: mariaDBNativeStorageAppendEngine(b)}}
	out.Risks = append(out.Risks, "ALGORITHM=COPY with LOCK=EXCLUSIVE rebuilds the nontransactional table. Apply holds a bounded native table write lock through exact row and metadata verification. Acknowledged DDL survives Stop.")
	out.Consequences = []tableedit.Consequence{{Kind: "storageRebuild", Object: b.Target.Table, Message: "Existing rows and storage options are checked under the write lock. The appended column starts as NULL in every retained row."}}
	return out, nil
}

func (s *Session) applyMariaDBNativeStorageAppend(ctx context.Context, b tableedit.Baseline, sql []string, condition tableedit.Condition, progress func(string)) tableedit.Execution {
	ctx, cancel := context.WithTimeout(ctx, ExecuteTimeout)
	defer cancel()
	column := condition.Operation.Column
	if len(sql) != 1 || column == nil {
		return tableedit.Execution{State: "notStarted", Message: tableedit.ErrUnsupported.Error()}
	}
	reviewed, err := mariaDBNativeStorageAppendSQL(b, *column)
	if err != nil || sql[0] != reviewed {
		return tableedit.Execution{State: "notStarted", Message: tableedit.ErrUnsupported.Error()}
	}
	dispatched, applied, originalPreserved := false, false, false
	message := ""
	var observation *tableedit.Baseline
	response := s.executeWith(ctx, protocol.Command{Type: "structure.apply"}, func(_ *collector, _ *wire.Result) error {
		locked := false
		defer func() {
			if locked && !s.releaseMariaDBStructureLock() && applied {
				message = "MariaDB acknowledged COPY, but release of the table lock could not be verified. The owner was closed."
			}
		}()
		var before *mariaDBStructureRows
		// The admitted advanced kind describes storage only, so this witness has no partitions.
		unpartitioned := b
		unpartitioned.Advanced = nil
		execute := func() error {
			if err := s.acquireMariaDBStructureLock(b, false); err != nil {
				return err
			}
			locked = true
			fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
			if err != nil || fresh.Fingerprint != b.Fingerprint {
				return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
			}
			if err := s.readMariaDBExplicitCreateEngine(mariaDBNativeStorageAppendEngine(b)); err != nil {
				return err
			}
			before, err = s.captureMariaDBStructureRows(unpartitioned)
			if err != nil {
				return err
			}
			if progress != nil {
				progress("running")
			}
			if err := ctx.Err(); err != nil {
				return &adapter.ConnectionError{Category: "cancelled", Message: "Cancelled before native COPY dispatch."}
			}
			dispatched = true
			result, err := s.work.client.Execute(sql[0])
			if result != nil {
				if result.Warnings != 0 {
					message = "MariaDB acknowledged COPY with warnings. Reconcile before further work."
				}
				result.Close()
			}
			return err
		}
		var err error
		if s.structureExecuteOverride != nil {
			err = s.structureExecuteOverride(execute)
		} else {
			err = execute()
		}
		if err != nil {
			var native *wire.MyError
			if dispatched && errors.As(err, &native) && ctx.Err() == nil && !s.closed.Load() {
				fresh, readErr := s.readLockedMariaDBStructure(ctx, b.Target)
				if readErr == nil && fresh.Fingerprint == b.Fingerprint {
					after, scanErr := s.captureMariaDBStructureRows(unpartitioned)
					originalPreserved = scanErr == nil && before.preserved(after)
				}
			}
			return err
		}
		applied = true
		if progress != nil {
			progress("acknowledged")
		}
		fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
		if err != nil || !mariaDBTypedStructurePreserved(b, fresh, condition) || !mariaDBNativeStructurePreserved(b, fresh, condition) {
			message = "MariaDB acknowledged COPY, but complete native metadata preservation could not be verified. Reconcile before further work."
			return err
		}
		after, err := s.captureMariaDBStructureRows(unpartitioned)
		if err != nil || !before.preserved(after) {
			message = "MariaDB acknowledged COPY, but exact retained rows could not be verified. Reconcile before further work."
			return err
		}
		q := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
		nulls, err := s.work.client.Execute("SELECT 1 FROM " + q + " WHERE " + QuoteIdentifier(column.Name) + " IS NOT NULL LIMIT 1")
		if nulls != nil {
			defer nulls.Close()
		}
		if err != nil || nulls == nil || nulls.RowNumber() != 0 || nulls.Warnings != 0 {
			message = "MariaDB acknowledged COPY, but the appended NULL values could not be verified. Reconcile before further work."
			return err
		}
		if message == "" && mariaDBNativeStorageAppendSource(fresh) == nil {
			fresh.MariaDBNativeStorageAppendReady = true
			observation = &fresh
		}
		return nil
	})
	switch {
	case applied:
		if message != "" {
			observation = nil
		}
		return tableedit.Execution{State: "applied", Message: message, Observation: observation}
	case !dispatched:
		return tableedit.Execution{State: "notStarted", Message: "No native COPY was sent (" + response.Category + "). Reconcile and prepare a new preview."}
	case originalPreserved && response.Connected && !response.OutcomeUnknown:
		return tableedit.Execution{State: "failed", Message: "MariaDB rejected COPY and the locked original metadata and rows were preserved."}
	default:
		return tableedit.Execution{State: "unknown", Message: "The native COPY outcome could not be verified. Reconcile without retrying."}
	}
}
