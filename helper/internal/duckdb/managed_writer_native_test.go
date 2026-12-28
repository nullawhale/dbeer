//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBManagedWriterWaitsByFileAndReleasesAfterUnknown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	open := func(settings protocol.Connection) *Session {
		t.Helper()
		physical, err := Open(ctx, settings)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(physical.Close)
		return physical.(*Session)
	}
	fixture := func() (*Session, protocol.Connection) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "managed writer.duckdb")
		if err := Create(ctx, path); err != nil {
			t.Fatal(err)
		}
		settings := connection(path)
		settings.DuckDB.ReviewedWrites = true
		settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
		owner := open(settings)
		managedFixtureSQL(t, owner.conn, `CREATE TABLE "n""rows" (n BIGINT, id BIGINT PRIMARY KEY);
			INSERT INTO "n""rows" VALUES (10,1), (20,2);`)
		return owner, settings
	}
	writer, settings := fixture()
	peer := open(settings)
	other, _ := fixture()
	preview := func(owner *Session, key, before, after string) protocol.Command {
		t.Helper()
		request := managedFixtureRequest(t, owner, managedFixtureUpdate(key, duckDBText(before), duckDBText(after)))
		if result := callReviewedChanges(t, owner, "preview", request); result.Type != "query.result" {
			t.Fatalf("reviewed changes could not be previewed: %s %s", result.Type, result.Category)
		}
		return protocol.Command{Type: "changes.apply", Changes: request}
	}
	firstApply := preview(writer, "1", "10", "11")
	peerApply := preview(peer, "2", "20", "21")
	otherApply := preview(other, "1", "10", "12")

	active, resume, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	first := make(chan protocol.Response, 1)
	unblock := sync.OnceFunc(func() { close(resume) })
	defer func() {
		unblock()
		<-finished
	}()
	go func() {
		defer close(finished)
		first <- writer.reviewedChanges(ctx, firstApply, func(command reviewedTxCommand) bool {
			if command == reviewedApplyCommand {
				close(active)
				select {
				case <-resume:
				case <-ctx.Done():
				}
			}
			return command == reviewedCommitCommand
		})
	}()
	select {
	case <-active:
	case <-ctx.Done():
		t.Fatal("the first reviewed mutation did not reach its native pre-COMMIT boundary")
	}

	waitCtx, stopWait := context.WithTimeout(ctx, 250*time.Millisecond)
	defer stopWait()
	if result := peer.ReviewedChanges(waitCtx, peerApply); result.Category != "timeout" || !result.SQLNotExecuted {
		t.Fatalf("a same-file peer did not time out before dispatch: %s %s", result.Type, result.Category)
	}
	expectManagedValue(t, peer, 2, duckDBText("20").Value)

	otherCtx, stopOther := context.WithTimeout(ctx, 2*time.Second)
	defer stopOther()
	if result := other.ReviewedChanges(otherCtx, otherApply); result.Type != "query.result" {
		t.Fatalf("an independent file waited for the original writer: %s %s", result.Type, result.Category)
	}
	expectManagedValue(t, other, 1, duckDBText("12").Value)

	unblock()
	select {
	case result := <-first:
		if !result.OutcomeUnknown || writer.conn.Ptr != nil {
			t.Fatal("the lost COMMIT acknowledgement did not retire the original writer")
		}
	case <-ctx.Done():
		t.Fatal("the first reviewed mutation did not settle")
	}

	peerApply = preview(peer, "2", "20", "21")
	if result := peer.ReviewedChanges(ctx, peerApply); result.Type != "query.result" {
		t.Fatalf("a retired writer did not release the managed instance: %s %s", result.Type, result.Category)
	}
	expectManagedValue(t, peer, 1, duckDBText("11").Value)
	expectManagedValue(t, peer, 2, duckDBText("21").Value)
}
