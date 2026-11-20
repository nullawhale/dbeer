package mariadb

import (
	"errors"
	"slices"

	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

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
