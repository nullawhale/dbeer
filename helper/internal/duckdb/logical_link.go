//go:build cgo && darwin && arm64

package duckdb

import (
	"context"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

// Keep a reference to the original native instance inside the helper. A
// supplied session ID alone must never open or retarget a file by path.
func (s *Session) DuckDBLinkOpener() adapter.OpenFunc {
	instance := s.monitorInstance
	if instance == nil || s.managedWrites || s.conn.Ptr == nil {
		return nil
	}
	selected, resolved, identity := s.selected, s.resolved, s.identity
	return func(ctx context.Context, settings protocol.Connection) (adapter.Session, error) {
		refused := &adapter.ConnectionError{Category: "conflict", Message: "The original read-only DuckDB link target changed. Reconnect both profiles and validate the link."}
		if !settings.Valid() || settings.DuckDBLinkOwner == "" || settings.DuckDB.Path != selected || ctx.Err() != nil {
			return nil, refused
		}
		linked := &Session{selected: selected, resolved: resolved, identity: identity, monitorInstance: instance}
		if !linked.sameFile() {
			return nil, refused
		}
		instances.Lock()
		if instances.byFile[identity] != instance || instance.path != resolved || !instance.descriptorVerified ||
			instance.managedWrites || instance.backingUp || instance.owners == 0 || ctx.Err() != nil ||
			db.Connect(instance.database, &linked.conn) != db.StateSuccess {
			db.Disconnect(&linked.conn)
			instances.Unlock()
			return nil, refused
		}
		instance.owners++
		instances.Unlock()
		if !linked.sameFile() || ctx.Err() != nil {
			linked.Close()
			return nil, refused
		}
		return linked, nil
	}
}
