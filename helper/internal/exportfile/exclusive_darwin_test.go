//go:build darwin

package exportfile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestAnchoredNewExportRetainsParentAndNeverReplaces(t *testing.T) {
	for _, scenario := range []string{"late-file", "retargeted-parent", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			parent := filepath.Join(dir, "reviewed")
			if err := os.Mkdir(parent, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(parent, "all.csv")
			stamp, err := CaptureDestination(path)
			if err != nil {
				t.Fatal(err)
			}
			writer, err := NewDuckDBRunToFile(protocol.ExportRequest{Path: path, Format: "csv", Destination: &stamp})
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Abort()
			if err := writer.Begin(0, []protocol.Column{{Name: "first"}}); err != nil {
				t.Fatal(err)
			}
			if err := writer.End(0, protocol.ResultSet{}); err != nil {
				t.Fatal(err)
			}
			original := parent
			if scenario == "retargeted-parent" {
				original = filepath.Join(dir, "renamed")
				if err := os.Rename(parent, original); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(parent, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "late-file" {
				if err := os.WriteFile(path, []byte("peer"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "cancelled" {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				if err := writer.CommitContext(ctx); !errors.Is(err, ErrCancelled) {
					t.Fatalf("cancelled publication: %v", err)
				}
			} else if err := writer.Commit(); !errors.Is(err, ErrIO) {
				t.Fatalf("stale publication: %v", err)
			}
			if scenario == "late-file" {
				data, err := os.ReadFile(path)
				if err != nil || string(data) != "peer" {
					t.Fatal("late peer file changed")
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("export appeared at a stale or cancelled target")
			}
			entries, err := os.ReadDir(original)
			if err != nil || len(entries) != 0 {
				t.Fatal("anchored cleanup left an output or staging file")
			}
		})
	}
}
