//go:build cgo && darwin && arm64

package duckdb

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

func TestRawReadFixedValuesRetainWireAcrossChunks(t *testing.T) {
	const fixtureSQL = `CREATE TABLE fixed_values AS SELECT i,
        [i,NULL]::BIGINT[2] AS fixed,
        {'z"q':[i, NULL]::BIGINT[2], 'a b': '8a1b2c3d-4e5f-6071-8293-a4b5c6d7e8f9'::UUID} AS ordered,
        CASE WHEN i%3=0 THEN union_value(cost := i)::UNION(cost BIGINT, note VARCHAR)
             WHEN i%3=1 THEN union_value(note := NULL::VARCHAR)::UNION(cost BIGINT, note VARCHAR)
             ELSE NULL::UNION(cost BIGINT, note VARCHAR) END AS tagged,
        CASE WHEN i%2=0 THEN '0a1b2c3d-4e5f-6071-8293-a4b5c6d7e8f9'::UUID
             ELSE 'ffffffff-ffff-ffff-ffff-ffffffffffff'::UUID END AS identifier,
        '-14 months 3 days -0.000001 seconds'::INTERVAL AS mixed_interval,
        ['0'::BIT, '0001010111'::BIT, NULL]::BIT[3] AS flags, '1010010101111000'::BIT AS bit_value
        FROM range(2051) AS source(i)`
	owner := openFixedFixture(t, fixedFixture(t, fixtureSQL))
	var columns []protocol.Column
	var rows [][]protocol.NativeValue
	receipt, err := runRawRead(t.Context(), owner, `SELECT fixed, ordered, tagged, identifier, mixed_interval, flags, bit_value FROM fixed_values ORDER BY i`, rawReadCallbacks{
		Begin: func(values []protocol.Column) error { columns = values; return nil },
		ReceiveChunk: func(chunk rawChunk) error {
			for index := range chunk.RowCount() {
				row, err := chunk.Row(index)
				if err != nil {
					return err
				}
				rows = append(rows, row)
			}
			return nil
		},
	})
	if err != nil || receipt.Terminal != rawTerminalEOF || receipt.Rows != 2051 {
		t.Fatalf("fixed read did not complete: %+v %v", receipt, err)
	}
	nativeTypes := make([]string, len(columns))
	for i, column := range columns {
		nativeTypes[i] = column.NativeType
	}
	if !slices.Equal(nativeTypes, []string{`BIGINT[2]`, `STRUCT("z""q" BIGINT[2], "a b" UUID)`, `UNION("cost" BIGINT, "note" VARCHAR)`,
		`UUID`, `INTERVAL`, `BIT[3]`, `BIT`}) {
		t.Fatalf("native type spelling changed: %#v", nativeTypes)
	}
	for _, index := range []int{0, 1, 2, 2047, 2048, 2050} {
		row := rows[index]
		if row[0].Kind != "tuple" || row[0].Items[0].Engine != "" || row[0].Items[0].NativeType != "" || row[0].Items[1].Kind != "null" ||
			row[1].Kind != "object" || *row[1].Entries[0].Key.Value != `z"q` || *row[1].Entries[1].Key.Value != "a b" ||
			row[1].Entries[1].Value.NativeType != "UUID" || *row[1].Entries[1].Value.Value != "8a1b2c3d-4e5f-6071-8293-a4b5c6d7e8f9" ||
			*row[4].Value != "-14 months 3 days -1 microseconds" || displayRawValue(row[5], false) != `["0", "0001010111", NULL]` ||
			*row[6].Value != "1010010101111000" {
			t.Fatalf("fixed value or its original metadata changed at row %d", index)
		}
		switch index % 3 {
		case 0:
			if row[2].Kind != "object" || *row[2].Entries[0].Key.Value != "cost" || row[2].Entries[0].Value.Kind != "integer" {
				t.Fatal("union lost selected integer member")
			}
		case 1:
			if row[2].Kind != "object" || *row[2].Entries[0].Key.Value != "note" || row[2].Entries[0].Value.Kind != "null" {
				t.Fatal("union lost its tag for a NULL selected value")
			}
		case 2:
			if row[2].Kind != "null" {
				t.Fatal("NULL union became a tagged value")
			}
		}
		wantUUID := "0a1b2c3d-4e5f-6071-8293-a4b5c6d7e8f9"
		if index%2 != 0 {
			wantUUID = "ffffffff-ffff-ffff-ffff-ffffffffffff"
		}
		if row[3].Kind != "native" || *row[3].Value != wantUUID {
			t.Fatal("native UUID lost its original sign-bit transform")
		}
	}
}

func TestRawReadFixedValuesBoundBeforeIteration(t *testing.T) {
	owner := openFixedFixture(t, fixedFixture(t, ""))
	for _, sql := range []string{`SELECT [range(5000)]::BIGINT[][1]`, `SELECT repeat('1',530000)::BIT`, `SELECT range(5000)::BIGINT[5000]`} {
		receipt, err := runRawRead(t.Context(), owner, sql, rawReadCallbacks{ReceiveChunk: func(chunk rawChunk) error {
			_, err := chunk.Row(0)
			return err
		}})
		if !errors.Is(err, errRawLimit) || receipt.Rows != 0 || receipt.Terminal != rawTerminalUnobserved || !proveRawReadOnly(owner) {
			t.Fatalf("fixed value limit did not fence the original read: %+v %v", receipt, err)
		}
	}
}

func TestRawReadEnumNeedsExplicitLengthBearingCast(t *testing.T) {
	path := fixedFixture(t, `CREATE TYPE exact_probe_enum AS ENUM (SELECT 'h' || chr(233) || chr(0) || chr(92) || 'x41');
	 CREATE TABLE probe_enum AS SELECT ('h' || chr(233) || chr(0) || chr(92) || 'x41')::exact_probe_enum AS label`)
	owner := openFixedFixture(t, path)
	var captured protocol.NativeValue
	callbacks := rawReadCallbacks{ReceiveChunk: func(chunk rawChunk) error {
		row, err := chunk.Row(0)
		if err == nil {
			captured = row[0]
		}
		return err
	}}
	r, err := runRawRead(t.Context(), owner, `SELECT label FROM probe_enum`, callbacks)
	if !errors.Is(err, errRawShape) || r.Dispatched || r.Rows != 0 {
		t.Fatal("ENUM storage reached an unsafe native value getter")
	}
	r, err = runRawRead(t.Context(), owner, `SELECT CAST(label AS VARCHAR) FROM probe_enum`, callbacks)
	if err != nil || r.Terminal != rawTerminalEOF || captured.Kind != "text" || captured.NativeType != "VARCHAR" ||
		captured.Value == nil || *captured.Value != "hé\x00\\x41" {
		t.Fatalf("explicit VARCHAR cast lost the native label bytes: %+v %v", r, err)
	}
}

func fixedFixture(t *testing.T, sql string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixed.duckdb")
	var database db.Database
	var message string
	if db.OpenExt(path, &database, db.Config{}, &message) != db.StateSuccess {
		t.Fatal("native fixture database unavailable")
	}
	defer db.Close(&database)
	if sql == "" {
		return path
	}
	var owner db.Connection
	if db.Connect(database, &owner) != db.StateSuccess {
		t.Fatal("native fixture writer unavailable")
	}
	defer db.Disconnect(&owner)
	var result db.Result
	defer db.DestroyResult(&result)
	if db.Query(owner, sql, &result) != db.StateSuccess {
		t.Fatalf("native fixture setup failed with category %d", db.ResultErrorType(&result))
	}
	return path
}

func openFixedFixture(t *testing.T, path string) db.Connection {
	t.Helper()
	var config db.Config
	if db.CreateConfig(&config) != db.StateSuccess {
		t.Fatal("native reader options unavailable")
	}
	defer db.DestroyConfig(&config)
	for _, setting := range [][2]string{{"access_mode", "READ_ONLY"}, {"max_temp_directory_size", "0B"},
		{"allow_unsigned_extensions", "false"}, {"allow_community_extensions", "false"}, {"autoinstall_known_extensions", "false"},
		{"autoload_known_extensions", "false"}, {"enable_external_access", "false"}, {"lock_configuration", "true"}} {
		if db.SetConfig(config, setting[0], setting[1]) != db.StateSuccess {
			t.Fatal("native reader option unavailable")
		}
	}
	var database db.Database
	var message string
	if db.OpenExt(path, &database, config, &message) != db.StateSuccess {
		t.Fatal("native reader file unavailable")
	}
	t.Cleanup(func() { db.Close(&database) })
	var owner db.Connection
	if db.Connect(database, &owner) != db.StateSuccess {
		t.Fatal("native reader unavailable")
	}
	t.Cleanup(func() { db.Disconnect(&owner) })
	if !proveRawReadOnly(owner) {
		t.Fatal("native reader did not verify its readonly policy")
	}
	return owner
}
