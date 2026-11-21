package mariadb

import (
	"context"
	"errors"

	"dbeer/helper/internal/tableedit"
)

var errMariaDBMigrationScope = errors.New("Native MariaDB migrations support one reviewed column rename, plain supporting-index addition or foreign-key repair per unit on existing ordinary InnoDB tables in the same database.")

func (s *Session) StructurePrepareMigration(ctx context.Context, b tableedit.Baseline, d tableedit.Draft, load func(tableedit.Target) (tableedit.Baseline, error)) (tableedit.Prepared, error) {
	if b.Target.Create || b.Advanced != nil || d.RenameTable != nil || d.NeedsAuthoringV4() || d.NeedsAuthoringV5() ||
		len(d.Columns) != 0 || len(d.Changes)+len(d.Keys)+len(d.Indexes) != 1 {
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
	normalized, ok := mariaDBExpectedForeignNames(before, after, source, conditions[0])
	if !ok {
		return after, tableedit.ErrStale
	}
	return normalized, nil
}

func (*Session) StructureVerifyMigrationSource(before, after tableedit.Baseline, conditions []tableedit.Condition) bool {
	return len(conditions) == 1 && before.Target == after.Target &&
		mariaDBTypedStructurePreserved(before, after, conditions[0]) && mariaDBNativeStructurePreserved(before, after, conditions[0])
}

var _ tableedit.MigrationAdapter = (*Session)(nil)
var _ tableedit.MigrationReferenceNormalizer = (*Session)(nil)
var _ tableedit.MigrationSourceVerifier = (*Session)(nil)
