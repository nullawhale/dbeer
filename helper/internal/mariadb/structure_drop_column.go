package mariadb

import (
	"errors"
	"slices"

	"dbeer/helper/internal/adapter"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func mariaDBDropColumnSQL(b tableedit.Baseline, name string) string {
	target := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	return mariaDBDDLPrefix + "ALTER TABLE " + target + " DROP COLUMN " + QuoteIdentifier(name) + ", ALGORITHM=INSTANT, LOCK=NONE;"
}

func (s *Session) acquireMariaDBStandaloneWriteLock(b tableedit.Baseline) error {
	return s.acquireMariaDBStandaloneTableLock(b.Target, "")
}

func (s *Session) acquireMariaDBStandaloneTableLock(target tableedit.Target, sharedTables string) error {
	controls, err := s.work.client.Execute("SELECT @@SESSION.innodb_table_locks,@@GLOBAL.wsrep_provider")
	if err != nil {
		return err
	}
	defer controls.Close()
	if controls.RowNumber() != 1 || controls.ColumnNumber() != 2 {
		return tableedit.ErrUnsupported
	}
	locking, lockErr := controls.GetString(0, 0)
	provider, providerErr := controls.GetString(0, 1)
	if lockErr != nil || providerErr != nil || locking != "1" || provider != "none" {
		return &adapter.ConnectionError{Category: "validation", Message: "Removal requires active InnoDB table locking on standalone MariaDB."}
	}
	qualified := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	result, err := s.work.client.Execute("LOCK TABLES " + qualified + " WRITE" + sharedTables + " WAIT 5")
	if result != nil {
		result.Close()
	}
	var rejection *wire.MyError
	if err != nil && !errors.As(err, &rejection) {
		// Retiring the owner releases a lock whose successful reply was lost.
		s.Close()
	}
	return err
}

func mariaDBCheckDropColumn(b tableedit.Baseline, name string) error {
	if b.Target.Create || b.Facts == nil || !b.Facts.Proof || b.Advanced != nil ||
		b.Facts.Table.Storage.Value == nil || *b.Facts.Table.Storage.Value != "InnoDB" ||
		!b.Facts.Table.Options.Complete || !b.Facts.Table.Dependencies.Complete {
		return errors.New("MariaDB column removal requires complete native dependency and option metadata for an ordinary permanent InnoDB table.")
	}
	for _, setting := range []string{"foreignKeyChecks", "checkConstraintChecks"} {
		if !slices.ContainsFunc(b.Facts.EngineContext, func(o sc.Option) bool { return o.Name == setting && o.Value == "1" }) {
			return errors.New("MariaDB column removal requires foreign-key and CHECK enforcement already active.")
		}
	}
	selected, ok := tableedit.FindColumn(b, name)
	if !ok || selected.Generated.Value == nil || selected.Generated.Value.Kind != "none" || selected.Identity.Value == nil || selected.Identity.Value.Kind != "none" {
		return errors.New("Select an existing ordinary column without generation or AUTO_INCREMENT.")
	}
	for _, column := range b.Facts.Table.Columns.Items {
		if column.Ref.Name != name && (column.Default.Value == nil || column.Generated.Value == nil || column.OnUpdate.State != "known") {
			return errors.New("A retained column has incomplete native expression metadata. Review its dependencies before removing another column.")
		}
	}
	for _, key := range b.Facts.Table.Constraints.Items {
		if key.Kind.Value == nil || *key.Kind.Value == "" || *key.Kind.Value == "c" && key.Check.Value == nil {
			return errors.New("A table constraint has incomplete native dependency metadata.")
		}
	}
	for _, dependency := range b.Facts.Table.Dependencies.Items {
		// The catalog graph includes the table's ownership edge to every column.
		owned := dependency.Kind == "catalogReference" && dependency.From == b.Facts.Table.Ref
		if dependency.To == selected.Ref && !owned {
			return errors.New("The selected column has a native dependency that requires an explicit repair.")
		}
	}
	// PlanOperations applies CheckDropColumn to this drop-only draft, so no
	// index, key or other planned change can satisfy its dependency checks.
	return nil
}
