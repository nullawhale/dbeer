//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
)

var errDuckDBFileChanged = errors.New("The selected DuckDB file changed. Disconnect and explicitly reconnect before continuing.")

func (s *Session) failure(ctx context.Context, c protocol.Command, category, message string, started bool) protocol.Response {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		category, message = "timeout", "DuckDB execution timed out."
	} else if ctx.Err() != nil {
		category, message = "cancelled", "DuckDB execution was cancelled."
	}
	r := protocol.ErrorResponse(c, category, message)
	r.Connected = s.conn.Ptr != nil
	if r.Connected {
		r.TransactionStatus = s.TransactionStatus()
	}
	r.SQLNotExecuted = !started
	return r
}

func (s *Session) SupportsDuckDBRunToFile() bool {
	return s.conn.Ptr != nil && !s.managedWrites && !s.agentIdentityVerified && !s.valueSearch && s.schemaWatch == nil && !s.readOnlyActive
}

func (s *Session) Execute(ctx context.Context, c protocol.Command) protocol.Response {
	return s.ExecuteWithSink(ctx, c, nil)
}

func (s *Session) ExecuteWithSink(ctx context.Context, c protocol.Command, sink adapter.ResultSink) protocol.Response {
	if c.Parameters != nil && (!s.admitsTypedParameters(c.Parameters) || c.Export != nil || c.Authorization == "") {
		return s.failure(ctx, c, "policy", errRawAdmission.Error(), false)
	}
	return s.withReadOnlyTransaction(ctx, c, func() protocol.Response {
		return s.executeRead(ctx, c, sink, true)
	})
}

func (s *Session) executeRead(ctx context.Context, c protocol.Command, sink adapter.ResultSink, explicitSQL bool) protocol.Response {
	if s.conn.Ptr == nil || !s.sameFile() {
		s.Close()
		return s.failure(ctx, c, "conflict", errDuckDBFileChanged.Error(), false)
	}
	if s.valueSearch || s.schemaWatch != nil || c.Type != "execute" || c.Export != nil &&
		(!s.SupportsDuckDBRunToFile() || !c.Export.ValidForDuckDBRunToFile() ||
			c.ResultValues != protocol.NativeResultValuesFormat || sink == nil || c.Authorization == "") {
		return s.failure(ctx, c, "policy", errRawAdmission.Error(), false)
	}
	if explicitSQL && s.monitorInstance != nil {
		s.monitorInstance.activeReads.Add(1)
		defer s.monitorInstance.activeReads.Add(-1)
	}
	return s.collectRead(ctx, c, sink, func(callbacks rawReadCallbacks) (rawReadReceipt, error) {
		callbacks.nativeSQLTypes = explicitSQL && c.ResultValues == protocol.NativeResultValuesFormat &&
			c.Export == nil && !s.managedWrites && !s.agentIdentityVerified && !s.transferSourceVerified
		callbacks.nestedScalarTypes = callbacks.nativeSQLTypes && s.SupportsDuckDBScalarParameters()
		if c.Parameters != nil {
			return runRawTypedRead(ctx, s.conn, c.SQL, c.Parameters, callbacks)
		}
		return runRawRead(ctx, s.conn, c.SQL, callbacks)
	})
}

func (s *Session) collectRead(ctx context.Context, c protocol.Command, sink adapter.ResultSink, run func(rawReadCallbacks) (rawReadReceipt, error)) protocol.Response {
	started := time.Now()
	result := duckDBResult{
		response: protocol.Response{Type: "query.result", RequestID: c.RequestID, SessionID: c.SessionID, QueryID: c.QueryID,
			Rows: [][]*string{}, Connected: true, TransactionStatus: "idle", CommandTag: "SELECT"},
		sink: sink, wantsNative: c.ResultValues == protocol.NativeResultValuesFormat,
	}
	if result.wantsNative {
		result.response.NativeValues = [][]protocol.NativeValue{}
	}

	receipt, err := run(rawReadCallbacks{
		Begin: func(columns []protocol.Column) error { return result.begin(ctx, columns) },
		BeforeFetch: func(context.Context) error {
			if !s.sameFile() {
				return errDuckDBFileChanged
			}
			return nil
		},
		ReceiveChunk: func(chunk rawChunk) error { return result.receive(ctx, chunk) },
	})
	if errors.Is(err, errDuckDBFileChanged) || !s.sameFile() {
		s.Close()
		failed := s.failure(ctx, c, "conflict", errDuckDBFileChanged.Error(), receipt.Dispatched)
		failed.SQLCompleted = receipt.Terminal == rawTerminalEOF
		return failed
	}
	if err != nil {
		category, message := "sql", "The DuckDB query failed. Check the expression and read-only connection limits."
		switch {
		case errors.Is(err, errRawAdmission):
			category, message = "policy", errRawAdmission.Error()
		case errors.Is(err, errRawPrepare):
			message = "DuckDB could not prepare the query. Check its SQL, referenced objects and file-access restrictions."
		case errors.Is(err, errRawLimit), errors.Is(err, errRawShape), errors.Is(err, errRawUnstreamed):
			category, message = "result", err.Error()
		case errors.Is(err, errRawInterrupted):
			category, message = "cancelled", errRawInterrupted.Error()
		}
		failed := s.failure(ctx, c, category, message, receipt.Dispatched)
		failed.SQLCompleted = receipt.Terminal == rawTerminalEOF
		return failed
	}

	r := result.response
	r.RowCount = int64(receipt.Rows)
	r.DisplayedRowCount = len(r.Rows)
	r.DurationMS = float64(time.Since(started)) / float64(time.Millisecond)
	if r.Truncated {
		r.DisplayNotice = "The displayed DuckDB result reached its row or byte limit."
	}
	if ctx.Err() != nil {
		failed := s.failure(ctx, c, "cancelled", errRawInterrupted.Error(), receipt.Dispatched)
		failed.SQLCompleted = receipt.Terminal == rawTerminalEOF
		return failed
	}
	if sink != nil {
		summary := protocol.ResultSet{Columns: r.Columns, Rows: r.Rows, NativeValues: r.NativeValues, CommandTag: r.CommandTag,
			RowCount: r.RowCount, DisplayedRowCount: r.DisplayedRowCount, Truncated: r.Truncated, DisplayNotice: r.DisplayNotice}
		if err := sink.End(0, summary); err != nil {
			failed := s.failure(ctx, c, "result", "DuckDB completed the query, but its result could not be delivered.", true)
			failed.SQLCompleted = true
			return failed
		}
	}
	return r
}

type duckDBResult struct {
	response     protocol.Response
	sink         adapter.ResultSink
	wantsNative  bool
	nativeBudget protocol.NativeMatrixBudget
	displayBytes int
}

func (r *duckDBResult) begin(ctx context.Context, columns []protocol.Column) error {
	r.response.Columns = columns
	encoded, err := json.Marshal(columns)
	if err != nil || len(encoded) > 1<<20 {
		return errRawShape
	}
	if r.sink != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return r.sink.Begin(0, columns)
	}
	return nil
}

func (r *duckDBResult) receive(ctx context.Context, chunk rawChunk) error {
	for i := uint64(0); i < chunk.RowCount(); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.response.Truncated && r.sink == nil {
			break
		}
		row, err := chunk.Row(i)
		if err != nil {
			return err
		}
		rendered := make([]*string, len(row))
		for col, value := range row {
			if value.Kind != "null" {
				text := displayRawValue(value, false)
				rendered[col] = &text
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.sink != nil {
			if r.wantsNative {
				if err := adapter.DeliverNativeRow(r.sink, 0, row); err != nil {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			if err := r.sink.Row(0, rendered); err != nil {
				return err
			}
		}
		if !r.response.Truncated {
			r.retain(row, rendered)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if flush, ok := r.sink.(adapter.ResultFlushSink); ok {
		return flush.Flush(0)
	}
	return nil
}

func (r *duckDBResult) retain(row []protocol.NativeValue, rendered []*string) {
	encoded, err := json.Marshal(rendered)
	if err != nil || len(r.response.Rows) == 1000 || r.displayBytes+len(encoded)+1 > 4<<20 ||
		!r.nativeBudget.Append(row, len(r.response.Columns)) {
		r.response.Truncated = true
		return
	}
	r.displayBytes += len(encoded) + 1
	r.response.Rows = append(r.response.Rows, rendered)
	if r.wantsNative {
		r.response.NativeValues = append(r.response.NativeValues, row)
	}
}
