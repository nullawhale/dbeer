//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/safety"
	native "github.com/duckdb/duckdb-go/v2"
)

func (s *Session) failure(ctx context.Context, c protocol.Command, category, message string, started bool) protocol.Response {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		category, message = "timeout", "DuckDB execution timed out."
	} else if ctx.Err() != nil {
		category, message = "cancelled", "DuckDB execution was cancelled."
	}
	r := protocol.ErrorResponse(c, category, message)
	r.Connected = s.conn != nil
	if r.Connected {
		r.TransactionStatus = s.TransactionStatus()
	}
	r.SQLNotExecuted = !started
	return r
}

func (s *Session) Execute(ctx context.Context, c protocol.Command) protocol.Response {
	if s.conn == nil || !s.sameFile() {
		s.Close()
		return s.failure(ctx, c, "conflict", "The selected DuckDB file changed. Disconnect and explicitly reconnect before continuing.", false)
	}
	if c.Type != "execute" || c.Export != nil || len(c.Parameters) != 0 || !utf8.ValidString(c.SQL) || strings.ContainsRune(c.SQL, 0) {
		return s.failure(ctx, c, "policy", "DuckDB accepts a single read-only SQL statement without parameters.", false)
	}
	statements := safety.Classify("duckdb", c.SQL)
	if len(statements) != 1 || statements[0].Kind != safety.Read {
		return s.failure(ctx, c, "policy", "DuckDB accepts a single read-only SQL statement without parameters.", false)
	}
	if ctx.Err() != nil {
		return s.failure(ctx, c, "cancelled", "DuckDB execution was cancelled.", false)
	}
	var retire bool
	defer func() {
		if retire {
			s.Close()
		}
	}()
	started := time.Now()
	// PrepareContext executes all but the final statement. Prepare uses the
	// native parser to require exactly one statement without executing any.
	prepared, err := s.conn.Prepare(c.SQL)
	if err != nil {
		return s.failure(ctx, c, "sql", "DuckDB could not prepare the query. Check its SQL, referenced objects and file-access restrictions.", false)
	}
	defer prepared.Close()
	stmt := prepared.(*native.Stmt)
	kind, err := stmt.StatementType()
	if err != nil || kind != native.STATEMENT_TYPE_SELECT || stmt.NumInput() != 0 {
		return s.failure(ctx, c, "policy", "DuckDB requires a native read query without parameters.", false)
	}
	count, err := stmt.ColumnCount()
	if err != nil || count < 1 || count > 4096 {
		return s.failure(ctx, c, "result", "The DuckDB query returned unsupported column metadata.", false)
	}
	types := make([]native.TypeInfo, count)
	nodes := count
	for i := range types {
		logical, err := stmt.ColumnType(i)
		if err == nil && logical == native.TYPE_SQLNULL {
			continue
		}
		info, err := stmt.ColumnTypeInfo(i)
		shape := captureShape(info, 0)
		if err != nil || shape == 0 || nodes+shape-1 > protocol.MaxNativeValueNodes {
			return s.failure(ctx, c, "result", errResultType.Error(), false)
		}
		nodes += shape - 1
		types[i] = info
	}
	if !s.sameFile() {
		retire = true
		r := s.failure(ctx, c, "conflict", "The selected DuckDB file changed before execution.", false)
		r.Connected, r.TransactionStatus = false, ""
		return r
	}
	rows, err := stmt.QueryContext(ctx, nil)
	if err != nil {
		return s.failure(ctx, c, "sql", "The DuckDB query failed. Check the expression and read-only connection limits.", true)
	}
	defer rows.Close()
	result, err := collect(ctx, c, rows, types)
	if !s.sameFile() {
		retire = true
		r := s.failure(ctx, c, "conflict", "The selected DuckDB file changed during execution.", true)
		r.Connected, r.TransactionStatus, r.SQLCompleted = false, "", true
		return r
	}
	if err != nil {
		failure := s.failure(ctx, c, "result", err.Error(), true)
		failure.SQLCompleted = true
		return failure
	}
	result.DurationMS = float64(time.Since(started)) / float64(time.Millisecond)
	return result
}

func collect(ctx context.Context, c protocol.Command, rows driver.Rows, types []native.TypeInfo) (protocol.Response, error) {
	names := rows.Columns()
	if len(names) != len(types) {
		return protocol.Response{}, errResultType
	}
	metadata := rows.(driver.RowsColumnTypeDatabaseTypeName)
	r := protocol.Response{Type: "query.result", RequestID: c.RequestID, SessionID: c.SessionID, QueryID: c.QueryID,
		Columns: make([]protocol.Column, len(names)), Rows: [][]*string{},
		Connected: true, TransactionStatus: "idle", CommandTag: "SELECT"}
	for i, name := range names {
		kind := metadata.ColumnTypeDatabaseTypeName(i)
		if len(name) > 65536 || len(kind) == 0 || len(kind) > 65536 || !utf8.ValidString(name) || !utf8.ValidString(kind) {
			return r, errResultType
		}
		r.Columns[i] = protocol.Column{Index: i, Name: name, Engine: "duckdb", NativeType: kind}
	}
	header, err := json.Marshal(r.Columns)
	if err != nil || len(header) > 1<<20 {
		return r, errResultType
	}
	wantsNative := c.ResultValues == protocol.NativeResultValuesFormat
	if wantsNative {
		r.NativeValues = [][]protocol.NativeValue{}
	}
	var nativeBudget protocol.NativeMatrixBudget
	var displayBytes int
	raw := make([]driver.Value, len(names))
	for {
		if err := ctx.Err(); err != nil {
			return r, err
		}
		if err := rows.Next(raw); err == io.EOF {
			break
		} else if err != nil {
			return r, errResultType
		}
		r.RowCount++
		if r.Truncated || len(r.Rows) == 1000 {
			r.Truncated = true
			continue
		}
		nativeRow := make([]protocol.NativeValue, len(names))
		displayRow := make([]*string, len(names))
		nodes := 0
		for i, rawValue := range raw {
			value, err := captureValue(rawValue, types[i], &nodes)
			if err != nil || !value.Valid() {
				return r, errResultType
			}
			value.Engine, value.NativeType = "duckdb", r.Columns[i].NativeType
			nativeRow[i] = value
			if value.Kind != "null" {
				text := display(value, false)
				displayRow[i] = &text
			}
		}
		encoded, err := json.Marshal(displayRow)
		if err != nil || displayBytes+len(encoded)+1 > 4<<20 || !nativeBudget.Append(nativeRow, len(names)) {
			r.Truncated = true
			continue
		}
		displayBytes += len(encoded) + 1
		r.Rows = append(r.Rows, displayRow)
		if wantsNative {
			r.NativeValues = append(r.NativeValues, nativeRow)
		}
	}
	r.DisplayedRowCount = len(r.Rows)
	if r.Truncated {
		r.DisplayNotice = "The displayed DuckDB result reached its row or byte limit."
	}
	return r, nil
}
