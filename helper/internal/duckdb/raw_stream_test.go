//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

func rawTestConnections(t *testing.T) (db.Connection, db.Connection) {
	t.Helper()
	path := createFixture(t, "raw")
	var writable db.Database
	var message string
	if db.OpenExt(path, &writable, db.Config{}, &message) != db.StateSuccess {
		t.Fatal("disposable native fixture could not reopen")
	}
	var setup db.Connection
	if db.Connect(writable, &setup) != db.StateSuccess {
		db.Close(&writable)
		t.Fatal("disposable native fixture could not connect")
	}
	var created db.Result
	status := db.Query(setup, `CREATE OR REPLACE MACRO main.current_setting(setting_key) AS 77`, &created)
	db.DestroyResult(&created)
	db.Disconnect(&setup)
	db.Close(&writable)
	if status != db.StateSuccess {
		t.Fatal("native macro-shadow fixture could not initialize")
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config db.Config
	if db.CreateConfig(&config) != db.StateSuccess {
		t.Fatal("native config unavailable")
	}
	defer db.DestroyConfig(&config)
	for _, option := range [][2]string{
		{"access_mode", "READ_ONLY"}, {"memory_limit", "64MB"}, {"threads", "2"}, {"max_temp_directory_size", "0B"},
		{"allow_unsigned_extensions", "false"}, {"allow_community_extensions", "false"},
		{"autoinstall_known_extensions", "false"}, {"autoload_known_extensions", "false"},
		{"enable_external_access", "false"}, {"lock_configuration", "true"},
	} {
		if db.SetConfig(config, option[0], option[1]) != db.StateSuccess {
			t.Fatalf("native setting not supported: %s", option[0])
		}
	}
	var database db.Database
	if db.OpenExt(path, &database, config, &message) != db.StateSuccess {
		t.Fatal("native read-only fixture could not reopen")
	}
	t.Cleanup(func() {
		db.Close(&database)
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Error("read-only probe changed fixture bytes")
		}
	})
	var first, second db.Connection
	for _, conn := range []*db.Connection{&first, &second} {
		if db.Connect(database, conn) != db.StateSuccess {
			t.Fatal("independent reader unavailable")
		}
		t.Cleanup(func() { db.Disconnect(conn) })
		var shadow db.Result
		state := db.Query(*conn, `SELECT current_setting('access_mode')`, &shadow)
		shadowed := state == db.StateSuccess && db.ValueInt64(&shadow, 0, 0) == 77
		db.DestroyResult(&shadow)
		if !shadowed || !proveRawReadOnly(*conn) {
			t.Fatal("effective proof did not distinguish the system function from a persisted macro")
		}
	}
	if first.Ptr == second.Ptr {
		t.Fatal("native handles are not independent")
	}
	return first, second
}

func TestRawReadExactWire(t *testing.T) {
	owner, _ := rawTestConnections(t)
	const exactJSON = `{ "key":90071992547409930001, "key":2 }`
	const sql = `SELECT '-9007199254740993.1200'::DECIMAL(38,4), '1234567890123456789012345678901234567890'::BIGNUM,
	 '-1234567890123456789012345678901234567890'::BIGNUM, '340282366920938463463374607431768211455'::UHUGEINT,
	 '-170141183460469231731687303715884105728'::HUGEINT, '` + exactJSON + `'::JSON,
	 map([3,1],['three',NULL]), [[9,NULL],[]], NULL, from_hex('00ff'), true,
	 '1.5'::FLOAT, '-2.25'::DOUBLE, '-128'::TINYINT, 255::UTINYINT FROM sample`
	var columns []protocol.Column
	var captured [][]protocol.NativeValue
	r, err := runRawRead(t.Context(), owner, sql, rawReadCallbacks{
		Begin: func(c []protocol.Column) error { columns = c; return nil },
		ReceiveChunk: func(chunk rawChunk) error {
			for i := range chunk.RowCount() {
				row, err := chunk.Row(i)
				if err != nil {
					return err
				}
				captured = append(captured, row)
			}
			return nil
		},
	})
	if err != nil || !r.Dispatched || r.Terminal != rawTerminalEOF || r.Rows != 1 || len(captured) != 1 || len(columns) != 15 {
		t.Fatalf("exact native stream was not observed: %+v, %v", r, err)
	}
	row := captured[0]
	for index, want := range map[int]string{0: "-9007199254740993.1200", 1: "1234567890123456789012345678901234567890", 2: "-1234567890123456789012345678901234567890",
		3: "340282366920938463463374607431768211455", 4: "-170141183460469231731687303715884105728", 5: exactJSON,
		9: "AP8=", 10: "true", 11: "3fc00000", 12: "c002000000000000", 13: "-128", 14: "255"} {
		if row[index].Value == nil || *row[index].Value != want || row[index].Engine != "duckdb" || row[index].NativeType != columns[index].NativeType {
			t.Fatalf("exact scalar or metadata lost at column %d", index)
		}
	}
	if row[5].Kind != "native" || row[5].NativeType != "JSON" || row[6].Kind != "map" || len(row[6].Entries) != 2 ||
		*row[6].Entries[0].Key.Value != "3" || *row[6].Entries[1].Key.Value != "1" || row[6].Entries[1].Value.Kind != "null" ||
		row[7].Kind != "list" || row[7].Items[0].Items[1].Kind != "null" || len(row[7].Items[1].Items) != 0 || row[8].Kind != "null" {
		t.Fatal("JSON, ordered MAP, nested LIST or SQL NULL lost its shape")
	}
	cells := make([]*string, len(columns))
	for i, value := range row {
		if value.Kind != "null" {
			text := displayRawValue(value, false)
			cells[i] = &text
		}
	}
	response := protocol.Response{Type: "query.result", RequestID: "fixture", Columns: columns, Rows: [][]*string{cells}, NativeValues: captured,
		RowCount: 1, DisplayedRowCount: 1, TransactionStatus: "idle", Connected: true}
	if encoded, err := json.Marshal(response); err != nil || !bytes.Contains(encoded, []byte(`"nativeType":"JSON"`)) {
		t.Fatalf("raw values could not cross existing result wire: %v", err)
	}
}

func TestRawReadTerminalFenceAndCredit(t *testing.T) {
	first, second := rawTestConnections(t)
	count := func(rawChunk) error { return nil }
	for _, sql := range []string{`SELECT 1; SELECT 2`, `DELETE FROM sample`, `SELECT $input`, `SELECT '24:00:00'::TIME`} {
		r, err := runRawRead(t.Context(), first, sql, rawReadCallbacks{ReceiveChunk: count})
		if err == nil || r.Dispatched || r.Terminal != rawTerminalUnobserved {
			t.Fatal("unsupported input reached native dispatch")
		}
	}
	r, err := runRawRead(t.Context(), first, `SELECT CAST(CASE WHEN i=2000000 THEN 'invalid' ELSE i::VARCHAR END AS BIGINT) FROM range(4000000) AS source(i)`, rawReadCallbacks{ReceiveChunk: count})
	if !errors.Is(err, errRawNative) || r.Terminal != rawTerminalError || r.Rows == 0 || r.ErrorType != db.ErrorTypeConversion {
		t.Fatalf("late native error became an EOF or empty prefix: %+v %v", r, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	var fetches int
	r, err = runRawRead(ctx, first, `SELECT range FROM range(1000000000)`, rawReadCallbacks{
		BeforeFetch: func(context.Context) error {
			if fetches == 1 {
				if !proveRawReadOnly(second) {
					t.Error("second native owner blocked during original stream")
				}
				db.Interrupt(first)
			}
			fetches++
			return nil
		}, ReceiveChunk: count,
	})
	if !errors.Is(err, errRawInterrupted) || r.Terminal != rawTerminalInterrupted || r.ErrorType != db.ErrorTypeInterrupt || r.Rows == 0 || !proveRawReadOnly(first) {
		t.Fatalf("native interrupt or owner reuse lost: %+v %v", r, err)
	}
	local := errors.New("credit ended")
	fetches = 0
	r, err = runRawRead(t.Context(), first, `SELECT range FROM range(1000000000)`, rawReadCallbacks{
		BeforeFetch: func(context.Context) error {
			fetches++
			if fetches > 1 {
				return local
			}
			return nil
		}, ReceiveChunk: count,
	})
	if !errors.Is(err, local) || r.Terminal != rawTerminalUnobserved || r.Rows != 2048 || !proveRawReadOnly(first) {
		t.Fatalf("local stop fabricated native terminal or lost original owner: %+v %v", r, err)
	}
}

func TestRawReadValueBoundsBeforeDecoding(t *testing.T) {
	owner, _ := rawTestConnections(t)
	for _, sql := range []string{`SELECT range(5000) FROM sample`, `SELECT map(range(2300),range(2300)) FROM sample`, `SELECT repeat('x',524289) FROM sample`} {
		r, err := runRawRead(t.Context(), owner, sql, rawReadCallbacks{ReceiveChunk: func(chunk rawChunk) error {
			return verifyRawDecodeStops(t, chunk)
		}})
		if !errors.Is(err, errRawLimit) || r.Terminal != rawTerminalUnobserved || r.Rows != 0 || !proveRawReadOnly(owner) {
			t.Fatalf("value guard failed or closed the read-only owner: %+v %v", r, err)
		}
	}
	integer := db.CreateLogicalType(db.TypeInteger)
	defer db.DestroyLogicalType(&integer)
	list := db.CreateListType(integer)
	defer db.DestroyLogicalType(&list)
	vector := db.CreateVector(list, 1)
	defer db.DestroyVector(&vector)
	span, err := rawAt[db.ListEntry](vector, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	*span = db.NewListEntry(math.MaxUint64, 1)
	if _, _, _, err := rawSpan(vector, 0, 1, rawMaxNodes, 1); !errors.Is(err, errRawShape) {
		t.Fatal("invalid native extent reached child storage")
	}
}

func verifyRawDecodeStops(t *testing.T, chunk rawChunk) error {
	t.Helper()
	var budget rawValueBudget
	_, err := decodeRawValue(db.DataChunkGetVector(chunk.chunk, 0), chunk.shapes[0], 0, chunk.rows, &budget)
	if budget.nodes != 1 || budget.bytes != 0 {
		t.Error("oversized native payload was copied or visited")
	}
	return err
}
