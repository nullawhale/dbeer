//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	db "github.com/duckdb/duckdb-go-bindings"
)

const maxReviewedWrites = 32

var (
	errReviewedWriteInvalid = errors.New("Invalid reviewed DuckDB write scope.")
	errReviewedWritePhase   = errors.New("This DuckDB transaction does not admit that action.")
	errReviewedWriteOwner   = errors.New("Cannot verify the selected DuckDB read-write owner.")
	errReviewedWritePrepare = errors.New("DuckDB could not prepare the reviewed statement.")
	errReviewedWriteNative  = errors.New("DuckDB rejected the reviewed statement.")
	errReviewedWriteCancel  = errors.New("DuckDB interrupted the reviewed statement.")
	errReviewedWriteUnknown = errors.New("The native DuckDB acknowledgement is unknown.")
	errReviewedWriteCount   = errors.New("The reviewed statement did not prove exactly one affected row.")
)

type reviewedWriteKind string

const (
	reviewedInsert reviewedWriteKind = "insert"
	reviewedUpdate reviewedWriteKind = "update"
	reviewedDelete reviewedWriteKind = "delete"
)

type reviewedWriteTarget struct{ Catalog, Schema, Table, Key, Value string }

type reviewedNullableInt struct {
	Value int64
	Null  bool
}

type reviewedWrite struct {
	Kind          reviewedWriteKind
	Key           int64
	Before, After reviewedNullableInt
}

type reviewedTxState string

const (
	reviewedTxArmed        reviewedTxState = "armed"
	reviewedTxActive       reviewedTxState = "active"
	reviewedTxRollbackOnly reviewedTxState = "rollbackOnly"
	reviewedTxRefused      reviewedTxState = "notStarted"
	reviewedTxCommitted    reviewedTxState = "committed"
	reviewedTxRolledBack   reviewedTxState = "rolledBack"
	reviewedTxFailed       reviewedTxState = "failed"
	reviewedTxUnknown      reviewedTxState = "unknown"
)

type reviewedAck string

const (
	reviewedNotSent      reviewedAck = "notSent"
	reviewedAcknowledged reviewedAck = "acknowledged"
	reviewedRejected     reviewedAck = "rejected"
	reviewedInterrupted  reviewedAck = "interrupted"
	reviewedUncertain    reviewedAck = "unknown"
)

type reviewedTxStep struct {
	Ack        reviewedAck
	Dispatched bool
	ErrorType  db.ErrorType
	Affected   uint64
	CountKnown bool
}

type reviewedTxReceipt struct {
	State                   reviewedTxState
	Begin, Commit, Rollback reviewedTxStep
	Steps                   []reviewedTxStep
	RetireOwner             bool
}

type reviewedTxCommand uint8

const (
	reviewedBeginCommand reviewedTxCommand = iota + 1
	reviewedApplyCommand
	reviewedCommitCommand
	reviewedRollbackCommand
)

type reviewedStatement struct {
	sql          string
	kind         db.StatementType
	args         []reviewedArgument
	expectedRows *uint64
}

type reviewedArgument struct {
	nativeType string
	text       string
	null       bool
}

func (arg reviewedArgument) bind(statement db.PreparedStatement, index db.IdxT) db.State {
	if arg.null {
		return db.BindNull(statement, index)
	}
	switch arg.nativeType {
	case "INTEGER", "BIGINT":
		number, err := strconv.ParseInt(arg.text, 10, 64)
		if err != nil {
			return db.StateError
		}
		return db.BindInt64(statement, index, number)
	case "BOOLEAN":
		return db.BindBoolean(statement, index, arg.text == "true")
	default:
		return db.BindVarcharLength(statement, index, arg.text, db.IdxT(len(arg.text)))
	}
}

func reviewedBigIntArgument(value reviewedNullableInt) reviewedArgument {
	return reviewedArgument{nativeType: "BIGINT", text: strconv.FormatInt(value.Value, 10), null: value.Null}
}

// Wait without holding the instance registry lock. The caller must release the
// permit only after COMMIT, rollback, or retirement of an uncertain native owner.
func (s *Session) reserveManagedWriter(ctx context.Context) (func(), error) {
	permit := s.managedWriter
	if !s.SupportsReviewedChanges() || permit == nil {
		return nil, errReviewedWriteOwner
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case permit <- struct{}{}:
	}
	release := func() { <-permit }
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	if !s.sameFile() {
		release()
		return nil, errReviewedChangeSource
	}
	return release, nil
}

// The lifecycle layer reserves this exclusive idle native owner and supplies
// the reviewed catalog identity and BIGINT column facts. Only this controller
// may dispatch commands on the owner until the retained terminal is observed.
// The constructor copies all inputs and never executes unreviewed caller SQL.
type reviewedTransaction struct {
	owner   db.Connection
	catalog string
	plan    []reviewedStatement
	receipt reviewedTxReceipt
	loseAck func(reviewedTxCommand) bool // Test-only post-execution receipt boundary.
}

func validReviewedWriteTarget(target reviewedWriteTarget) bool {
	for _, name := range []string{target.Catalog, target.Schema, target.Table, target.Key, target.Value} {
		if len(name) == 0 || len(name) > 1024 || !utf8.ValidString(name) || strings.ContainsRune(name, 0) {
			return false
		}
	}
	catalog := foldCatalogIdentifier(target.Catalog)
	return catalog != "system" && catalog != "temp" && foldCatalogIdentifier(target.Key) != foldCatalogIdentifier(target.Value)
}

func newReviewedTransaction(owner db.Connection, target reviewedWriteTarget, writes []reviewedWrite) (*reviewedTransaction, error) {
	if owner.Ptr == nil || !validReviewedWriteTarget(target) || len(writes) == 0 || len(writes) > maxReviewedWrites {
		return nil, errReviewedWriteInvalid
	}
	name := quoteCatalogIdentifier(target.Catalog) + "." + quoteCatalogIdentifier(target.Schema) + "." + quoteCatalogIdentifier(target.Table)
	key, value := quoteCatalogIdentifier(target.Key), quoteCatalogIdentifier(target.Value)
	filter := " WHERE " + key + " = ? AND " + value + " IS NOT DISTINCT FROM ?"
	plan := make([]reviewedStatement, len(writes))
	for i, write := range writes {
		if write.Before.Null && write.Before.Value != 0 || write.After.Null && write.After.Value != 0 {
			return nil, errReviewedWriteInvalid
		}
		keyValue := reviewedBigIntArgument(reviewedNullableInt{Value: write.Key})
		before, after := reviewedBigIntArgument(write.Before), reviewedBigIntArgument(write.After)
		switch write.Kind {
		case reviewedInsert:
			if write.Before != (reviewedNullableInt{}) {
				return nil, errReviewedWriteInvalid
			}
			plan[i] = reviewedStatement{sql: "INSERT INTO " + name + " (" + key + ", " + value + ") VALUES (?, ?)", kind: db.StatementTypeInsert, args: []reviewedArgument{keyValue, after}}
		case reviewedUpdate:
			plan[i] = reviewedStatement{sql: "UPDATE " + name + " SET " + value + " = ?" + filter, kind: db.StatementTypeUpdate, args: []reviewedArgument{after, keyValue, before}}
		case reviewedDelete:
			if write.After != (reviewedNullableInt{}) {
				return nil, errReviewedWriteInvalid
			}
			plan[i] = reviewedStatement{sql: "DELETE FROM " + name + filter, kind: db.StatementTypeDelete, args: []reviewedArgument{keyValue, before}}
		default:
			return nil, errReviewedWriteInvalid
		}
	}
	return &reviewedTransaction{owner: owner, catalog: target.Catalog, plan: plan, receipt: reviewedTxReceipt{State: reviewedTxArmed}}, nil
}

func (tx *reviewedTransaction) Status() reviewedTxReceipt {
	receipt := tx.receipt
	receipt.Steps = slices.Clone(receipt.Steps)
	return receipt
}

func (tx *reviewedTransaction) Begin(ctx context.Context) error {
	if tx.receipt.State != reviewedTxArmed {
		return errReviewedWritePhase
	}
	if err := tx.verifyOwner(ctx); err != nil {
		tx.receipt.Begin = reviewedTxStep{Ack: reviewedNotSent}
		tx.finishFailure(tx.receipt.Begin, reviewedTxRefused, false)
		return err
	}
	step, err := tx.run(ctx, reviewedBeginCommand, reviewedStatement{sql: "BEGIN TRANSACTION READ WRITE", kind: db.StatementTypeTransaction})
	tx.receipt.Begin = step
	if err != nil {
		tx.finishFailure(step, reviewedTxRefused, step.Dispatched)
	} else {
		tx.receipt.State = reviewedTxActive
	}
	return err
}

func (tx *reviewedTransaction) ApplyNext(ctx context.Context) error {
	index := len(tx.receipt.Steps)
	if tx.receipt.State != reviewedTxActive || index >= len(tx.plan) {
		return errReviewedWritePhase
	}
	step, err := tx.run(ctx, reviewedApplyCommand, tx.plan[index])
	tx.receipt.Steps = append(tx.receipt.Steps, step)
	if err != nil {
		tx.finishFailure(step, reviewedTxRollbackOnly, false)
		return err
	}
	statement := tx.plan[index]
	count := uint64(1)
	if statement.expectedRows != nil {
		count = *statement.expectedRows
	}
	if statement.kind != db.StatementTypeCreate && statement.kind != db.StatementTypeDrop && statement.kind != db.StatementTypeAlter &&
		(!step.CountKnown || step.Affected != count) {
		tx.receipt.State = reviewedTxRollbackOnly
		return errReviewedWriteCount
	}
	return nil
}

func (tx *reviewedTransaction) Commit(ctx context.Context) error {
	if tx.receipt.State != reviewedTxActive || len(tx.receipt.Steps) != len(tx.plan) {
		return errReviewedWritePhase
	}
	step, err := tx.run(ctx, reviewedCommitCommand, reviewedStatement{sql: "COMMIT", kind: db.StatementTypeTransaction})
	tx.receipt.Commit = step
	if err == nil {
		tx.receipt.State = reviewedTxCommitted
		return nil
	}
	if step.Dispatched {
		// A failed or interrupted COMMIT still lacks proof of the final
		// transaction disposition. Preserve its native error separately.
		tx.receipt.State, tx.receipt.RetireOwner = reviewedTxUnknown, true
	} else {
		tx.finishFailure(step, reviewedTxRollbackOnly, false)
	}
	return err
}

func (tx *reviewedTransaction) Rollback(ctx context.Context) error {
	if tx.receipt.Commit.Dispatched || tx.receipt.State != reviewedTxActive && tx.receipt.State != reviewedTxRollbackOnly {
		return errReviewedWritePhase
	}
	step, err := tx.run(ctx, reviewedRollbackCommand, reviewedStatement{sql: "ROLLBACK", kind: db.StatementTypeTransaction})
	tx.receipt.Rollback = step
	if err != nil {
		tx.finishFailure(step, reviewedTxFailed, true)
	} else {
		tx.receipt.State = reviewedTxRolledBack
	}
	return err
}

func (tx *reviewedTransaction) finishFailure(step reviewedTxStep, knownState reviewedTxState, retire bool) {
	if step.Ack == reviewedUncertain {
		tx.receipt.State, tx.receipt.RetireOwner = reviewedTxUnknown, true
		return
	}
	tx.receipt.State, tx.receipt.RetireOwner = knownState, retire
}

func (tx *reviewedTransaction) verifyOwner(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	const sql = `SELECT CASE WHEN system.main.lower(system.main.current_setting('access_mode')) = 'read_write'
	 AND NOT system.main.current_setting('enable_external_access') AND system.main.current_setting('lock_configuration')
	 AND NOT system.main.current_setting('allow_unsigned_extensions') AND NOT system.main.current_setting('allow_community_extensions')
	 AND NOT system.main.current_setting('autoinstall_known_extensions') AND NOT system.main.current_setting('autoload_known_extensions')
	 AND system.main.current_setting('max_temp_directory_size') = '0 bytes'
	 THEN 1 ELSE 0 END, system.main.current_database()`
	var r db.Result
	var chunk db.DataChunk
	stop := interruptRawRead(ctx, tx.owner)
	defer func() {
		stop()
		db.DestroyDataChunk(&chunk)
		db.DestroyResult(&r)
	}()
	if db.Query(tx.owner, sql, &r) != db.StateSuccess {
		if err := ctx.Err(); err != nil {
			return err
		}
		return errReviewedWriteOwner
	}
	if db.ColumnCount(&r) != 2 || db.ColumnType(&r, 0) != db.TypeInteger || db.ColumnType(&r, 1) != db.TypeVarchar {
		return errReviewedWriteOwner
	}
	chunk = db.FetchChunk(r)
	if chunk.Ptr == nil || db.DataChunkGetSize(chunk) != 1 || db.DataChunkGetColumnCount(chunk) != 2 {
		return errReviewedWriteOwner
	}
	mode, err := rawAt[int32](db.DataChunkGetVector(chunk, 0), 0, 1)
	if err != nil || *mode != 1 {
		return errReviewedWriteOwner
	}
	var budget rawValueBudget
	catalogVector := db.DataChunkGetVector(chunk, 1)
	if catalogVector.Ptr == nil {
		return errReviewedWriteOwner
	}
	if mask := db.VectorGetValidity(catalogVector); mask != nil && !db.ValidityRowIsValid(mask, 0) {
		return errReviewedWriteOwner
	}
	catalog, err := rawString(catalogVector, 0, 1, 1024, &budget)
	if err != nil || catalog != tx.catalog {
		return errReviewedWriteOwner
	}
	return ctx.Err()
}

func (tx *reviewedTransaction) run(ctx context.Context, command reviewedTxCommand, statement reviewedStatement) (reviewedTxStep, error) {
	step := reviewedTxStep{Ack: reviewedNotSent}
	if err := ctx.Err(); err != nil {
		return step, err
	}
	var extracted db.ExtractedStatements
	var prepared db.PreparedStatement
	var result db.Result
	stop := interruptRawRead(ctx, tx.owner)
	defer func() {
		stop()
		db.DestroyResult(&result)
		db.DestroyPrepare(&prepared)
		db.DestroyExtracted(&extracted)
	}()
	count := db.ExtractStatements(tx.owner, statement.sql, &extracted)
	if err := ctx.Err(); err != nil {
		return step, err
	}
	if count != 1 || db.PrepareExtractedStatement(tx.owner, extracted, 0, &prepared) != db.StateSuccess ||
		db.PreparedStatementType(prepared) != statement.kind || db.NParams(prepared) != db.IdxT(len(statement.args)) {
		if err := ctx.Err(); err != nil {
			return step, err
		}
		return step, errReviewedWritePrepare
	}
	for i, arg := range statement.args {
		if arg.bind(prepared, db.IdxT(i+1)) != db.StateSuccess {
			return step, errReviewedWritePrepare
		}
	}
	if err := ctx.Err(); err != nil {
		return step, err
	}
	step.Dispatched = true
	state := db.ExecutePrepared(prepared, &result)
	if tx.loseAck != nil && tx.loseAck(command) {
		step.Ack = reviewedUncertain
		return step, errReviewedWriteUnknown
	}
	if state == db.StateSuccess {
		step.Ack = reviewedAcknowledged
		if command == reviewedApplyCommand && db.ResultReturnType(result) == db.ResultTypeChangedRows {
			step.CountKnown, step.Affected = true, uint64(db.RowsChanged(&result))
		}
		return step, nil
	}
	if db.ResultError(&result) == "" {
		step.Ack = reviewedUncertain
		return step, errReviewedWriteUnknown
	}
	step.ErrorType = db.ResultErrorType(&result)
	if step.ErrorType == db.ErrorTypeInterrupt {
		step.Ack = reviewedInterrupted
		return step, errReviewedWriteCancel
	}
	step.Ack = reviewedRejected
	return step, errReviewedWriteNative
}
