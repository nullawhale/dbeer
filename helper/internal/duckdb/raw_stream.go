//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/safety"
	db "github.com/duckdb/duckdb-go-bindings"
)

var (
	errRawAdmission   = errors.New("DuckDB requires one supported read-only statement with any typed values bound to the original owner.")
	errRawPrepare     = errors.New("DuckDB could not prepare the read.")
	errRawNative      = errors.New("DuckDB reported a native read failure.")
	errRawInterrupted = errors.New("DuckDB interrupted the native read.")
	errRawUnstreamed  = errors.New("DuckDB did not provide a native streaming result.")
	errRawShape       = errors.New("DuckDB returned an unsupported native result shape.")
	errRawLimit       = errors.New("A DuckDB result value exceeds its decoding limits.")
)

type rawReadTerminal uint8

const (
	rawTerminalUnobserved rawReadTerminal = iota
	rawTerminalEOF
	rawTerminalError
	rawTerminalInterrupted
)

// Only a consumed native terminal establishes EOF. Local budget/credit or
// transport failures may stop after a prefix without a native terminal.
type rawReadReceipt struct {
	Dispatched bool
	Terminal   rawReadTerminal
	ErrorType  db.ErrorType
	Rows       uint64
}

type rawReadCallbacks struct {
	nativeSQLTypes    bool
	nestedScalarTypes bool
	Begin             func([]protocol.Column) error
	BeforeFetch       func(context.Context) error
	ReceiveChunk      func(rawChunk) error
}

// The chunk is valid only for the synchronous ReceiveChunk callback. Row
// outputs own their data and remain valid after returning that credit.
type rawChunk struct {
	chunk   db.DataChunk
	columns []protocol.Column
	shapes  []*rawShape
	rows    uint64
}

func (c rawChunk) RowCount() uint64 { return c.rows }

func (c rawChunk) Row(index uint64) ([]protocol.NativeValue, error) {
	if index >= c.rows {
		return nil, errRawShape
	}
	row := make([]protocol.NativeValue, len(c.shapes))
	var budget rawValueBudget
	for i, shape := range c.shapes {
		value, err := decodeRawValue(db.DataChunkGetVector(c.chunk, db.IdxT(i)), shape, index, c.rows, &budget)
		if err != nil {
			return nil, err
		}
		value.Engine, value.NativeType, value.TypeIdentity = "duckdb", c.columns[i].NativeType, c.columns[i].TypeIdentity
		row[i] = value
	}
	var wire protocol.NativeMatrixBudget
	if !wire.Append(row, len(c.columns)) {
		return nil, errRawLimit
	}
	return row, nil
}

// A trigger can race with entry into a native call. Reassert interruption until
// the owner exits, and join before cleanup or the next call on that connection.
func interruptRawRead(ctx context.Context, conn db.Connection) func() {
	done, joined := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(joined)
		select {
		case <-done:
			return
		case <-ctx.Done():
		}
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			db.Interrupt(conn)
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()
	return func() { close(done); <-joined }
}

func rawColumns(ctx context.Context, stmt db.PreparedStatement, reader *rawSQLTypeReader) ([]protocol.Column, []*rawShape, error) {
	count := db.PreparedStatementColumnCount(stmt)
	if count == 0 || count > 4096 {
		return nil, nil, errRawShape
	}
	columns := make([]protocol.Column, count)
	shapes := make([]*rawShape, count)
	if reader != nil {
		reader.enumFields, reader.geometryFields = 0, 0
	}
	var bytes int
	for i := range columns {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		name := db.PreparedStatementColumnName(stmt, db.IdxT(i))
		if !utf8.ValidString(name) || len(name) > 65536 || strings.ContainsRune(name, 0) {
			return nil, nil, errRawShape
		}
		typ := db.PreparedStatementColumnLogicalType(stmt, db.IdxT(i))
		shape, err := describeRawSQLType(typ, 0, reader)
		db.DestroyLogicalType(&typ)
		if err != nil {
			return nil, nil, err
		}
		bytes += len(name) + len(shape.name)
		if bytes > 1<<18 {
			return nil, nil, errRawLimit
		}
		shapes[i] = shape
		columns[i] = protocol.Column{Index: i, Name: name, Engine: "duckdb", NativeType: shape.name, TypeIdentity: shape.typeIdentity}
	}
	return columns, shapes, nil
}

func checkRawResult(ctx context.Context, result *db.Result, columns []protocol.Column, shapes []*rawShape, reader *rawSQLTypeReader) error {
	if db.ColumnCount(result) != db.IdxT(len(columns)) || db.ResultReturnType(*result) != db.ResultTypeQueryResult {
		return errRawShape
	}
	if reader != nil {
		reader.enumFields, reader.geometryFields = 0, 0
	}
	for i, column := range columns {
		if err := ctx.Err(); err != nil {
			return err
		}
		if db.ColumnName(result, db.IdxT(i)) != column.Name {
			return errRawShape
		}
		typ := db.ColumnLogicalType(result, db.IdxT(i))
		current, err := describeRawSQLType(typ, 0, reader)
		db.DestroyLogicalType(&typ)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, shapes[i]) {
			return errRawShape
		}
	}
	return nil
}

func rawNativeError(result *db.Result, receipt *rawReadReceipt) error {
	if db.ResultError(result) == "" {
		return nil
	}
	receipt.ErrorType, receipt.Terminal = db.ResultErrorType(result), rawTerminalError
	if receipt.ErrorType == db.ErrorTypeInterrupt {
		receipt.Terminal = rawTerminalInterrupted
		return errRawInterrupted
	}
	return errRawNative
}

// runRawRead assumes an exclusive, verified read-only native owner. It never
// closes the connection. The caller owns transport credit and outcome mapping.
func runRawRead(ctx context.Context, conn db.Connection, sql string, callbacks rawReadCallbacks) (rawReadReceipt, error) {
	if err := ctx.Err(); err != nil {
		return rawReadReceipt{}, err
	}
	if len(sql) > 1<<20 {
		return rawReadReceipt{}, errRawAdmission
	}
	statements := safety.Classify("duckdb", sql)
	if len(statements) != 1 || statements[0].Kind != safety.Read {
		return rawReadReceipt{}, errRawAdmission
	}
	return runRawSelect(ctx, conn, sql, nil, callbacks)
}

// Internal catalog readers use fixed single SELECTs with bound values. Both
// callers still pass the native single-statement and prepared SELECT checks.
func runRawSelect(ctx context.Context, conn db.Connection, sql string, args []any, callbacks rawReadCallbacks) (rawReadReceipt, error) {
	return runRawBoundSelect(ctx, conn, sql, callbacks, func(stmt db.PreparedStatement) bool {
		return db.NParams(stmt) == db.IdxT(len(args)) && bindRawSelect(stmt, args)
	})
}

func runRawBoundSelect(ctx context.Context, conn db.Connection, sql string, callbacks rawReadCallbacks,
	bind func(db.PreparedStatement) bool) (rawReadReceipt, error) {
	var receipt rawReadReceipt
	if err := ctx.Err(); err != nil {
		return receipt, err
	}
	if conn.Ptr == nil || len(sql) > 1<<20 || !utf8.ValidString(sql) || strings.ContainsRune(sql, 0) || callbacks.ReceiveChunk == nil {
		return receipt, errRawAdmission
	}
	var extracted db.ExtractedStatements
	var stmt db.PreparedStatement
	var pending db.PendingResult
	var result db.Result
	stop := interruptRawRead(ctx, conn)
	defer func() {
		stop()
		db.DestroyResult(&result)
		db.DestroyPending(&pending)
		db.DestroyPrepare(&stmt)
		db.DestroyExtracted(&extracted)
	}()
	if db.ExtractStatements(conn, sql, &extracted) != 1 {
		if err := ctx.Err(); err != nil {
			return receipt, err
		}
		return receipt, errRawAdmission
	}
	if err := ctx.Err(); err != nil {
		return receipt, err
	}
	if db.PrepareExtractedStatement(conn, extracted, 0, &stmt) != db.StateSuccess {
		if err := ctx.Err(); err != nil {
			return receipt, err
		}
		return receipt, errRawPrepare
	}
	if err := ctx.Err(); err != nil {
		return receipt, err
	}
	if db.PreparedStatementType(stmt) != db.StatementTypeSelect || !bind(stmt) {
		return receipt, errRawAdmission
	}
	var reader *rawSQLTypeReader
	if callbacks.nativeSQLTypes {
		reader = &rawSQLTypeReader{ctx: ctx, nestedScalarTypes: callbacks.nestedScalarTypes}
		defer reader.close()
	}
	columns, shapes, err := rawColumns(ctx, stmt, reader)
	if err != nil {
		return receipt, err
	}
	if err := ctx.Err(); err != nil {
		return receipt, err
	}
	receipt.Dispatched = true
	if err := startRawPending(ctx, stmt, &pending); err != nil {
		if errors.Is(err, errRawNative) {
			receipt.Terminal = rawTerminalError
		}
		return receipt, err
	}
	if err := ctx.Err(); err != nil {
		return receipt, err
	}
	if db.ExecutePending(pending, &result) != db.StateSuccess {
		if err := rawNativeError(&result, &receipt); err != nil {
			return receipt, err
		}
		return receipt, errRawNative
	}
	if !db.ResultIsStreaming(result) {
		return receipt, errRawUnstreamed
	}
	if err := checkRawResult(ctx, &result, columns, shapes, reader); err != nil {
		return receipt, err
	}
	if err := ctx.Err(); err != nil {
		return receipt, err
	}
	if callbacks.Begin != nil {
		if err := callbacks.Begin(slices.Clone(columns)); err != nil {
			return receipt, err
		}
	}
	return fetchRawRead(ctx, &result, columns, shapes, callbacks, receipt)
}

func bindRawSelect(stmt db.PreparedStatement, args []any) bool {
	for i, value := range args {
		parameter := db.IdxT(i + 1)
		var state db.State
		switch v := value.(type) {
		case string:
			state = db.BindVarcharLength(stmt, parameter, v, db.IdxT(len(v)))
		case int64:
			state = db.BindInt64(stmt, parameter, v)
		default:
			return false
		}
		if state != db.StateSuccess {
			return false
		}
	}
	return true
}

func startRawPending(ctx context.Context, stmt db.PreparedStatement, pending *db.PendingResult) error {
	if db.PendingPreparedStreaming(stmt, pending) != db.StateSuccess {
		if err := ctx.Err(); err != nil {
			return err
		}
		return errRawNative
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch db.PendingExecuteTask(*pending) {
		case db.PendingStateResultReady:
			return nil
		case db.PendingStateResultNotReady:
		case db.PendingStateNoTasksAvailable:
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Millisecond):
			}
		case db.PendingStateError:
			if err := ctx.Err(); err != nil {
				return err
			}
			return errRawNative
		default:
			return errRawShape
		}
	}
}

func fetchRawRead(ctx context.Context, result *db.Result, columns []protocol.Column, shapes []*rawShape,
	callbacks rawReadCallbacks, receipt rawReadReceipt) (rawReadReceipt, error) {
	for {
		if err := ctx.Err(); err != nil {
			return receipt, err
		}
		if callbacks.BeforeFetch != nil {
			if err := callbacks.BeforeFetch(ctx); err != nil {
				return receipt, err
			}
		}
		if err := ctx.Err(); err != nil {
			return receipt, err
		}
		chunk := db.FetchChunk(*result)
		if chunk.Ptr == nil {
			if err := rawNativeError(result, &receipt); err != nil {
				return receipt, err
			}
			receipt.Terminal = rawTerminalEOF
			return receipt, ctx.Err()
		}
		if err := ctx.Err(); err != nil {
			db.DestroyDataChunk(&chunk)
			return receipt, err
		}
		rows, err := deliverRawChunk(chunk, columns, shapes, callbacks.ReceiveChunk)
		if err != nil {
			return receipt, err
		}
		receipt.Rows += rows
	}
}

func deliverRawChunk(chunk db.DataChunk, columns []protocol.Column, shapes []*rawShape, receive func(rawChunk) error) (uint64, error) {
	defer db.DestroyDataChunk(&chunk)
	rows := db.DataChunkGetSize(chunk)
	if rows > db.VectorSize() || db.DataChunkGetColumnCount(chunk) != db.IdxT(len(columns)) {
		return 0, errRawShape
	}
	if rows != 0 {
		if err := receive(rawChunk{chunk: chunk, columns: columns, shapes: shapes, rows: uint64(rows)}); err != nil {
			return 0, err
		}
	}
	return uint64(rows), nil
}

// These catalog-qualified functions cannot be replaced by stored macros in the
// selected file. Keep the check alongside whoever configures the native owner.
const rawAccessProofSQL = `SELECT CASE WHEN system.main.lower(system.main.current_setting('access_mode')) =`
const rawLockedSettingsSQL = `
 AND NOT system.main.current_setting('enable_external_access') AND system.main.current_setting('lock_configuration')
 AND NOT system.main.current_setting('allow_unsigned_extensions') AND NOT system.main.current_setting('allow_community_extensions')
 AND NOT system.main.current_setting('autoinstall_known_extensions') AND NOT system.main.current_setting('autoload_known_extensions')
 AND system.main.current_setting('max_temp_directory_size') = '0 bytes' THEN 1 ELSE 0 END`

func proveRawReadOnly(conn db.Connection) bool {
	return proveRawAccessMode(conn, "read_only")
}

func proveRawAccessMode(conn db.Connection, mode string) bool {
	var result db.Result
	defer db.DestroyResult(&result)
	return conn.Ptr != nil && db.Query(conn, rawAccessProofSQL+" '"+mode+"'"+rawLockedSettingsSQL, &result) == db.StateSuccess && db.ValueInt64(&result, 0, 0) == 1
}
