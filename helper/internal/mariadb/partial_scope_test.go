package mariadb

import (
	"context"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
	"strings"
	"testing"
)

func mariaDBPartialStructureBaseline(t *testing.T) tableedit.Baseline {
	t.Helper()
	facts := newMariaDBStructureFacts("utf8mb4", "utf8mb4_bin")
	facts.Table.Ref = sc.Ref{Kind: "table", Schema: "s", Name: "t"}
	c := definitionNativeColumn("n", "int")
	c.Ref = sc.Ref{Kind: "column", Schema: "s", Table: "t", Name: "n"}
	facts.Table.Columns = sc.Complete([]sc.Column{c})
	b := tableedit.Baseline{Engine: "mariadb", Target: tableedit.Target{Schema: "s", Table: "t"}, Fingerprint: strings.Repeat("a", 64), Facts: facts, Columns: []tableedit.ObservedColumn{}, Keys: []tableedit.Key{}, Indexes: []tableedit.Index{}, Limitations: []string{}, NativeDefinition: "CREATE TABLE `t` (`n` int DEFAULT NULL) ENGINE=InnoDB"}
	tableedit.Summarize(&b)
	if !tableedit.ValidBaseline(b) {
		t.Fatal("invalid partial-scope fixture")
	}
	return b
}

func TestMariaDBPartialStructureRefusesDeferredOperationsBeforeSQL(t *testing.T) {
	b := mariaDBPartialStructureBaseline(t)
	var cold Session
	for _, d := range []tableedit.Draft{{AuthoringVersion: 4, AllowDestructive: true, DropTable: true}, {AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "n", Type: &tableedit.DataType{Kind: "varchar", Length: 20}}}}, {AuthoringVersion: 5, AllowDestructive: true, Reconstruct: true}, {AuthoringVersion: 2, Columns: []tableedit.Column{{Name: "g", Type: tableedit.DataType{Kind: "integer"}, Nullable: true, Default: tableedit.Default{Kind: "none"}, Generated: &tableedit.Generation{Storage: "stored", Expression: "1"}}}}, {AuthoringVersion: 2, Columns: []tableedit.Column{{Name: "a", Type: tableedit.DataType{Kind: "bigint"}, Nullable: false, Default: tableedit.Default{Kind: "none"}, Identity: &tableedit.Identity{Kind: "autoIncrement"}}}}, {AuthoringVersion: 2, Changes: []tableedit.ColumnChange{{Name: "n", Generated: &tableedit.Generation{Storage: "stored", Expression: "1"}}}}, {AuthoringVersion: 2, Changes: []tableedit.ColumnChange{{Name: "n", Identity: &tableedit.Identity{Kind: "autoIncrement"}}}}} {
		p, e := cold.StructurePrepare(context.Background(), b, d)
		if e == nil || len(p.SQL) > 0 {
			t.Fatal("deferred authoring intent reached native work")
		}
	}
	p, e := cold.StructurePrepareMigration(context.Background(), b, tableedit.Draft{}, nil)
	if e != errMariaDBMigrationScope || len(p.SQL) > 0 {
		t.Fatal("out-of-scope migration reached native work")
	}
}

func TestMariaDBVirtualColumnPreviewRequiresNativeGenerationShape(t *testing.T) {
	b := mariaDBPartialStructureBaseline(t)
	var cold Session
	column := tableedit.Column{Name: "g", Type: tableedit.DataType{Kind: "integer"}, Nullable: true, Default: tableedit.Default{Kind: "none"}, Generated: &tableedit.Generation{Storage: "virtual", Expression: "`n` * 2"}}
	draft := tableedit.Draft{AuthoringVersion: 2, Columns: []tableedit.Column{column}}
	preview, err := cold.StructurePrepare(context.Background(), b, draft)
	if err != nil || len(preview.SQL) != 1 || len(preview.Conditions) != 1 || !strings.Contains(strings.Join(preview.Risks, "\n"), "ALGORITHM=NOCOPY") {
		t.Fatalf("virtual column did not produce a reviewed native unit: %v", err)
	}
	if want := mariaDBDDLPrefix + "ALTER TABLE `s`.`t` ADD COLUMN `g` INT GENERATED ALWAYS AS (`n` * 2) VIRTUAL, ALGORITHM=NOCOPY;"; preview.SQL[0] != want || preview.Conditions[0].Operation.Column.Generated.Expression != column.Generated.Expression {
		t.Fatal("preview did not bind exact virtual generation and the no-rebuild algorithm")
	}
	draft.Columns[0].Nullable = false
	if plan, err := cold.StructurePrepare(context.Background(), b, draft); err == nil || len(plan.SQL) != 0 {
		t.Fatal("NOT NULL virtual column reached native SQL")
	}
	draft.Columns[0].Nullable = true
	draft.Columns[0].Generated.Expression = "1) /*M! add column injected int */ AS (1"
	if plan, err := cold.StructurePrepare(context.Background(), b, draft); err == nil || len(plan.SQL) != 0 {
		t.Fatal("unbounded virtual generation expression reached native SQL")
	}
}

func TestMariaDBGeneratedPrimaryKeyRefusesBeforeCreate(t *testing.T) {
	b := mariaDBPartialStructureBaseline(t)
	b.Target.Create = true
	b.Columns = []tableedit.ObservedColumn{}
	b.Facts.Table.Columns = sc.Complete[sc.Column](nil)
	b.NativeDefinition = ""
	draft := tableedit.Draft{AuthoringVersion: 2, Columns: []tableedit.Column{
		{Name: "n", Type: tableedit.DataType{Kind: "integer"}, Default: tableedit.Default{Kind: "none"}},
		{Name: "computed", Type: tableedit.DataType{Kind: "integer"}, Nullable: true, Default: tableedit.Default{Kind: "none"}, Generated: &tableedit.Generation{Storage: "stored", Expression: "`n` * 2"}},
	}, Keys: []tableedit.KeyEdit{{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: []string{"computed"}}}}
	var cold Session
	prepared, err := cold.StructurePrepare(context.Background(), b, draft)
	if err == nil || !strings.Contains(err.Error(), "generated column") || len(prepared.SQL) != 0 {
		t.Fatal("primary key on a generated column did not stop CREATE preparation")
	}
}

func TestMariaDBAutoIncrementPreviewCreatesItsExplicitKeyAtomically(t *testing.T) {
	b := mariaDBPartialStructureBaseline(t)
	b.Target.Create = true
	b.Columns = []tableedit.ObservedColumn{}
	b.Facts.Table.Columns = sc.Complete[sc.Column](nil)
	b.NativeDefinition = ""
	column := tableedit.Column{Name: "id", Type: tableedit.DataType{Kind: "bigint"}, Default: tableedit.Default{Kind: "none"}, Identity: &tableedit.Identity{Kind: "autoIncrement"}}
	pk := tableedit.KeyEdit{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: []string{"id"}}
	draft := tableedit.Draft{AuthoringVersion: 2, Columns: []tableedit.Column{column}, Keys: []tableedit.KeyEdit{pk}}
	var cold Session
	p, err := cold.StructurePrepare(context.Background(), b, draft)
	if err != nil || len(p.SQL) != 1 || len(p.Conditions) != 1 || p.Conditions[0].Operation.Key == nil {
		t.Fatalf("expected one CREATE TABLE unit with an identity and primary key: %v", err)
	}
	if p.SQL[0] != mariaDBDDLPrefix+"CREATE TABLE `s`.`t` (`id` BIGINT NOT NULL AUTO_INCREMENT, PRIMARY KEY (`id`)) ENGINE=InnoDB;" {
		t.Fatal("identity and its explicit supporting key were separated")
	}
	for _, keys := range [][]tableedit.KeyEdit{nil, {{Action: "add", Kind: "unique", Name: "other", Columns: []string{"id"}}}, {{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: []string{"id", "other"}}}} {
		draft.Keys = keys
		if p, err = cold.StructurePrepare(context.Background(), b, draft); err == nil || len(p.SQL) != 0 {
			t.Fatal("unsupported key shape reached native DDL")
		}
	}
}
