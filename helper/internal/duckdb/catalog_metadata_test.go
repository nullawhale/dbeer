//go:build cgo && darwin && arm64

package duckdb

import (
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
