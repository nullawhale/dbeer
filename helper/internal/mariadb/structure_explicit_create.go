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

func mariaDBExplicitCreateSuffix(engine string) string {
	if engine == "InnoDB" {
		return "ENGINE=InnoDB ROW_FORMAT=DYNAMIC"
	}
	if engine == "MyISAM" {
		return "ENGINE=MyISAM ROW_FORMAT=FIXED"
	}
	return "ENGINE=Aria PAGE_CHECKSUM=1 ROW_FORMAT=PAGE TRANSACTIONAL=1"
}

func (s *Session) readMariaDBExplicitCreateEngine(engine string) error {
	failed := &adapter.ConnectionError{Category: "validation", Message: "The requested MariaDB storage engine must be active and permitted without substitution."}
	available, err := s.work.client.Execute("SELECT SUPPORT,TRANSACTIONS,@@SESSION.enforce_storage_engine FROM information_schema.ENGINES WHERE BINARY ENGINE=BINARY ? LIMIT 2", engine)
	if err != nil {
		return err
	}
	defer available.Close()
	if available.RowNumber() != 1 || available.ColumnNumber() != 3 {
		return failed
	}
	support, e1 := available.GetString(0, 0)
	transactions, e2 := available.GetString(0, 1)
	enforcedNull, e3 := available.IsNull(0, 2)
	wantTransactions := "NO"
	if engine == "InnoDB" {
		wantTransactions = "YES"
	}
	if e1 != nil || e2 != nil || e3 != nil || support != "YES" && support != "DEFAULT" || transactions != wantTransactions {
		return failed
	}
	if !enforcedNull {
		enforced, err := available.GetString(0, 2)
		if err != nil || !strings.EqualFold(enforced, engine) {
			return failed
		}
	}
	return nil
}

func (s *Session) prepareMariaDBExplicitCreate(ctx context.Context, b tableedit.Baseline, d tableedit.Draft) (tableedit.Prepared, error) {
	if !b.Target.Create || !d.MariaDBExplicitCreate() || !mariaDBStructureModeHas(b, "NO_ENGINE_SUBSTITUTION") {
		return tableedit.Prepared{}, errors.New("Choose a verified absent table and plain INT/BIGINT columns in a session with NO_ENGINE_SUBSTITUTION already active.")
	}
	statements, risks, err := s.StructureRender(b, d)
	if err != nil {
		return tableedit.Prepared{}, err
	}
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		return s.readMariaDBExplicitCreateEngine(d.MariaDBCreateEngine)
	})
	if response.Type != "query.result" {
		return tableedit.Prepared{}, errors.New("The requested MariaDB storage engine must be active and permitted without substitution.")
	}
	consequence := "MyISAM uses table-level locking. Its writes do not participate in SQL rollback."
	if d.MariaDBCreateEngine == "Aria" {
		consequence = "Aria PAGE format with TRANSACTIONAL=1 protects against certain crashes. Its writes do not participate in SQL rollback."
	}
	return tableedit.Prepared{SQL: statements, Risks: risks,
		Conditions:   []tableedit.Condition{{Operation: tableedit.Operation{Kind: "create"}, Columns: d.Columns, MariaDBCreateEngine: d.MariaDBCreateEngine}},
		Consequences: []tableedit.Consequence{{Kind: "storageEngine", Object: d.MariaDBCreateEngine, Message: consequence}}}, nil
}

func mariaDBExplicitCreatePreserved(before, after tableedit.Baseline, c tableedit.Condition) bool {
	if !before.Target.Create || after.Target != tableedit.StepTarget(before.Target, c) ||
		before.Facts == nil || before.Facts.Table.Charset.Value == nil || before.Facts.Table.Collation.Value == nil {
		return false
	}
	return mariaDBPlainStorageDefinition(after, c.MariaDBCreateEngine, c.Columns, *before.Facts.Table.Charset.Value, before.Facts.Table.Collation.Value.Name)
}

func mariaDBPlainStorageDefinition(after tableedit.Baseline, engine string, columns []tableedit.Column, charset, collation string) bool {
	if (engine == "InnoDB" && after.Advanced != nil || engine != "InnoDB" && !after.ObservedExplicitMariaDBCreate(engine)) ||
		after.Facts == nil || after.Facts.Table.Storage.Value == nil || *after.Facts.Table.Storage.Value != engine ||
		!after.Facts.Table.Columns.Complete || !after.Facts.Table.Indexes.Complete || !after.Facts.Table.Constraints.Complete ||
		len(after.Facts.Table.Constraints.Items) != 0 || len(after.Columns) != len(columns) {
		return false
	}
	mode := mariaDBStructureMode(after)
	native, ok := mariaDBNativeStructure(after.NativeDefinition, mode, after.Target.Table)
	if !ok || len(native.objects) != 0 || len(native.columns) != len(columns) {
		return false
	}
	for i, column := range columns {
		if column.Name != after.Columns[i].Name {
			return false
		}
		typ := "INT(11)"
		if column.Type.Kind == "bigint" {
			typ = "BIGINT(20)"
		}
		nullability := " NOT NULL"
		if column.Nullable {
			nullability = " DEFAULT NULL"
		}
		want, ok := mariaIndexMetadataTokens(QuoteIdentifier(column.Name)+" "+typ+nullability, mode, 0)
		if !ok || !slices.Equal(native.columns[column.Name].tokens, mariaDBNativeTokens(want)) {
			return false
		}
	}
	engineOption, opts, _ := strings.Cut(mariaDBExplicitCreateSuffix(engine), " ")
	want, ok := mariaIndexMetadataTokens(engineOption+" DEFAULT CHARSET="+charset+" COLLATE="+collation+" "+opts, mode, 0)
	return ok && slices.Equal(native.suffix, mariaDBNativeTokens(want))
}
