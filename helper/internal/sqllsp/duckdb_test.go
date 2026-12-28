package sqllsp

import (
	"encoding/json"
	"testing"

	"dbeer/helper/internal/sqlcomplete"
)

func TestDuckDBMetadataRejectedRefreshClearsPriorContext(t *testing.T) {
	s := server{initialized: true, contexts: map[string]configuration{}}
	const uri = "dbeer-sql:///duck.sql"
	update := func(entries []catalogEntry) {
		t.Helper()
		params, err := json.Marshal(configurationMessage(uri, "duckdb", entries)["params"])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.handle(rpcMessage{Method: "workspace/didChangeConfiguration", Params: params}); err != nil {
			t.Fatal(err)
		}
	}
	valid := catalogEntry{Schema: "main", Name: "local", Kind: "table", Columns: []string{"id"},
		ColumnTypeEntries: []sqlcomplete.ColumnTypeEntry{{Name: "id", NativeType: "INTEGER"}}}
	for _, invalid := range []catalogEntry{
		{Schema: "main", Name: "local", Kind: "table", Columns: []string{"id"}},
		{Schema: "main", Name: "local", Kind: "view", Columns: valid.Columns, ColumnTypeEntries: valid.ColumnTypeEntries},
		{Schema: "main", Name: "local", Kind: "table", Columns: make([]string, 1001), ColumnTypeEntries: make([]sqlcomplete.ColumnTypeEntry, 1001)},
	} {
		update([]catalogEntry{valid})
		if len(s.contexts[uri].Catalog) != 1 {
			t.Fatal("complete DuckDB table refused")
		}
		update([]catalogEntry{invalid})
		if _, ok := s.contexts[uri]; ok {
			t.Fatal("stale completion context survived rejected refresh")
		}
	}
}
