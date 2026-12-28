//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/schemabundle"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/schemaimport"
	"dbeer/helper/internal/schemajob"
)

func TestDuckDBSchemaHistoricalTargetIsReadOnlyAndRevalidated(t *testing.T) {
	file := schemaFixture(t, `CREATE TABLE items(id INTEGER PRIMARY KEY, label VARCHAR)`, `CREATE VIEW ids AS SELECT id FROM items`)
	source := readSchemaObjects(t, file)
	before := snapshotBytes(t, file)
	var changed string
	export := func(edit bool) schemabundle.Source {
		dir := t.TempDir()
		bundle, err := schemabundle.Build(t.Context(), dir, source, []string{"main"}, RenderSchemaDefinition)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = bundle.Close() })
		if edit {
			for _, object := range bundle.Manifest.Objects {
				if object.Ref.Kind != "table" {
					continue
				}
				changed = filepath.Join(dir, object.File.Path)
				data, err := os.ReadFile(changed)
				if err != nil {
					t.Fatal(err)
				}
				edited := bytes.Replace(data, []byte(`"label" VARCHAR`), []byte(`"label" VARCHAR DEFAULT 'item'`), 1)
				if err := os.WriteFile(changed, edited, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		imported, err := schemaimport.Read(t.Context(), schemabundle.Source{Path: dir, AllowSQLChanges: edit}, t.TempDir(), RenderSchemaDefinition)
		if err != nil || !imported.Summary.Complete || (imported.Summary.ModifiedSQL > 0) != edit {
			t.Fatal("missing source", err)
		}
		return imported.Summary.Source
	}
	left, right := export(false), export(true)
	var opens atomic.Int32
	manager, err := schemajob.New(func(ctx context.Context, settings protocol.Connection) (adapter.Session, error) {
		opens.Add(1)
		return Open(ctx, settings)
	}, schemajob.Options{Root: t.TempDir(), RenderDefinition: RenderSchemaDefinition, RenderPlan: RenderSynchronizationSchema})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	settings := connection(file)
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development", ReadOnly: true}
	for _, step := range []string{"offline", "live", "stale"} {
		side := &protocol.SchemaSide{Bundle: &left}
		if step == "live" {
			side = &protocol.SchemaSide{Connection: settings}
		}
		if step == "stale" {
			if err := os.WriteFile(changed, []byte("DROP TABLE items;"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		start := &protocol.SchemaComparisonRequest{Source: side, Target: &protocol.SchemaSide{Bundle: &right}, DuckDBObjects: true,
			Mappings: &sc.Mappings{Schemas: []sc.NamePair{{Source: "main", Target: "main"}}, Tables: []sc.TablePair{}, Types: []sc.ObjectPair{}}}
		r := manager.Handle(protocol.Command{Type: "schema.start", SchemaComparison: start}).SchemaComparison
		if r == nil {
			t.Fatal("historical comparison did not start", step)
		}
		id := r.JobID
		request := func(action string) protocol.Response {
			return manager.Handle(protocol.Command{Type: "schema." + action, SchemaComparison: &protocol.SchemaComparisonRequest{JobID: id}})
		}
		deadline := time.Now().Add(20 * time.Second)
		for r != nil && (r.State == "pending" || r.State == "running") && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
			r = request("status").SchemaComparison
		}
		if r == nil {
			t.Fatal("missing report status", step)
		}
		if step == "stale" {
			if r.State != "failed" || r.Summary != nil || request("export").Type != "error" {
				t.Fatal("changed target yielded a report")
			}
		} else {
			s := r.Summary
			if r.State != "completed" || s == nil || !s.Complete || s.FullEquality || s.DifferenceCount == 0 ||
				s.Target.Origin == nil || s.Target.Origin.Kind != "editedBundle" || (s.Source.Origin != nil) != (step == "offline") {
				t.Fatal("incorrect historical result", step, r.Code)
			}
			if chunk := request("export").SchemaComparison; chunk == nil || chunk.Export == nil {
				t.Fatal("missing historical export", step)
			}
			if result := manager.Handle(protocol.Command{Type: "schema.plan", SchemaComparison: &protocol.SchemaComparisonRequest{JobID: id, ModelDigest: s.ModelDigest}}); result.Type != "error" {
				t.Fatal("planned against a historical target")
			}
		}
		request("close")
	}
	if opens.Load() != 1 || !bytes.Equal(before, snapshotBytes(t, file)) {
		t.Fatal("unexpected live session or database mutation")
	}
}
