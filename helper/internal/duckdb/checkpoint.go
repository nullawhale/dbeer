//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
	"golang.org/x/sys/unix"
)

type checkpointReview struct {
	snapshot checkpointObservation
	reply    protocol.DuckDBCheckpoint
}

type checkpointObservation struct {
	catalog       string
	oid           int64
	main, wal     transferFileRevision
	mainFD, walFD int32
}

func (s *Session) SupportsDuckDBCheckpoint() bool {
	return s.monitorInstance != nil && s.SupportsReviewedChanges() && !s.transferSourceVerified &&
		!s.agentIdentityVerified && !s.SupportsRetainedStructureStatus() && s.schemaWatch == nil
}

func (s *Session) HasDuckDBCheckpointReview(id string) bool {
	return s.SupportsDuckDBCheckpoint() && s.checkpointReview != nil && s.checkpointReview.reply.ReviewID == id
}

func (s *Session) reserveCheckpoint(ctx context.Context) (func(), bool) {
	release, err := s.reserveManagedWriter(ctx)
	if err != nil {
		return nil, false
	}
	instances.Lock()
	current := instances.byFile[s.identity]
	if current == nil || current != s.monitorInstance || current.owners != 1 || current.managedOwners != 1 ||
		!current.managedWrites || !current.descriptorVerified || current.path != s.resolved || current.backingUp ||
		current.managedWriter != s.managedWriter || current.managedChangesIdentity != s.managedChangesIdentity ||
		current.activeReads.Load() != 0 {
		instances.Unlock()
		release()
		return nil, false
	}
	// The same reservation as physical backup blocks new attachments and
	// schema observers until post-checkpoint observation has completed.
	current.backingUp = true
	instances.Unlock()
	return func() {
		instances.Lock()
		current.backingUp = false
		instances.Unlock()
		release()
	}, true
}

// Inspect the descriptors already held by DuckDB. Opening and subsequently
// closing a descriptor on this inode could release the native Darwin lock.
func checkpointDescriptor(descriptors map[int32]duckDBRegularDescriptor, rev transferFileRevision, main bool) (int32, bool) {
	found := int32(-1)
	for fd, file := range descriptors {
		if file.identity.device != rev.Device || file.identity.inode != rev.Inode {
			continue
		}
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
		mode := flags & unix.O_ACCMODE
		if err != nil || file.links != 1 || found >= 0 || mode != unix.O_RDWR && (main || mode != unix.O_WRONLY) {
			return -1, false
		}
		found = fd
	}
	return found, found >= 0
}

func (s *Session) observeCheckpoint(ctx context.Context, completed bool) (checkpointObservation, bool) {
	var observed checkpointObservation
	if ctx.Err() != nil || s.proveAccessMode(ctx) != nil {
		return observed, false
	}
	_, rows, err := s.catalogQuery(ctx, `SELECT database_name,database_oid::BIGINT,path,
		database_name=system.main.current_database() AND NOT readonly AND type='duckdb'
		FROM system.main.duckdb_databases() WHERE NOT internal LIMIT 2`)
	if err != nil || len(rows) != 1 || len(rows[0]) != 4 || rows[0][2] != s.resolved || rows[0][3] != true {
		return observed, false
	}
	observed.catalog, _ = rows[0][0].(string)
	observed.oid, _ = rows[0][1].(int64)
	main, wal, err := s.transferRevision()
	if err != nil || !validTransferName(observed.catalog) || observed.oid <= 0 || main.Size <= 0 ||
		!completed && (wal.Size <= 0 || wal.Device != main.Device) || completed && wal != (transferFileRevision{}) {
		return observed, false
	}
	observed.main, observed.wal = main, wal
	descriptors, err := captureDuckDBRegularDescriptors()
	if err != nil {
		return observed, false
	}
	var ok bool
	if observed.mainFD, ok = checkpointDescriptor(descriptors, main, true); !ok {
		return observed, false
	}
	if !completed {
		if observed.walFD, ok = checkpointDescriptor(descriptors, wal, false); !ok {
			return observed, false
		}
	}
	if _, err := os.Lstat(s.resolved + backupCheckpoint); !errors.Is(err, os.ErrNotExist) {
		return observed, false
	}
	endMain, endWAL, err := s.transferRevision()
	return observed, err == nil && endMain == main && endWAL == wal && ctx.Err() == nil
}

func (s *Session) DuckDBCheckpoint(ctx context.Context, c protocol.Command) protocol.Response {
	return s.checkpoint(ctx, c, nil)
}

func (s *Session) checkpoint(ctx context.Context, c protocol.Command, loseAck func() bool) protocol.Response {
	review := s.checkpointReview
	s.checkpointReview = nil
	if !c.ValidDuckDBCheckpoint() || !s.SupportsDuckDBCheckpoint() ||
		c.Type == protocol.DuckDBCheckpointApply && (review == nil || review.reply.ReviewID != c.DuckDBCheckpointReview) {
		return s.failure(ctx, c, "policy", "Preview the checkpoint on the original managed DuckDB owner.", false)
	}
	release, ok := s.reserveCheckpoint(ctx)
	if !ok {
		return s.failure(ctx, c, "conflict", "Checkpoint requires the original file and no other open sessions on that file.", false)
	}
	defer release()
	before, ok := s.observeCheckpoint(ctx, false)
	if !ok || c.Type == protocol.DuckDBCheckpointApply && before != review.snapshot {
		return s.failure(ctx, c, "conflict", "Checkpoint requires the original managed file and an unchanged, nonempty write-ahead log.", false)
	}
	success := protocol.Response{Type: c.Type + ".result", RequestID: c.RequestID, SessionID: c.SessionID, QueryID: c.QueryID, Connected: true, TransactionStatus: "idle"}
	if c.Type == protocol.DuckDBCheckpointPreview {
		var nonce [32]byte
		if _, err := rand.Read(nonce[:]); err != nil || ctx.Err() != nil {
			return s.failure(ctx, c, "result", "Cannot retain the DuckDB checkpoint preview.", false)
		}
		reply := protocol.DuckDBCheckpoint{ReviewID: hex.EncodeToString(nonce[:]), Catalog: before.catalog, FileBytes: before.main.Size, WALBytes: before.wal.Size}
		s.checkpointReview = &checkpointReview{snapshot: before, reply: reply}
		success.DuckDBCheckpoint = &reply
		return success
	}
	if ctx.Err() != nil {
		return s.failure(ctx, c, "cancelled", "DuckDB checkpoint cancelled before execution.", false)
	}
	var result db.Result
	stop := interruptRawRead(ctx, s.conn)
	state := db.Query(s.conn, "CHECKPOINT", &result)
	stop()
	db.DestroyResult(&result)
	// CHECKPOINT is a physical operation outside a rollbackable transaction.
	// Any missing receipt or failed observation after dispatch retires this
	// owner. A fresh preview can never reuse its authorization.
	unknown := func() protocol.Response {
		s.Close()
		failure := protocol.ErrorResponse(c, "connection", "DuckDB checkpoint outcome is unknown. Reconnect and inspect storage before continuing.")
		failure.OutcomeUnknown = true
		return failure
	}
	if state != db.StateSuccess || ctx.Err() != nil || loseAck != nil && loseAck() {
		return unknown()
	}
	after, ok := s.observeCheckpoint(ctx, true)
	if !ok || after.oid != before.oid || after.catalog != before.catalog || after.main == before.main ||
		after.mainFD != before.mainFD || after.main.Created != before.main.Created {
		return unknown()
	}
	reply := review.reply
	reply.AfterFileBytes, reply.AfterWALBytes = &after.main.Size, &after.wal.Size
	success.DuckDBCheckpoint = &reply
	return success
}
