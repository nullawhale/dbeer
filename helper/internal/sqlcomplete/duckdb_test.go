package sqlcomplete

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestDuckDBJoinScalarParityForConfirmedAndDeclared(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-search-predicates-v1.json")
	var fixture struct{ Samples []struct{ Type string } }
	if err != nil || json.Unmarshal(raw, &fixture) != nil || len(fixture.Samples) < 10 {
		t.Fatal("missing scalar type samples")
	}
	for _, origin := range []string{"declared", "logical"} {
		key := ForeignKey{Origin: origin, Name: "link", TargetSchema: "main", TargetTable: "dst",
			Columns: []ForeignKeyColumn{{Source: "a", Target: "b"}, {Source: "tag", Target: "label"}}}
		source := Relation{Schema: "main", Name: "src", Kind: "table", Columns: []string{"a", "tag"}, ForeignKeys: []ForeignKey{key},
			ColumnTypeEntries: []ColumnTypeEntry{{Name: "a"}, {Name: "tag", NativeType: "VARCHAR"}}}
		target := Relation{Schema: "main", Name: "dst", Kind: "table", Columns: []string{"b", "label"},
			ColumnTypeEntries: []ColumnTypeEntry{{Name: "b"}, {Name: "label", NativeType: "VARCHAR"}}}
		matching := func(left, right string) string {
			source.ColumnTypeEntries[0].NativeType, target.ColumnTypeEntries[0].NativeType = left, right
			ctx := Context{Engine: "duckdb", Catalog: []Relation{source, target}}
			for _, item := range suggestions(t, "SELECT * FROM src s JOIN dst d ON |", ctx) {
				if item.Kind == 15 {
					return item.InsertText
				}
			}
			return ""
		}
		for _, sample := range fixture.Samples {
			if matching(sample.Type, sample.Type) != `"s"."a" = "d"."b" AND "s"."tag" COLLATE "binary" = "d"."label" COLLATE "binary"` {
				t.Fatal("scalar key lost order or binary text identity", origin, sample.Type)
			}
		}
		for _, typ := range []string{"FLOAT", "JSON", "TIMESTAMP WITH TIME ZONE", "INTEGER[]", "DECIMAL(039,1)"} {
			if matching(typ, typ) != "" {
				t.Fatal("unproved native type", typ)
			}
		}
		if matching("TIMESTAMP", "TIMESTAMP_NS") != "" || matching("UHUGEINT", "HUGEINT") != "" {
			t.Fatal("implicitly coerced incompatible native keys")
		}
	}
}

func TestDuckDBJoinExactLocalAndDeclaredIdentity(t *testing.T) {
	key := ForeignKey{Origin: "logical", Name: "confirmed", TargetSchema: "main", TargetTable: "TargetRows",
		Columns: []ForeignKeyColumn{{Source: "ref", Target: "id"}, {Source: "a\"b", Target: "total"}}}
	source := Relation{Schema: "main", Name: "source", Kind: "table", Columns: []string{"ref", "a\"b"}, ForeignKeys: []ForeignKey{key},
		ColumnTypeEntries: []ColumnTypeEntry{{Name: "ref", NativeType: "BIGINT"}, {Name: "a\"b", NativeType: "DECIMAL(38,9)"}}}
	target := Relation{Schema: "main", Name: "TargetRows", Kind: "table", Columns: []string{"id", "total"},
		ColumnTypeEntries: []ColumnTypeEntry{{Name: "id", NativeType: "BIGINT"}, {Name: "total", NativeType: "DECIMAL(38,9)"}}}
	ctx := Context{Engine: "duckdb", Catalog: []Relation{source, target}}
	join := func(text string) string {
		t.Helper()
		for _, item := range suggestions(t, text, ctx) {
			if item.Kind == 15 {
				if !strings.Contains(item.Detail, "Local confirmed relationship") {
					t.Fatal("wrong origin")
				}
				return item.InsertText
			}
		}
		return ""
	}
	if got := join("SELECT * FROM source A JOIN tar|"); got != `"main"."TargetRows" AS "t" ON "A"."ref" = "t"."id" AND "A"."a""b" = "t"."total"` {
		t.Fatal("missing exact JOIN", got)
	}
	if got := join(`SELECT * FROM main."TARGETROWS" "R" JOIN main.source s ON |`); got != `"s"."ref" = "R"."id" AND "s"."a""b" = "R"."total"` {
		t.Fatal("missing reverse JOIN", got)
	}
	for _, text := range []string{
		"WITH source AS (SELECT 1) SELECT * FROM source s JOIN tar|",
		"SELECT * FROM other.main.source s JOIN tar|",
		"SELECT * FROM main.source s JOIN other.main.tar|",
		"SELECT * FROM main.source s JOIN main.source S JOIN tar|",
		"SELECT * FROM main.source s WHERE EXISTS (SELECT * FROM main.TargetRows t JOIN tar|)",
		"SELECT * FROM main.source AS x(r, p) JOIN tar|",
		"SELECT * FROM main.source s JOIN main.TargetRows S ON |",
		"SELECT * FROM main.source s CROSS JOIN tar|",
		"SELECT * FROM main.source s JOIN tar| ON true",
		"SELECT $$ FROM source s JOIN tar| $$",
	} {
		if got := join(text); got != "" {
			t.Fatal("unproved endpoint acquired JOIN", text)
		}
	}
	ctx.Catalog[1].ColumnTypeEntries[1].NativeType = "DECIMAL(38,8)"
	if join("SELECT * FROM source s JOIN tar|") != "" {
		t.Fatal("local predicate ignored a changed scale")
	}
	ctx.Catalog[1].ColumnTypeEntries[1].NativeType = "DECIMAL(38,9)"
	ctx.Catalog = append(ctx.Catalog, Relation{Schema: "other", Name: "source", Kind: "table"})
	if join("SELECT * FROM source s JOIN tar|") != "" {
		t.Fatal("ambiguous unqualified source acquired JOIN")
	}
	if join("SELECT * FROM main.source s JOIN tar|") == "" {
		t.Fatal("qualified source lost its JOIN")
	}
}
