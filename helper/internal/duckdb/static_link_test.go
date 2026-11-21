//go:build darwin && arm64 && cgo && duckdb_use_static_lib

package duckdb

import (
	"database/sql"
	"slices"
	"testing"
)

func TestBundledDuckDBStaticExtensions(t *testing.T) {
	db, err := sql.Open("duckdb", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var version string
	if err := db.QueryRow("SELECT version()").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != "v2.0.0" {
		t.Fatalf("bundled DuckDB version = %q, want v2.0.0", version)
	}

	rows, err := db.Query(`SELECT extension_name FROM duckdb_extensions()
		WHERE install_mode = 'STATICALLY_LINKED' ORDER BY extension_name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	var extensions []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		extensions = append(extensions, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"autocomplete", "core_functions", "icu", "json", "parquet"}
	if !slices.Equal(extensions, want) {
		t.Fatalf("bundled DuckDB extensions = %v, want %v", extensions, want)
	}
}
