//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/catalogmetadata"
	"dbeer/helper/internal/protocol"
)

type stopCatalogReader struct {
	*Session
	cancel context.CancelFunc
}

type catalogKeyCounter struct{ rows int }

func (*catalogKeyCounter) Begin(int, []protocol.Column) error { return nil }
func (*catalogKeyCounter) End(int, protocol.ResultSet) error  { return nil }
func (counter *catalogKeyCounter) Row(int, []*string) error   { counter.rows++; return nil }

func TestDuckDBCatalogMetadataLimitNeverCutsACompositeKey(t *testing.T) {
	file := schemaFixture(t, `CREATE TABLE parent (a INTEGER, b INTEGER, PRIMARY KEY(a,b))`,
		`CREATE TABLE child (a INTEGER, b INTEGER, c INTEGER, d INTEGER,
			FOREIGN KEY(a,b) REFERENCES parent(a,b), FOREIGN KEY(c,d) REFERENCES parent(a,b))`)
	owner := open(t, file)
	defer owner.Close()
	selector := protocol.CatalogRequest{Kind: "foreignKeys", Schema: "main", Object: "child", ObjectKind: "table"}
	for limit := 1; limit <= 5; limit++ {
		counter := &catalogKeyCounter{}
		limited, err := owner.captureCatalogMetadata(t.Context(), selector, counter, limit)
		if err != nil || limited != (limit < 4) || counter.rows != min(4, limit-limit%2) {
			t.Fatal("foreign key group was split at capture boundary", limit, counter.rows, err)
		}
	}
}

func TestDuckDBCatalogMetadataViewsSearchAndIndexPagesKeepExactScope(t *testing.T) {
	file := schemaFixture(t, `CREATE TABLE "fact_%?" (a INTEGER, b VARCHAR)`,
		`CREATE VIEW "fact_%? view" AS SELECT b AS "é", a AS "é" FROM "fact_%?"`,
		`CREATE VIEW ignored AS SELECT 1`, `CREATE SCHEMA other`,
		`CREATE VIEW other."fact_%? view" AS SELECT 1`,
		`CREATE UNIQUE INDEX "a;" ON "fact_%?"(a)`, `CREATE INDEX "b""" ON "fact_%?"((system.main.lower(b)))`,
		`COMMENT ON INDEX "b""" IS 'NULL'`)
	before := snapshotBytes(t, file)
	s := open(t, file)
	defer s.Close()
	var store catalogmetadata.Store
	defer store.Close()
	selectors := []protocol.CatalogRequest{
		{Kind: "objects", Schema: "main", ObjectKind: "view"},
		{Kind: "columns", Schema: "main", Object: "fact_%? view", ObjectKind: "view"},
		{Kind: "columns", Schema: "main", Object: "fact_%? view"},
		{Kind: "indexes", Schema: "main", Object: "fact_%?", ObjectKind: "table"},
		{Kind: "search", Schema: "main", Search: "FACT_%?"},
		{Kind: "search", Search: "_%?"},
		{Kind: "search", Search: "%' OR 1=1 --"},
		{Kind: "columns", Schema: "main", Object: "fact_%? view", ObjectKind: "table"},
	}
	execute := func(kind string, r protocol.CatalogMetadataRequest) *protocol.CatalogMetadataReply {
		t.Helper()
		result, err := store.Execute(t.Context(), s, protocol.Command{Type: kind, CatalogMetadata: &r})
		if err != nil || result == nil || !result.Valid() {
			t.Fatal("invalid catalog page", err)
		}
		return result
	}
	batch := execute("catalog.batch", protocol.CatalogMetadataRequest{Selectors: selectors, PageSize: 1})
	if len(batch.Collections) != len(selectors) {
		t.Fatal("incomplete batch")
	}
	var ids []string
	for i, expected := range [][]string{{"fact_%? view", "ignored"}, {"é", "é"}, {"é", "é"}, {"a;", "b\""}, {"fact_%?", "fact_%? view"}, {"fact_%?", "fact_%? view", "fact_%? view"}, nil, nil} {
		first := batch.Collections[i]
		ids = append(ids, first.CaptureID)
		page := first
		for _, name := range expected {
			if page.CaptureID != first.CaptureID || page.ObservedAt != first.ObservedAt || page.State != "complete" || len(page.Rows) != 1 ||
				*page.Rows[0][0] != name {
				t.Fatal("unexpected ordered page", i, page.State)
			}
			if i == 3 && name == "b\"" && (page.Rows[0][4] == nil || *page.Rows[0][4] != "NULL") {
				t.Fatal("lost index comment")
			}
			if page.NextCursor != "" {
				page = execute("catalog.page", protocol.CatalogMetadataRequest{Selectors: []protocol.CatalogRequest{selectors[i]}, PageSize: 1, Cursor: page.NextCursor}).Collections[0]
			}
		}
		if page.NextCursor != "" || i == 6 && (page.State != "complete" || len(page.Rows) != 0) || i == 7 && page.State != "unavailable" {
			t.Fatal("wrong empty, unavailable or terminal state", i, page.State)
		}
	}
	if !execute("catalog.close", protocol.CatalogMetadataRequest{CaptureIDs: ids}).Closed || !bytes.Equal(before, snapshotBytes(t, file)) {
		t.Fatal("catalog capture changed the database or failed to retire")
	}
}

func (r stopCatalogReader) ReadCatalogMetadata(ctx context.Context, command protocol.Command, target adapter.ResultSink) (protocol.Response, string) {
	return r.Session.ReadCatalogMetadata(ctx, command, stopCatalogAfterFirstRow{ResultSink: target, cancel: r.cancel})
}

type stopCatalogAfterFirstRow struct {
	adapter.ResultSink
	cancel context.CancelFunc
}

func (s stopCatalogAfterFirstRow) Row(resultIndex int, values []*string) error {
	if err := s.ResultSink.Row(resultIndex, values); err != nil {
		return err
	}
	s.cancel()
	return context.Canceled
}

func TestDuckDBCatalogMetadataStopRetiresCaptureAndSettlesSnapshot(t *testing.T) {
	s := open(t, createCatalogFixture(t))
	defer s.Close()
	var store catalogmetadata.Store
	defer store.Close()
	command := protocol.Command{Type: "catalog.page", CatalogMetadata: &protocol.CatalogMetadataRequest{
		Selectors: []protocol.CatalogRequest{{Kind: "objects", Schema: fixtureCatalogSchema, ObjectKind: "table"}},
		PageSize:  1,
	}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reply, err := store.Execute(ctx, stopCatalogReader{Session: s, cancel: cancel}, command)
	if !errors.Is(err, context.Canceled) || reply != nil || !s.DuckDBCatalogMetadataFileCurrent() {
		t.Fatal("cancelled native snapshot leaked a capture or lost its settled owner")
	}
	reply, err = store.Execute(t.Context(), s, command)
	if err != nil || reply == nil || !reply.Valid() || len(reply.Collections) != 1 {
		t.Fatalf("fresh capture failed after native stop: %v", err)
	}
	page := reply.Collections[0]
	if page.State != "complete" || page.NextCursor == "" || len(page.Rows) != 1 || *page.Rows[0][0] != "child; --" {
		t.Fatal("native stop changed the next snapshot or admitted a hidden table")
	}
}

func TestDuckDBERDiscoveryKeepsCanonicalTargetOnOriginalReadOnlyOwner(t *testing.T) {
	owner := open(t, createCatalogFixture(t))
	defer owner.Close()
	var store catalogmetadata.Store
	defer store.Close()
	selector := protocol.CatalogRequest{Kind: "referencingTables", Schema: fixtureCatalogSchema, Object: "parent %?", ObjectKind: "table"}
	command := protocol.Command{Type: "catalog.batch", CatalogMetadata: &protocol.CatalogMetadataRequest{Selectors: []protocol.CatalogRequest{{Kind: "schemas"}, selector}, PageSize: 16}}
	reply, err := store.Execute(t.Context(), owner, command)
	if err != nil || reply == nil || !reply.Valid() || len(reply.Collections) != 2 {
		t.Fatal("missing ER capture", err)
	}
	schemas, refs := reply.Collections[0], reply.Collections[1]
	if schemas.State != "complete" || len(schemas.Rows) != 3 || refs.State != "complete" || len(refs.Rows) != 1 ||
		refs.Target == nil || refs.Target.Schema != fixtureCatalogSchema || refs.Target.Name != selector.Object ||
		len(refs.Rows[0]) != 3 || *refs.Rows[0][0] != "child; --" || *refs.Rows[0][1] != fixtureCatalogSchema || *refs.Rows[0][2] != "table" {
		t.Fatal("visible table or referencing-table identity changed", schemas.State, refs.State)
	}
	selector.Object = "missing"
	command.CatalogMetadata.Selectors = []protocol.CatalogRequest{selector}
	reply, err = store.Execute(t.Context(), owner, command)
	if err != nil || reply == nil || !reply.Valid() || reply.Collections[0].State != "unavailable" || reply.Collections[0].Target != nil {
		t.Fatal("a missing target was mistaken for a table without references")
	}
}
