package mariadb

import (
	"context"
	"errors"

	"dbeer/helper/internal/tableedit"
)

var errMariaDBMigrationScope = errors.New("Native MariaDB migrations support one reviewed column rename, plain supporting-index addition, foreign-key repair, or standalone ordinary column append or table rename per unit on existing InnoDB tables in the same database.")

func (s *Session) StructurePrepareMigration(ctx context.Context, b tableedit.Baseline, d tableedit.Draft, load func(tableedit.Target) (tableedit.Baseline, error)) (tableedit.Prepared, error) {
	if b.Target.Create {
		return s.prepareMariaDBMigrationCreate(ctx, b, d)
	}
	if b.Advanced != nil || d.NeedsAuthoringV4() || d.NeedsAuthoringV5() || d.MariaDBCreateEngine != "" || d.MariaDBTimestampHistory || d.MariaDBStoredAppend {
		return tableedit.Prepared{}, errMariaDBMigrationScope
	}
	if d.RenameTable != nil || len(d.Columns) != 0 {
		if d.AllowDestructive || len(d.Changes)+len(d.Keys)+len(d.Indexes) != 0 ||
			(d.RenameTable != nil && len(d.Columns) != 0) || (d.RenameTable == nil && len(d.Columns) != 1) {
			return tableedit.Prepared{}, errMariaDBMigrationScope
		}
		prepared, err := s.prepareMariaDBStructure(ctx, b, d, load, true)
		if err != nil || len(prepared.Conditions) != 1 || len(prepared.SQL) != 1 {
			if err == nil {
				err = errMariaDBMigrationScope
			}
			return tableedit.Prepared{}, err
		}
		condition := &prepared.Conditions[0]
		sql, err := mariaDBOrdinaryMigrationSQL(b, condition.Operation)
		if err != nil {
			return tableedit.Prepared{}, err
		}
		prepared.SQL[0] = sql
		condition.MariaDBOrdinaryMigration = true
		condition.NativeTargetID = b.NativeTargetID
		prepared.Risks = append(prepared.Risks, "Apply verifies the original InnoDB table identity and exact retained values (up to 100,000 rows and 32 MiB) using bounded owner WRITE locks. ALGORITHM=INSTANT prevents a table rebuild.")
		if d.RenameTable != nil {
			if prepared.ResultTarget == nil {
				return tableedit.Prepared{}, errMariaDBMigrationScope
			}
			if err := s.reviewMariaDBRenameGrants(ctx, b.Target, *prepared.ResultTarget); err != nil {
				return tableedit.Prepared{}, err
			}
			prepared.Risks = append(prepared.Risks, "Rename requires both names to have no table- or column-specific grants. Apply takes shared locks on the native grant tables, which can briefly delay grant changes. MariaDB may release the old-name lock before the same owner locks and verifies the destination.")
		}
		return prepared, nil
	}
	if len(d.Changes)+len(d.Keys)+len(d.Indexes) != 1 {
		return tableedit.Prepared{}, errMariaDBMigrationScope
	}
	if len(d.Changes) == 1 {
		change := d.Changes[0]
		if change.RenameTo == nil || change != (tableedit.ColumnChange{Name: change.Name, RenameTo: change.RenameTo}) {
			return tableedit.Prepared{}, errMariaDBMigrationScope
		}
	}
	if len(d.Keys) == 1 && (d.Keys[0].Kind != "foreign" || d.Keys[0].Action != "add" && d.Keys[0].Action != "drop") {
		return tableedit.Prepared{}, errMariaDBMigrationScope
	}
	if len(d.Indexes) == 1 {
		index := d.Indexes[0]
		if index.Action != "add" || index.Unique || index.Definition != nil || len(index.Columns) != 1 || !mariaDBOnlineIndexEligible(b) {
			return tableedit.Prepared{}, errMariaDBMigrationScope
		}
		if err := mariaDBCheckOnlineIndex(b, index); err != nil {
			return tableedit.Prepared{}, err
		}
	}
	prepareReference := func(target tableedit.Target) (tableedit.Baseline, error) {
		if target.Schema != b.Target.Schema || target.Create {
			return tableedit.Baseline{}, errMariaDBMigrationScope
		}
		ref, err := load(target)
		if err == nil && ref.Advanced != nil {
			err = errMariaDBMigrationScope
		}
		return ref, err
	}
	prepared, err := s.prepareMariaDBStructure(ctx, b, d, prepareReference, true)
	if err == nil && len(prepared.SQL) != 1 {
		return tableedit.Prepared{}, errors.New("Select an explicit supporting index before the foreign-key repair. The migration does not create a supporting index automatically.")
	}
	return prepared, err
}

func (s *Session) StructureMigrationRetire() {
	s.Close()
}

func (*Session) StructureNormalizeMigrationReference(before, after, source tableedit.Baseline, conditions []tableedit.Condition) (tableedit.Baseline, error) {
	if len(conditions) != 1 {
		return after, tableedit.ErrInvalid
	}
	if before.Target.Create && after.Target.Create {
		// A still-absent destination has no table-local FK inventory.
		return after, nil
	}
	normalized, ok := mariaDBExpectedForeignNames(before, after, source, conditions[0])
	if !ok {
		return after, tableedit.ErrStale
	}
	return normalized, nil
}

func (*Session) StructureVerifyMigrationSource(before, after tableedit.Baseline, conditions []tableedit.Condition) bool {
	if len(conditions) != 1 {
		return false
	}
	c := conditions[0]
	if c.MariaDBOrdinaryMigration {
		if after.Target != tableedit.StepTarget(before.Target, c) || c.NativeTargetID == "" ||
			before.NativeTargetID != c.NativeTargetID || after.NativeTargetID != c.NativeTargetID {
			return false
		}
	} else if before.Target != after.Target {
		return false
	}
	return mariaDBTypedStructurePreserved(before, after, c) && mariaDBNativeStructurePreserved(before, after, c)
}

var _ tableedit.MigrationAdapter = (*Session)(nil)
var _ tableedit.MigrationReferenceNormalizer = (*Session)(nil)
var _ tableedit.MigrationSourceVerifier = (*Session)(nil)
