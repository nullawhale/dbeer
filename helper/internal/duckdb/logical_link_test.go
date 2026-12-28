//go:build cgo && darwin && arm64

package duckdb

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/session"
)

func TestDuckDBLogicalLinkRequiresCurrentCatalogInstance(t *testing.T) {
	path := createFixture(t, "target")
	other := createFixture(t, "other")
	alias := filepath.Join(t.TempDir(), "target.duckdb")
	if os.Symlink(path, alias) != nil {
		t.Fatal("fixture alias")
	}
	manager := session.New(Open)
	defer manager.Close()
	receive := func() protocol.Response {
		t.Helper()
		select {
		case r := <-manager.Responses():
			return r
		case <-time.After(5 * time.Second):
			t.Fatal("link owner timeout")
			return protocol.Response{}
		}
	}
	attach := func(id, path, source, purpose string) protocol.Response {
		t.Helper()
		settings := connection(path)
		settings.Policy = &protocol.ExecutionPolicy{Environment: "development", ReadOnly: true}
		settings.SessionPurpose = purpose
		settings.DuckDBLinkOwner = source
		manager.Submit(protocol.Command{Type: "connect", RequestID: id, Connection: &settings})
		return receive()
	}
	target := attach("target", alias, "", "")
	if target.Type != "connect.result" || !slices.Contains(target.Capabilities, protocol.DuckDBLogicalLinkCapability) {
		t.Fatal("missing verified owner")
	}
	if attach("other-file", other, target.SessionID, "").Type != "error" || attach("other-selected", path, target.SessionID, "").Type != "error" ||
		attach("unknown", alias, "missing", "").Type != "error" {
		t.Fatal("retargeted an existing link")
	}
	search := attach("search", alias, "", protocol.DuckDBValueSearchPurpose)
	if search.Type != "connect.result" || attach("search-target", alias, search.SessionID, "").Type != "error" {
		t.Fatal("borrowed search owner")
	}
	linked := attach("linked", alias, target.SessionID, "")
	if linked.Type != "connect.result" || linked.SessionID == target.SessionID || !slices.Contains(linked.Capabilities, protocol.DuckDBLogicalLinkCapability) || !slices.Contains(linked.Capabilities, "serverReadOnly") {
		t.Fatal("missing independent read-only session", linked.Category)
	}
	if os.Rename(alias, alias+".saved") != nil || os.Symlink(other, alias) != nil {
		t.Fatal("alias replacement")
	}
	if attach("stale-alias", alias, target.SessionID, "").Type != "error" {
		t.Fatal("followed a replaced alias")
	}
	if os.Rename(alias+".saved", alias) != nil {
		t.Fatal("alias restoration")
	}
	manager.Submit(protocol.Command{Type: "disconnect", RequestID: "close-target", SessionID: target.SessionID})
	if receive().Type != "disconnect.ack" || attach("expired", alias, target.SessionID, "").Type != "error" {
		t.Fatal("disconnected catalog was reused")
	}
	manager.Submit(protocol.Command{Type: "catalog", RequestID: "rows", SessionID: linked.SessionID, QueryID: "rows", ResultValues: protocol.NativeResultValuesFormat, Catalog: &protocol.CatalogRequest{Kind: "browse", Schema: "main", Object: "sample", ObjectKind: "table"}})
	if start, r := receive(), receive(); start.Type != "query.started" || r.Type != "query.result" || r.RowCount == 0 || r.SessionID != linked.SessionID {
		t.Fatal("target tab did not retain the instance")
	}
}
