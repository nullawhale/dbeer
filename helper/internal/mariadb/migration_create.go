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

var errMariaDBMigrationCreate = &adapter.ConnectionError{Category: "validation",
	Message: "MariaDB migration CREATE requires an absent InnoDB target, plain INT or BIGINT columns, and one explicit non-null PRIMARY key."}

func mariaDBMigrationCreateSQL(b tableedit.Baseline, d tableedit.Draft) (string, error) {
	if b.Engine != "mariadb" || !b.Target.Create || !mariaDBReorderDictionaryTarget(b.Target) || !tableedit.ValidBaseline(b) ||
		b.Facts == nil || !slices.Contains(b.Facts.EngineContext, sc.Option{Name: "autocommit", Value: "1"}) ||
		!mariaDBStructureModeHas(b, "NO_ENGINE_SUBSTITUTION") || mariaDBStructureModeHas(b, "ORACLE") ||
		mariaDBStructureModeHas(b, "EMPTY_STRING_IS_NULL") || d.ValidateForEngine("mariadb") != nil ||
		d.AllowDestructive || d.NeedsAuthoringV4() || d.NeedsAuthoringV5() || d.RenameTable != nil ||
		d.MariaDBCreateEngine != "" || d.MariaDBTimestampHistory || d.MariaDBStoredAppend ||
		len(d.Changes)+len(d.Indexes) != 0 || len(d.Columns) == 0 || len(d.Keys) != 1 {
		return "", errMariaDBMigrationCreate
	}
	key := d.Keys[0]
	if key.Action != "add" || key.Kind != "primary" || key.Name != "PRIMARY" || len(key.Columns) != 1 {
		return "", errMariaDBMigrationCreate
	}
	parts := make([]string, 0, len(d.Columns)+1)
	names := map[string]bool{}
	primary := false
	for _, column := range d.Columns {
		if !tableedit.MariaDBRangeTailName(column.Name) || names[strings.ToLower(column.Name)] ||
			(column.Type.Kind != "integer" && column.Type.Kind != "bigint") || column.Generated != nil || column.Identity != nil ||
			(column.Default.Kind != "none" && column.Default.Kind != "null") {
			return "", errMariaDBMigrationCreate
		}
		names[strings.ToLower(column.Name)] = true
		primary = primary || column.Name == key.Columns[0] && !column.Nullable
		definition, err := mariaDBStructureColumn(column)
		if err != nil {
			return "", err
		}
		parts = append(parts, definition)
	}
	if !primary {
		return "", errMariaDBMigrationCreate
	}
	parts = append(parts, "PRIMARY KEY ("+QuoteIdentifier(key.Columns[0])+")")
	qualified := QuoteIdentifier(b.Target.Schema) + "." + QuoteIdentifier(b.Target.Table)
	return mariaDBDDLPrefix + "CREATE TABLE " + qualified + " (" + strings.Join(parts, ", ") + ") ENGINE=InnoDB;", nil
}

func (s *Session) prepareMariaDBMigrationCreate(ctx context.Context, b tableedit.Baseline, d tableedit.Draft) (tableedit.Prepared, error) {
	sql, err := mariaDBMigrationCreateSQL(b, d)
	if err != nil {
		return tableedit.Prepared{}, err
	}
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		return s.readMariaDBExplicitCreateEngine("InnoDB")
	})
	if response.Type != "query.result" {
		return tableedit.Prepared{}, errors.New("The native InnoDB engine must be available and permitted without substitution.")
	}
	return tableedit.Prepared{
		SQL: []string{sql},
		Risks: []string{mariaDBDDLRisk,
			"MariaDB acknowledges CREATE without reporting the physical identity of the created table. Reconcile separately reads the current name, which another session can replace or remove in the meantime.",
			"The new empty table is subject to native grants on its name. An occupied name rejects CREATE without replacing the existing object."},
		Conditions: []tableedit.Condition{{MariaDBMigrationCreate: true, Operation: tableedit.Operation{Kind: "create", Key: &d.Keys[0]}, Columns: d.Columns}},
	}, nil
}

func (s *Session) applyMariaDBMigrationCreate(ctx context.Context, b tableedit.Baseline, p tableedit.Plan) tableedit.Execution {
	ctx, cancel := context.WithTimeout(ctx, ExecuteTimeout)
	defer cancel()
	c := p.Conditions[0]
	if c.Operation.Kind != "create" || c.Operation.Key == nil || len(p.References) != 0 || p.DroppedTarget || p.ResultTarget != nil {
		return tableedit.Execution{State: "notStarted", Message: errMariaDBMigrationCreate.Message}
	}
	expected, err := mariaDBMigrationCreateSQL(b, tableedit.Draft{Columns: c.Columns, Keys: []tableedit.KeyEdit{*c.Operation.Key}})
	if err != nil || p.SQL[0] != expected {
		return tableedit.Execution{State: "notStarted", Message: errMariaDBMigrationCreate.Message}
	}

	var dispatched, applied, warnings bool
	response := s.executeWith(ctx, protocol.Command{Type: "structure.apply"}, func(_ *collector, _ *wire.Result) error {
		if s.TransactionStatus() != "idle" {
			return errMariaDBMigrationCreate
		}
		if err := s.readMariaDBExplicitCreateEngine("InnoDB"); err != nil {
			return err
		}
		fresh, err := s.readMariaDBStructure(b.Target, s.readStructureFacts)
		if err != nil || fresh.Fingerprint != b.Fingerprint {
			return &adapter.ConnectionError{Category: "conflict", Message: tableedit.ErrStale.Error()}
		}
		run := func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			dispatched = true
			result, err := s.work.client.Execute(p.SQL[0])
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
		applied = err == nil && dispatched
		return err
	})
	switch {
	case applied && warnings:
		return tableedit.Execution{State: "applied", Message: "MariaDB acknowledged CREATE with native warnings. Reconcile separately to observe current metadata."}
	case applied:
		return tableedit.Execution{State: "applied"}
	case !dispatched:
		return tableedit.Execution{State: "notStarted", Message: "The reviewed name is occupied or absence and engine eligibility could not be established. No CREATE was sent."}
	case response.OutcomeUnknown || !response.Connected || response.SQLState == "":
		s.Close()
		return tableedit.Execution{State: "unknown", Message: "MariaDB did not confirm whether CREATE took effect. Keep this receipt and do not retry."}
	default:
		return tableedit.Execution{State: "failed", Message: "MariaDB rejected CREATE (SQLSTATE " + response.SQLState + ")."}
	}
}
