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

func mariaDBOrdinaryMigrationSQL(b tableedit.Baseline, op tableedit.Operation) (string, error) {
	if b.NativeTargetID == "" || !mariaDBReorderDictionaryTarget(b.Target) || mariaDBCheckDropTable(b) != nil || !mariaDBStructureIdentityGrants(b) ||
		!mariaDBStructureModeHas(b, "NO_ENGINE_SUBSTITUTION") {
		return "", errMariaDBMigrationScope
	}
	if _, ok := mariaDBNativeStructure(b.NativeDefinition, mariaDBStructureMode(b), b.Target.Table); !ok {
		return "", errMariaDBMigrationScope
	}
	for _, key := range b.Keys {
		if !key.Supported || key.Kind == "foreign" {
			return "", errMariaDBMigrationScope
		}
	}
	if len(b.Facts.Incoming) != 0 || !b.Facts.Table.Options.Complete {
		return "", errMariaDBMigrationScope
	}
	for _, column := range b.Facts.Table.Columns.Items {
		if column.Type.Value == nil || !MariaDBEditableKind(column.Type.Value.Ref.Name) ||
			column.Default.Value == nil || column.Default.Value.Expression != nil ||
			column.Generated.Value == nil || column.Generated.Value.Kind != "none" ||
			column.Identity.Value == nil || column.Identity.Value.Kind != "none" ||
			column.OnUpdate.State != "known" || column.OnUpdate.Value != nil {
			return "", errMariaDBMigrationScope
		}
	}
	for _, key := range b.Facts.Table.Constraints.Items {
		if key.Kind.Value == nil || (*key.Kind.Value != "p" && *key.Kind.Value != "u") {
			return "", errMariaDBMigrationScope
		}
	}
	for _, index := range b.Facts.Table.Indexes.Items {
		if !tableedit.IndexSupported(index) {
			return "", errMariaDBMigrationScope
		}
	}
	target := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	switch op.Kind {
	case "addColumn":
		column := op.Column
		if column == nil || !column.Valid() || !column.Nullable || column.Generated != nil || column.Identity != nil ||
			(column.Type.Kind != "integer" && column.Type.Kind != "bigint") ||
			(column.Default.Kind != "none" && column.Default.Kind != "null") ||
			slices.ContainsFunc(b.Columns, func(old tableedit.ObservedColumn) bool { return strings.EqualFold(old.Name, column.Name) }) {
			return "", errMariaDBMigrationScope
		}
		plain := *column
		plain.Default = tableedit.Default{Kind: "null"}
		definition, err := mariaDBStructureColumn(plain)
		if err != nil {
			return "", err
		}
		return mariaDBDDLPrefix + "ALTER TABLE " + target + " ADD COLUMN " + definition + ", ALGORITHM=INSTANT, LOCK=NONE;", nil
	case "renameTable":
		if op.Name == nil || !tableedit.MariaDBRangeTailName(*op.Name) || strings.EqualFold(b.Target.Table, *op.Name) {
			return "", errMariaDBMigrationScope
		}
		destination := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(*op.Name)
		return mariaDBDDLPrefix + "ALTER TABLE " + target + " RENAME TO " + destination + ", ALGORITHM=INSTANT, LOCK=EXCLUSIVE;", nil
	}
	return "", errMariaDBMigrationScope
}

const mariaDBRenameGrantLocks = ", mysql.tables_priv READ, mysql.columns_priv READ"

var errMariaDBRenameGrants = &adapter.ConnectionError{Category: "validation",
	Message: "MariaDB table rename requires verified absence of table- and column-specific grants on both names, including grants on the vacant destination."}

func (s *Session) requireMariaDBRenameGrantAbsence(source, destination tableedit.Target) error {
	for _, table := range []string{"mysql.tables_priv", "mysql.columns_priv"} {
		r, err := s.work.client.Execute("SELECT 1 FROM "+table+" WHERE LOWER(Db)=LOWER(?) AND (LOWER(Table_name)=LOWER(?) OR LOWER(Table_name)=LOWER(?)) LIMIT 1",
			source.Schema, source.Table, destination.Table)
		if err != nil {
			return err
		}
		clean := r.ColumnNumber() == 1 && r.RowNumber() == 0 && r.Warnings == 0
		r.Close()
		if !clean {
			return errMariaDBRenameGrants
		}
	}
	return nil
}

func (s *Session) reviewMariaDBRenameGrants(ctx context.Context, source, destination tableedit.Target) error {
	reply := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		return s.requireMariaDBRenameGrantAbsence(source, destination)
	})
	if reply.Type != "query.result" {
		return errMariaDBRenameGrants
	}
	return nil
}

func (s *Session) applyMariaDBOrdinaryMigration(ctx context.Context, b tableedit.Baseline, sql string, c tableedit.Condition, progress func(string)) tableedit.Execution {
	ctx, cancel := context.WithTimeout(ctx, ExecuteTimeout)
	defer cancel()
	expected, err := mariaDBOrdinaryMigrationSQL(b, c.Operation)
	if err != nil || expected != sql || c.NativeTargetID != b.NativeTargetID {
		return tableedit.Execution{State: "notStarted", Message: "The retained ordinary MariaDB migration unit is invalid."}
	}
	target := tableedit.StepTarget(b.Target, c)
	rename := target != b.Target
	grantLocks := ""
	if rename {
		grantLocks = mariaDBRenameGrantLocks
	}
	var dispatched, acknowledged, unchanged, warnings bool
	var observed *tableedit.Baseline
	unverified := &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
	response := s.executeWith(ctx, protocol.Command{Type: "structure.apply"}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" {
			return unverified
		}
		if err := s.mariaDBInnoDBWriteLockControls(); err != nil {
			return err
		}
		if err := s.acquireMariaDBStandaloneTableLock(b.Target, grantLocks); err != nil {
			return err
		}
		defer func() {
			if s.closed.Load() {
				return
			}
			r, err := s.work.client.Execute("UNLOCK TABLES")
			if r != nil {
				r.Close()
			}
			if err != nil {
				observed = nil
				s.Close()
			}
		}()
		if rename {
			if err := s.requireMariaDBRenameGrantAbsence(b.Target, target); err != nil {
				return err
			}
		}
		fresh, err := s.readLockedMariaDBStructure(ctx, b.Target)
		if err != nil || fresh.Fingerprint != b.Fingerprint {
			return unverified
		}
		fresh.NativeTargetID, err = s.readMariaDBTableIdentity(b.Target)
		if err != nil || fresh.NativeTargetID != c.NativeTargetID {
			return unverified
		}
		beforeRows, err := s.captureMariaDBStructureRows(fresh)
		if err != nil {
			return err
		}
		run := func() error {
			if progress != nil {
				progress("running")
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			dispatched = true
			r, err := s.work.client.Execute(sql)
			if r != nil {
				warnings = r.Warnings != 0
				r.Close()
			}
			return err
		}
		if s.structureExecuteOverride != nil {
			err = s.structureExecuteOverride(run)
		} else {
			err = run()
		}
		if err != nil {
			var rejected *wire.MyError
			if dispatched && errors.As(err, &rejected) && !s.closed.Load() {
				currentID, idErr := s.readMariaDBTableIdentity(b.Target)
				current, readErr := s.readLockedMariaDBStructure(ctx, b.Target)
				unchanged = idErr == nil && readErr == nil && currentID == c.NativeTargetID && current.Fingerprint == fresh.Fingerprint
			}
			return err
		}
		acknowledged = true
		if progress != nil {
			progress("acknowledged")
		}
		if warnings {
			return unverified
		}
		if rename {
			// ALTER RENAME is atomic, but the SQL-layer lock does not move to
			// the new name. A second lock must observe the same physical table.
			if err := s.acquireMariaDBStandaloneTableLock(target, grantLocks); err != nil {
				return err
			}
			if err := s.requireMariaDBRenameGrantAbsence(b.Target, target); err != nil {
				return err
			}
		}
		after, err := s.readLockedMariaDBStructure(ctx, target)
		if err != nil {
			return err
		}
		after.NativeTargetID, err = s.readMariaDBTableIdentity(target)
		if err != nil || !s.StructureVerifyMigrationSource(fresh, after, []tableedit.Condition{c}) {
			return unverified
		}
		var excluded []string
		if c.Operation.Kind == "addColumn" {
			qualified := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
			excluded = []string{c.Operation.Column.Name}
			r, err := s.work.client.Execute("SELECT 1 FROM " + qualified + " WHERE " + QuoteIdentifier(excluded[0]) + " IS NOT NULL LIMIT 1")
			if err != nil {
				return err
			}
			ok := r.RowNumber() == 0 && r.Warnings == 0
			r.Close()
			if !ok {
				return unverified
			}
		}
		afterRows, err := s.captureMariaDBStructureRows(after, excluded...)
		if err != nil || !beforeRows.preserved(afterRows) {
			return unverified
		}
		observed = &after
		return nil
	})
	switch {
	case acknowledged && observed != nil:
		return tableedit.Execution{State: "applied", Observation: observed}
	case acknowledged:
		return tableedit.Execution{State: "applied", Message: "MariaDB acknowledged the migration unit, but its original physical identity, metadata, or retained values could not be verified. Reconcile without replay."}
	case !dispatched && response.Message == errMariaDBRenameGrants.Message:
		return tableedit.Execution{State: "notStarted", Message: errMariaDBRenameGrants.Message + " No DDL was sent."}
	case !dispatched:
		return tableedit.Execution{State: "notStarted", Message: "The original MariaDB table identity, native dependencies, or bounded row evidence could not be established. No DDL was sent."}
	case unchanged && response.Connected && !response.OutcomeUnknown:
		return tableedit.Execution{State: "failed", Message: "MariaDB rejected the migration unit (SQLSTATE " + response.SQLState + ")."}
	default:
		s.Close()
		return tableedit.Execution{State: "unknown", Message: "MariaDB did not confirm the outcome of the reviewed migration unit. Reconcile without replay."}
	}
}
