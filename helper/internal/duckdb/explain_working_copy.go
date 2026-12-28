//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/queryparams"
	"dbeer/helper/internal/safety"
	db "github.com/duckdb/duckdb-go-bindings"
	"golang.org/x/sys/unix"
)

const maxDuckDBExplainCopyBytes = 256 << 20
const maxDuckDBExplainCopyTime = 30 * time.Second

var errWorkingCopyChanged = errors.New("The private DuckDB working copy changed or could not be verified.")
var errWorkingCopyLimit = errors.New("The DuckDB file and WAL exceed the 256 MiB working-copy size limit.")

func (s *Session) SupportsDuckDBWorkingCopyExplain() bool {
	return s.canExplain() && !s.transferSourceVerified && ExplainAvailable()
}

func (s *Session) prepareWorkingCopyExplain(request protocol.ExplainRequest) (adapter.PreparedExplain, error) {
	if !s.SupportsDuckDBWorkingCopyExplain() || !s.sameFile() || !request.Valid() {
		return adapter.PreparedExplain{}, errors.New("Working-copy Explain requires the original idle read-only DuckDB owner.")
	}
	bound, err := queryparams.Bind("duckdb", request.SQL, request.Parameters)
	if err != nil || request.Parameters != nil && len(bound.Parameters) == 0 {
		return adapter.PreparedExplain{}, errors.New("Check the named parameters for this working-copy statement.")
	}
	_, statement, ok := safety.DuckDBWorkingCopyDML(bound.AssessmentSQL)
	if !ok {
		return adapter.PreparedExplain{}, errors.New("Working-copy Explain requires direct DML or one supported RETURNING * CTE selected by name.")
	}
	prefix := "EXPLAIN (FORMAT JSON)\n"
	if request.Mode == "analyze" {
		prefix = "EXPLAIN (ANALYZE, FORMAT JSON)\n"
	}
	return adapter.PreparedExplain{Request: request, Prefix: prefix, Bound: bound, Preview: protocol.ExplainPreview{
		DuckDBWorkingCopy: statement, SQL: prefix + bound.SQL, Mode: request.Mode, Support: s.ExplainSupport(), Format: "json",
	}}, nil
}

func (s *Session) executeWorkingCopyExplain(ctx context.Context, command protocol.Command, prepared adapter.PreparedExplain) protocol.Response {
	if command.Authorization == "" {
		return s.failure(ctx, command, "policy", "Working-copy Explain requires fresh exact authorization.", false)
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, maxDuckDBExplainCopyTime)
	defer cancel()
	var captured adapter.ExplainCapture
	var receipt nativeExplainReceipt
	err := s.withExplainWorkingCopy(ctx, func(conn db.Connection, verify func() error) error {
		var err error
		stop := interruptRawRead(ctx, conn)
		admitted := workingCopyNativeDML(conn, prepared.Bound.SQL, prepared.Preview.DuckDBWorkingCopy, prepared.Bound.Parameters)
		stop()
		if !admitted || ctx.Err() != nil {
			return errRawAdmission
		}
		captured, receipt, err = collectDuckDBExplain(ctx, conn, prepared.Preview.SQL, prepared.Request.Mode, prepared.Bound.Parameters, verify)
		return err
	})
	if errors.Is(err, errBackupSourceChanged) || !s.sameFile() {
		s.Close()
		return s.failure(ctx, command, "conflict", errDuckDBFileChanged.Error(), receipt.dispatched)
	}
	if err != nil {
		if errors.Is(err, errWorkingCopyOwner) {
			return s.failure(ctx, command, "capability", errWorkingCopyOwner.Error(), false)
		}
		if errors.Is(err, errWorkingCopyLimit) {
			return s.failure(ctx, command, "validation", errWorkingCopyLimit.Error(), false)
		}
		return s.failure(ctx, command, "sql", "DuckDB could not complete Explain on the private working copy.", receipt.dispatched)
	}
	native := protocol.Response{Type: "query.result", Connected: true, TransactionStatus: s.TransactionStatus(),
		DurationMS: float64(time.Since(start)) / float64(time.Millisecond)}
	result := adapter.FinishExplain(ctx, command, native, prepared, &captured, normalizeExplainJSON)
	if result.Explain.Status != "tree" {
		return s.failure(ctx, command, "result", "DuckDB did not return a complete working-copy plan.", receipt.dispatched)
	}
	return result
}

func workingCopyNativeDML(conn db.Connection, sql, statement string, parameters []protocol.QueryParameter) bool {
	var kind db.StatementType
	switch statement {
	case "insert":
		kind = db.StatementTypeInsert
	case "update":
		kind = db.StatementTypeUpdate
	case "delete":
		kind = db.StatementTypeDelete
	case "insertCTE", "updateCTE", "deleteCTE":
		// The previously checked CTE has one DML body and a closed SELECT
		// consumer. DuckDB exposes only the outer prepared statement type.
		kind = db.StatementTypeSelect
	default:
		return false
	}
	var extracted db.ExtractedStatements
	var prepared db.PreparedStatement
	defer db.DestroyExtracted(&extracted)
	defer db.DestroyPrepare(&prepared)
	return db.ExtractStatements(conn, sql, &extracted) == 1 &&
		db.PrepareExtractedStatement(conn, extracted, 0, &prepared) == db.StateSuccess &&
		db.PreparedStatementType(prepared) == kind && bindTypedParameters(prepared, parameters)
}

func (s *Session) withExplainWorkingCopy(ctx context.Context, run func(db.Connection, func() error) error) (err error) {
	if !s.SupportsDuckDBWorkingCopyExplain() {
		return errWorkingCopyOwner
	}
	owner, release, err := s.reserveSnapshotOwner(false)
	if err != nil {
		return err
	}
	defer release()
	if err := owner.verify(ctx); err != nil {
		return err
	}
	snapshot, err := openBackupSnapshot(owner)
	if err != nil {
		return err
	}
	defer snapshot.close()
	if snapshot.main.stat.Size > maxDuckDBExplainCopyBytes ||
		snapshot.wal.stat.Size > maxDuckDBExplainCopyBytes-snapshot.main.stat.Size {
		return errWorkingCopyLimit
	}
	parent, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return errWorkingCopyChanged
	}
	parentFD, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return errWorkingCopyChanged
	}
	defer unix.Close(parentFD)
	var filesystem unix.Statfs_t
	if unix.Fstatfs(parentFD, &filesystem) != nil || filesystem.Flags&unix.MNT_LOCAL == 0 {
		return errWorkingCopyChanged
	}

	var random [16]byte
	rand.Read(random[:])
	directory := fmt.Sprintf(".dbeer-duckdb-explain-%x", random)
	if unix.Mkdirat(parentFD, directory, 0700) != nil {
		return errWorkingCopyChanged
	}
	defer func() {
		if unix.Unlinkat(parentFD, directory, unix.AT_REMOVEDIR) != nil && err == nil {
			err = errWorkingCopyChanged
		}
	}()
	stageFD, err := unix.Openat(parentFD, directory, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return errWorkingCopyChanged
	}
	defer unix.Close(stageFD)
	base := snapshot.base
	defer func() {
		for _, name := range []string{base, base + backupWAL, base + backupCheckpoint} {
			if cleanup := unix.Unlinkat(stageFD, name, 0); cleanup != nil && !errors.Is(cleanup, unix.ENOENT) && err == nil {
				err = errWorkingCopyChanged
			}
		}
	}()

	buffer := make([]byte, backupChunkSize)
	if err := snapshot.main.copy(ctx, stageFD, base, buffer); err != nil {
		return err
	}
	if err := snapshot.wal.copy(ctx, stageFD, base+backupWAL, buffer); err != nil {
		return err
	}
	stagedDirectory := filepath.Join(parent, directory)
	stagedPath := filepath.Join(stagedDirectory, base)
	if !sameDirectory(stageFD, stagedDirectory) || !snapshot.main.sameCopy(stageFD, base) ||
		!snapshot.wal.sameCopy(stageFD, base+backupWAL) {
		return errWorkingCopyChanged
	}
	if err := snapshot.verify(ctx, buffer); err != nil {
		return err
	}
	if err := validateNativeFilePath(stagedPath); err != nil {
		return err
	}
	database, err := openNativeFile(stagedPath, "READ_WRITE")
	if err != nil {
		return err
	}
	defer db.Close(&database)
	var conn db.Connection
	defer db.Disconnect(&conn)
	if db.Connect(database, &conn) != db.StateSuccess || !proveRawAccessMode(conn, "read_write") {
		return errWorkingCopyChanged
	}

	verify := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !snapshot.samePaths() {
			return errBackupSourceChanged
		}
		if err := owner.verify(ctx); err != nil {
			return err
		}
		var staged unix.Stat_t
		if !sameDirectory(stageFD, stagedDirectory) || unix.Fstatat(stageFD, base, &staged, unix.AT_SYMLINK_NOFOLLOW) != nil ||
			staged.Dev != snapshot.main.copyStat.Dev || staged.Ino != snapshot.main.copyStat.Ino || staged.Nlink != 1 ||
			staged.Mode&unix.S_IFMT != unix.S_IFREG {
			return errWorkingCopyChanged
		}
		return nil
	}
	if err := verify(); err != nil {
		return err
	}
	var transaction db.Result
	state := db.Query(conn, "BEGIN TRANSACTION", &transaction)
	db.DestroyResult(&transaction)
	if state != db.StateSuccess {
		return errWorkingCopyChanged
	}
	// The private transaction is never committed, even on cancellation.
	if err := run(conn, verify); err != nil {
		return err
	}
	if err := verify(); err != nil {
		return err
	}
	state = db.Query(conn, "ROLLBACK", &transaction)
	db.DestroyResult(&transaction)
	if state != db.StateSuccess {
		return errWorkingCopyChanged
	}
	return snapshot.verify(ctx, buffer)
}
