//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

const rawEnumFixture = `CREATE TYPE exact_labels AS ENUM (
	SELECT * FROM (VALUES ('a' || chr(0) || 'b'), (''), ('a'), ('hé' || chr(0) || chr(92) || 'x41')) v
);
CREATE TYPE changed_labels AS ENUM (
	SELECT * FROM (VALUES ('a' || chr(0) || 'c'), (''), ('a'), ('hé' || chr(0) || chr(92) || 'x41')) v
);
CREATE TABLE items (id BIGINT PRIMARY KEY, label exact_labels);
INSERT INTO items VALUES (1, NULL), (2,''), (3, 'a'), (4, 'a' || chr(0) || 'b'), (5, 'hé' || chr(0) || chr(92) || 'x41');
CREATE MACRO bit_length(label) AS system.main.error('selected catalog macro must stay unused');
CREATE MACRO unnest(labels) AS TABLE SELECT system.main.error('selected table macro must stay unused');`

func TestDuckDBNativeEnumExecuteRetainsExactLabelsAndScope(t *testing.T) {
	ctx := t.Context()
	owner := open(t, fixedFixture(t, rawEnumFixture))
	execute := func(id, sql string, native bool) protocol.Response {
		c := protocol.Command{Type: "execute", RequestID: id, SessionID: "ordinary", QueryID: id, SQL: sql}
		if native {
			c.ResultValues = protocol.NativeResultValuesFormat
		}
		return owner.Execute(ctx, c)
	}
	const sql = "SELECT label FROM items ORDER BY id"
	reply := execute("original", sql, true)
	if reply.Type != "query.result" || reply.RequestID != "original" || reply.QueryID != "original" ||
		reply.SessionID != "ordinary" || len(reply.NativeValues) != 5 || len(reply.Columns) != 1 ||
		reply.Columns[0].NativeType != "ENUM" || !strings.HasPrefix(reply.Columns[0].TypeIdentity, "duckdb:enum:") {
		t.Fatalf("original typed SELECT did not settle with ENUM evidence: %s %s", reply.Type, reply.Message)
	}
	dictionary := reply.Columns[0].TypeIdentity
	for i, want := range []string{"", "", "a", "a\x00b", "hé\x00\\x41"} {
		cell := reply.NativeValues[i][0]
		if cell.Engine != "duckdb" || cell.NativeType != "ENUM" || cell.TypeIdentity != dictionary {
			t.Fatal("ordinal result lost original dictionary metadata")
		}
		if i == 0 {
			if cell.Kind != "null" || cell.Value != nil || reply.Rows[i][0] != nil {
				t.Fatal("SQL NULL became an empty enum label")
			}
		} else if cell.Kind != "native" || cell.Value == nil || *cell.Value != want || *reply.Rows[i][0] != want {
			t.Fatalf("enum label lost bytes at output row %d", i)
		}
	}
	changed := execute("changed", "SELECT ''::changed_labels AS label", true)
	if changed.Type != "query.result" || changed.Columns[0].TypeIdentity == dictionary ||
		*changed.NativeValues[0][0].Value != "" {
		t.Fatal("native dictionary fingerprint ignored a label suffix after NUL")
	}
	legacy := execute("legacy", sql, false)
	if legacy.Type != "error" || !legacy.SQLNotExecuted || !legacy.Connected {
		t.Fatal("untyped execution acquired native enum scope")
	}
	browse := owner.Catalog(ctx, protocol.Command{Type: "catalog", RequestID: "browse", SessionID: "ordinary", QueryID: "browse",
		ResultValues: protocol.NativeResultValuesFormat, Catalog: &protocol.CatalogRequest{
			Kind: "browse", Schema: "main", Object: "items", ObjectKind: "table",
		}})
	if browse.Type != "error" || !browse.SQLNotExecuted || !browse.Connected {
		t.Fatal("ordinary Browse acquired first-slice enum scope")
	}
	if follow := execute("after", "SELECT 42 AS alive", true); follow.Type != "query.result" ||
		follow.QueryID != "after" || *follow.NativeValues[0][0].Value != "42" {
		t.Fatal("original native owner could not run the following independent query")
	}
}

func TestRawReadEnumBoundsAndCancelBeforeUserDispatch(t *testing.T) {
	path := fixedFixture(t, rawEnumFixture+`
		CREATE TYPE too_many AS ENUM (SELECT 'label-' || i FROM system.main.range(129) t(i));
		CREATE TYPE too_long AS ENUM (SELECT system.main.repeat('x', 513));
		CREATE TYPE exact_bound AS ENUM (SELECT system.main.repeat('x', 512));
	`)
	owner := openFixedFixture(t, path)
	callbacks := rawReadCallbacks{nativeSQLTypes: true, ReceiveChunk: func(chunk rawChunk) error {
		_, err := chunk.Row(0)
		return err
	}}
	for _, sql := range []string{
		`SELECT NULL::too_many AS label`,
		`SELECT NULL::too_long AS label`,
		`SELECT label AS a, label AS b, label AS c, label AS d, label AS e FROM items`,
		`SELECT struct_pack(a := label, b := [label], c := label, d := label, e := label) FROM items`,
	} {
		r, err := runRawRead(t.Context(), owner, sql, callbacks)
		if !errors.Is(err, errRawLimit) || r.Dispatched || r.Terminal != rawTerminalUnobserved || r.Rows != 0 {
			t.Fatalf("dictionary limit did not protect original dispatch: %+v %v", r, err)
		}
	}
	r, err := runRawRead(t.Context(), owner, `SELECT NULL::exact_bound AS label`, callbacks)
	if err != nil || !r.Dispatched || r.Terminal != rawTerminalEOF || r.Rows != 1 {
		t.Fatalf("exact native dictionary byte boundary was refused: %+v %v", r, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	r, err = runRawBoundSelect(ctx, owner, `SELECT label FROM items`, callbacks, func(db.PreparedStatement) bool {
		cancel()
		return true
	})
	if !errors.Is(err, context.Canceled) || r.Dispatched || r.Rows != 0 || !proveRawReadOnly(owner) {
		t.Fatalf("cancellation during original preparation lost ownership: %+v %v", r, err)
	}
}

func TestDuckDBNativeNestedEnumsKeepExactDictionaries(t *testing.T) {
	owner := openFixedFixture(t, fixedFixture(t, rawEnumFixture))
	read := func(sql string, enabled bool) ([]protocol.Column, []protocol.NativeValue, error) {
		t.Helper()
		var columns []protocol.Column
		var row []protocol.NativeValue
		_, err := runRawRead(t.Context(), owner, sql, rawReadCallbacks{
			nativeSQLTypes: enabled,
			Begin:          func(value []protocol.Column) error { columns = value; return nil },
			ReceiveChunk: func(chunk rawChunk) error {
				var err error
				row, err = chunk.Row(0)
				return err
			},
		})
		return columns, row, err
	}
	const sql = `SELECT [label, NULL] AS labels, [label, label]::exact_labels[2] AS fixed,
		struct_pack(grade := label) AS object, map([label], ['v']) AS dictionary FROM items WHERE id = 4`
	columns, row, err := read(sql, true)
	if err != nil || len(columns) != 4 || len(row) != 4 || len(row[0].Items) != 2 || len(row[1].Items) != 2 ||
		len(row[2].Entries) != 1 || len(row[3].Entries) != 1 {
		t.Fatalf("nested enum query lost its native shape: %v", err)
	}
	for _, col := range columns {
		if !strings.HasPrefix(col.TypeIdentity, "duckdb:enum-tree:") {
			t.Fatal("nested enum container did not retain its dictionary identity")
		}
	}
	for _, value := range []protocol.NativeValue{row[0].Items[0], row[1].Items[0], row[2].Entries[0].Value, row[3].Entries[0].Key} {
		if value.Kind != "native" || value.NativeType != "ENUM" || value.Value == nil || *value.Value != "a\x00b" ||
			!strings.HasPrefix(value.TypeIdentity, "duckdb:enum:") {
			t.Fatal("nested enum lost its exact label or dictionary evidence")
		}
	}
	if null := row[0].Items[1]; null.Kind != "null" || null.Value != nil || null.TypeIdentity != row[0].Items[0].TypeIdentity {
		t.Fatal("nested enum NULL lost its type or became an empty label")
	}
	changed, _, err := read(`SELECT [''::changed_labels, NULL] AS labels`, true)
	if err != nil || len(changed) != 1 || changed[0].NativeType != columns[0].NativeType || changed[0].TypeIdentity == columns[0].TypeIdentity {
		t.Fatal("label differences after NUL did not change nested column identity", err)
	}
	if _, _, err := read(sql, false); !errors.Is(err, errRawShape) {
		t.Fatal("ordinary untyped decoding acquired nested ENUM scope", err)
	}
}
