//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

var errBackupOwner = errors.New("DuckDB file backup requires the original read-only owner and no other open sessions for that file.")
var errWorkingCopyOwner = errors.New("Working-copy Explain requires its original read-only DuckDB owner without another active snapshot operation.")

func (s *Session) BackupDuckDBFile(ctx context.Context, destination string) (bool, error) {
	err := s.PhysicalBackup(ctx, destination)
	return errors.Is(err, ErrBackupOutcomeUnknown), err
}

// PhysicalBackup is called by the original serialized session owner.
func (s *Session) PhysicalBackup(ctx context.Context, destination string) error {
	owner, release, err := s.reserveBackupOwner()
	if err != nil {
		return err
	}
	defer release()
	return physicalFileBackup(ctx, owner, destination, restorePrivateFileBackup)
}

func (s *Session) reserveBackupOwner() (fileBackupOwner, func(), error) {
	return s.reserveSnapshotOwner(true)
}

func (s *Session) reserveSnapshotOwner(soleOwner bool) (fileBackupOwner, func(), error) {
	unavailable := errBackupOwner
	if !soleOwner {
		unavailable = errWorkingCopyOwner
	}
	instances.Lock()
	instance := instances.byFile[s.identity]
	// Every connection in an instance has its database's immutable native
	// mode. The snapshot flag fences new connections and competing snapshots.
	reservable := func() bool {
		return instance != nil && !instance.managedWrites && instance.path == s.resolved &&
			instance.owners > 0 && (!soleOwner || instance.owners == 1)
	}
	if s.conn.Ptr == nil || s.agentIdentityVerified || s.managedWrites || s.valueSearch || s.schemaWatch != nil ||
		!reservable() || instance.backingUp {
		instances.Unlock()
		return fileBackupOwner{}, nil, unavailable
	}
	instance.backingUp = true
	instances.Unlock()
	release := func() {
		instances.Lock()
		instance.backingUp = false
		instances.Unlock()
	}

	owner := fileBackupOwner{
		resolved: s.resolved, identity: s.identity, files: &instance.backupFiles,
		verify: func(ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			instances.Lock()
			reserved := instances.byFile[s.identity] == instance && reservable() && instance.backingUp
			instances.Unlock()
			if !reserved || s.conn.Ptr == nil || !s.sameFile() {
				return unavailable
			}
			return s.SetReadOnly(ctx, true)
		},
	}
	return owner, release, nil
}

func restorePrivateFileBackup(ctx context.Context, path string) error {
	if err := checkpointPrivateBackup(ctx, path); err != nil {
		return err
	}
	selected := protocol.Connection{
		Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: path},
	}
	verified, err := Open(ctx, selected)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("Cannot reopen the standalone DuckDB backup.")
	}
	defer verified.Close()
	proof := verified.Execute(ctx, protocol.Command{Type: "execute", SQL: "SHOW TABLES"})
	if proof.Type != "query.result" {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("Cannot read the standalone DuckDB backup catalog.")
	}
	return ctx.Err()
}

func checkpointPrivateBackup(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateNativeFilePath(path); err != nil {
		return err
	}
	database, err := openNativeFile(path, "READ_WRITE")
	if err != nil {
		return errors.New("Cannot recover the private copy of the DuckDB database.")
	}
	defer db.Close(&database)
	var conn db.Connection
	if db.Connect(database, &conn) != db.StateSuccess {
		db.Disconnect(&conn)
		return errors.New("Cannot open the private DuckDB backup session.")
	}
	defer db.Disconnect(&conn)
	var result db.Result
	stop := interruptRawRead(ctx, conn)
	state := db.Query(conn, "CHECKPOINT", &result)
	stop()
	db.DestroyResult(&result)
	if err := ctx.Err(); err != nil {
		return err
	}
	if state != db.StateSuccess {
		return errors.New("Cannot checkpoint the private DuckDB backup.")
	}
	return nil
}
