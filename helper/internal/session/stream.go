package session

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/exportfile"
	"dbeer/helper/internal/protocol"
)

const displayRows = 1000
const displayBytes = 8 * 1024 * 1024
const chunkTarget = 64 * 1024

type creditState struct {
	owner    *owner
	command  protocol.Command
	mu       sync.Mutex
	sequence int
	expected int
	credit   chan struct{}
}

func newCreditState(owner *owner, command protocol.Command) *creditState {
	return &creditState{owner: owner, command: command, credit: make(chan struct{}, 1)}
}

func (state *creditState) ack(sequence int) bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	if sequence < 1 || sequence > state.sequence {
		return false
	}
	if sequence != state.expected {
		return true
	} // stale ACK never grants credit twice.
	state.expected = 0
	select {
	case state.credit <- struct{}{}:
	default:
	}
	return true
}

func (state *creditState) send(ctx context.Context, index int, columns []protocol.Column, rows [][]*string, native ...[][]protocol.NativeValue) (bool, error) {
	state.mu.Lock()
	state.sequence++
	sequence := state.sequence
	state.expected = sequence
	state.mu.Unlock()
	response := protocol.Response{Type: "query.chunk", RequestID: state.command.RequestID, SessionID: state.command.SessionID, QueryID: state.command.QueryID, Sequence: sequence, ResultIndex: index, Columns: columns, Rows: rows}
	if state.command.ResultValues == protocol.NativeResultValuesFormat {
		response.NativeValues = [][]protocol.NativeValue{}
		if len(native) > 0 {
			response.NativeValues = native[0]
		}
	}
	select {
	case state.owner.manager.events <- event{sessionID: state.owner.id, response: response}:
	case <-ctx.Done():
		return false, ctx.Err()
	case <-state.owner.manager.stop:
		return false, context.Canceled
	}
	select {
	case <-state.credit:
		return true, nil
	case <-ctx.Done():
		return true, ctx.Err()
	case <-state.owner.manager.stop:
		return true, context.Canceled
	}
}

type streamSet struct {
	nativeBatch   [][]protocol.NativeValue
	nativeBudget  protocol.NativeMatrixBudget
	sourceWidth   int
	nativeDropped bool
	sqliteValues  [][]protocol.SQLiteValue
	columns       []protocol.Column
	summary       protocol.ResultSet
	batch         [][]*string
	batchBytes    int
	sent          int
	seen          int64
	dropped       bool
	ended         bool
}

type streamSink struct {
	pendingNative   []protocol.NativeValue
	nativeRequested bool
	pendingSQLite   []protocol.SQLiteValue
	ctx             context.Context
	credit          *creditState
	sets            []*streamSet
	bytes           int
	rows            int
	err             error
}

func (sink *streamSink) Begin(index int, columns []protocol.Column) error {
	if sink.err != nil {
		return sink.err
	}
	if index != len(sink.sets) || index >= 1024 {
		sink.err = errors.New("Invalid result sequence.")
		return sink.err
	}
	encoded, _ := json.Marshal(columns)
	set := &streamSet{columns: append([]protocol.Column{}, columns...), sourceWidth: len(columns)}
	if sink.bytes+len(encoded)+1024 > displayBytes {
		set.columns = []protocol.Column{}
		set.dropped = true
	} else {
		sink.bytes += len(encoded) + 1024
	}
	sink.sets = append(sink.sets, set)
	_, sink.err = sink.credit.send(sink.ctx, index, set.columns, nil)
	return sink.err
}

func (sink *streamSink) NativeRow(index int, row []protocol.NativeValue) error {
	if !sink.nativeRequested || sink.pendingNative != nil || index < 0 || index >= len(sink.sets) || !protocol.NativeMatrixValid([][]protocol.NativeValue{row}, 1, sink.sets[index].sourceWidth) {
		sink.err = errors.New("Invalid native result sequence.")
		return sink.err
	}
	sink.pendingNative = row
	return nil
}

func (sink *streamSink) SQLiteRow(index int, row []protocol.SQLiteValue) error {
	sink.pendingSQLite = row
	return nil
}

func (sink *streamSink) Row(index int, row []*string) error {
	native := sink.pendingNative
	sink.pendingNative = nil
	typed := sink.pendingSQLite
	sink.pendingSQLite = nil
	if index < 0 || index >= len(sink.sets) {
		return errors.New("Invalid result sequence.")
	}
	set := sink.sets[index]
	if sink.nativeRequested != (native != nil) {
		sink.err = errors.New("Missing native result row.")
		return sink.err
	}
	set.seen++
	if sink.err != nil {
		return sink.err
	}
	if set.dropped || sink.rows >= displayRows {
		set.dropped = true
		return nil
	}
	encoded, _ := json.Marshal(row)
	typedBytes := 0
	nativeBytes := 0
	if typed != nil {
		b, _ := json.Marshal(typed)
		typedBytes = len(b) + 1
	}
	if native != nil {
		encoded, err := json.Marshal(native)
		if err != nil {
			return err
		}
		nativeBytes = len(encoded) + 1
		typedBytes += nativeBytes
		if !set.nativeBudget.Append(native, set.sourceWidth) {
			set.dropped, set.nativeDropped = true, true
			return nil
		}
	}
	if sink.bytes+len(encoded)+typedBytes+1 > displayBytes {
		set.dropped = true
		return nil
	}
	if set.batchBytes+len(encoded)+nativeBytes > chunkTarget && len(set.batch) > 0 {
		if err := sink.Flush(index); err != nil {
			return err
		}
	}
	if typed != nil {
		set.sqliteValues = append(set.sqliteValues, typed)
	}
	if native != nil {
		set.nativeBatch = append(set.nativeBatch, native)
	}
	set.batch = append(set.batch, row)
	set.batchBytes += len(encoded) + nativeBytes + 1
	sink.bytes += len(encoded) + typedBytes + 1
	sink.rows++
	if set.batchBytes >= chunkTarget {
		return sink.Flush(index)
	}
	return nil
}

func (sink *streamSink) Flush(index int) error {
	set := sink.sets[index]
	if len(set.batch) == 0 {
		return sink.err
	}
	queued, err := sink.credit.send(sink.ctx, index, nil, set.batch, set.nativeBatch)
	if queued {
		set.sent += len(set.batch)
	} else {
		set.dropped = true
	}
	set.batch = nil
	set.nativeBatch = nil
	set.batchBytes = 0
	if err != nil {
		sink.err = err
	}
	return err
}

func (sink *streamSink) End(index int, summary protocol.ResultSet) error {
	if index < 0 || index >= len(sink.sets) {
		return errors.New("Invalid result sequence.")
	}
	set := sink.sets[index]
	err := sink.Flush(index)
	set.ended = true
	set.summary = summary
	set.summary.NativeValues = nil
	set.summary.Columns, set.summary.Rows = set.columns, nil
	set.summary.DisplayedRowCount = set.sent
	set.summary.SQLiteValues = nil
	if len(set.sqliteValues) >= set.sent && set.sqliteValues != nil {
		set.summary.SQLiteValues = set.sqliteValues[:set.sent]
	} else if set.sent == 0 && summary.SQLiteValues != nil {
		set.summary.SQLiteValues = [][]protocol.SQLiteValue{}
	}
	if len(summary.StorageTokens) >= set.sent {
		set.summary.StorageTokens = append([]string(nil), summary.StorageTokens[:set.sent]...)
		encoded, _ := json.Marshal(set.summary.StorageTokens)
		if sink.bytes+len(encoded) <= displayBytes {
			sink.bytes += len(encoded)
		} else {
			// Rows already acknowledged by the client cannot be retracted.
			// Omit evidence rather than exceeding the frame/display budget;
			// Apply retains its safe refusal when required evidence is absent.
			set.summary.StorageTokens = nil
		}
	} else {
		set.summary.StorageTokens = nil
	}
	if set.summary.Source != nil {
		encoded, _ := json.Marshal(set.summary.Source)
		if len(set.columns) != len(summary.Columns) || sink.bytes+len(encoded) > displayBytes {
			set.summary.Source = nil
		} else {
			sink.bytes += len(encoded)
		}
	}
	set.summary.Truncated = summary.Truncated && strings.Contains(summary.DisplayNotice, "Cassandra") || set.dropped || int64(set.sent) < set.seen
	if summary.Truncated && !set.summary.Truncated {
		set.summary.DisplayNotice = strings.TrimSpace(strings.ReplaceAll(set.summary.DisplayNotice, "Result display is limited to 1000 rows and 8 MiB. The command completed in full.", ""))
	}
	if set.summary.Truncated && !strings.Contains(set.summary.DisplayNotice, "Cassandra") {
		set.summary.DisplayNotice = "Result display is limited to 1000 rows and 8 MiB. The command completed in full."
	}
	if set.nativeDropped {
		set.summary.DisplayNotice += " Typed result evidence is limited to 4 MiB."
	}
	return err
}

func (sink *streamSink) finish(response protocol.Response) protocol.Response {
	response.NativeValues = nil
	response.Streamed = true
	response.ResultSets = []protocol.ResultSet{}
	first := true
	for _, set := range sink.sets {
		if !set.ended {
			break
		}
		if first && (len(set.columns) > 0 || len(sink.sets) == 1) {
			notice := response.DisplayNotice
			if !set.summary.Truncated {
				notice = strings.TrimSpace(strings.ReplaceAll(notice, "Result display is limited to 1000 rows and 8 MiB. The command completed in full.", ""))
			}
			if notice != "" && !strings.Contains(set.summary.DisplayNotice, notice) {
				set.summary.DisplayNotice = strings.TrimSpace(set.summary.DisplayNotice + " " + notice)
			}
			response.DisplayedRowCount = set.summary.DisplayedRowCount
			if response.TransactionStatus == "unsupported" {
				response.Truncated = response.Truncated || set.summary.Truncated
			} else {
				response.Truncated = set.summary.Truncated
			}
			response.DisplayNotice = set.summary.DisplayNotice
			response.NextCursor = set.summary.NextCursor
			response.AffectedRowCountKnown = set.summary.AffectedRowCountKnown
			response.SQLiteValues = set.summary.SQLiteValues
			response.StorageTokens = set.summary.StorageTokens
			response.Source = set.summary.Source
			first = false
		}
		response.ResultSets = append(response.ResultSets, set.summary)
	}
	response.Columns, response.Rows = nil, nil
	return response
}

type fanoutSink []adapter.ResultSink

func (sinks fanoutSink) NativeRow(index int, row []protocol.NativeValue) error {
	var first error
	for _, sink := range sinks {
		if err := adapter.DeliverNativeRow(sink, index, row); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (sinks fanoutSink) Begin(index int, columns []protocol.Column) error {
	var first error
	for _, sink := range sinks {
		if err := sink.Begin(index, columns); err != nil && first == nil {
			first = err
		}
	}
	return first
}
func (sinks fanoutSink) SQLiteRow(index int, row []protocol.SQLiteValue) error {
	var first error
	for _, sink := range sinks {
		if typed, ok := sink.(interface {
			SQLiteRow(int, []protocol.SQLiteValue) error
		}); ok {
			if err := typed.SQLiteRow(index, row); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

func (sinks fanoutSink) Row(index int, row []*string) error {
	var first error
	for _, sink := range sinks {
		if err := sink.Row(index, row); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (sinks fanoutSink) Flush(index int) error {
	for _, sink := range sinks {
		if flush, ok := sink.(adapter.ResultFlushSink); ok {
			if err := flush.Flush(index); err != nil {
				return err
			}
		}
	}
	return nil
}

func (sinks fanoutSink) End(index int, summary protocol.ResultSet) error {
	var first error
	for _, sink := range sinks {
		if err := sink.End(index, summary); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Full export progress has no display budget and grants no stream credit or completion.
// The bounded manager event queue provides backpressure; counts contain no SQL or values.
type exportProgressSink struct {
	ctx    context.Context
	credit *creditState
	rows   int64
}

func (sink *exportProgressSink) send(index int) error {
	sink.credit.mu.Lock()
	sink.credit.sequence++
	sequence := sink.credit.sequence
	sink.credit.expected = sequence
	sink.credit.mu.Unlock()
	response := protocol.Response{Sequence: sequence, Type: "query.progress", RequestID: sink.credit.command.RequestID, SessionID: sink.credit.command.SessionID, QueryID: sink.credit.command.QueryID, ResultIndex: index, RowCount: sink.rows}
	select {
	case sink.credit.owner.manager.events <- event{sessionID: sink.credit.owner.id, response: response}:
	case <-sink.ctx.Done():
		return sink.ctx.Err()
	case <-sink.credit.owner.manager.stop:
		return context.Canceled
	}
	select {
	case <-sink.credit.credit:
		return nil
	case <-sink.ctx.Done():
		return sink.ctx.Err()
	case <-sink.credit.owner.manager.stop:
		return context.Canceled
	}
}
func (sink *exportProgressSink) Begin(index int, columns []protocol.Column) error { return nil }
func (sink *exportProgressSink) Row(index int, row []*string) error {
	sink.rows++
	if sink.rows%4096 == 0 {
		return sink.send(index)
	}
	return nil
}
func (sink *exportProgressSink) End(index int, summary protocol.ResultSet) error {
	return sink.send(index)
}

func runExecution(ctx context.Context, physical adapter.Session, command protocol.Command, credit *creditState) protocol.Response {
	if ctx.Err() != nil {
		category, message := "cancelled", "Execution was cancelled before it started."
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			category, message = "timeout", "Execution timed out before it started."
		}
		failure := rejectedCommand(command, category, message)
		failure.Connected, failure.TransactionStatus = true, physical.TransactionStatus()
		return failure
	}
	if command.Type == "catalog" {
		if catalog, ok := physical.(adapter.DuckDBCatalogSession); ok {
			return catalog.Catalog(ctx, command)
		}
	}
	if command.Type == "command.execute" {
		return runNativeCommand(ctx, physical, command)
	}
	if command.Type == "explain.run" {
		if explain, ok := physical.(adapter.ExplainSession); ok {
			return explain.ExecuteExplain(ctx, command)
		}
		failure := rejectedCommand(command, "capability", "Visual Explain is unavailable for this adapter.")
		failure.Connected = true
		failure.TransactionStatus = physical.TransactionStatus()
		return failure
	}
	if !command.Stream && command.Export == nil {
		return physical.Execute(ctx, command)
	}
	streaming, ok := physical.(adapter.StreamingSession)
	if !ok {
		if command.Export == nil {
			return physical.Execute(ctx, command)
		}
		failure := protocol.ErrorResponse(command, "export", "This database adapter cannot export complete executions.")
		failure.Connected, failure.TransactionStatus = true, physical.TransactionStatus()
		failure.SQLNotExecuted, failure.ExportPublication = true, "notPublished"
		return failure
	}
	var sinks fanoutSink
	var display *streamSink
	if command.Stream {
		display = &streamSink{ctx: ctx, credit: credit, nativeRequested: command.ResultValues == protocol.NativeResultValuesFormat}
		sinks = append(sinks, display)
	}
	var file *exportfile.Writer
	anchored := command.Export != nil && duckDBRunToFileSupported(physical)
	parquet := command.Export != nil && command.Export.Format == "parquet"
	if command.Export != nil && !parquet {
		var err error
		if anchored {
			file, err = exportfile.NewDuckDBRunToFile(*command.Export)
		} else {
			file, err = exportfile.NewWithNative(*command.Export, command.ResultValues == protocol.NativeResultValuesFormat)
		}
		if err != nil {
			failure := protocol.ErrorResponse(command, "export", "The export file could not be created. SQL was not executed.")
			failure.Connected, failure.TransactionStatus = true, physical.TransactionStatus()
			failure.SQLNotExecuted, failure.ExportPublication = true, "notPublished"
			return failure
		}
		defer file.Abort()
		stopCleanup := file.CancelOn(ctx)
		defer stopCleanup()
		sinks = append(sinks, file)
	}
	if command.Export != nil && command.Stream {
		sinks = append(sinks, &exportProgressSink{ctx: ctx, credit: credit})
	}
	var response protocol.Response
	if parquet {
		export, supported := physical.(duckDBParquetExporter)
		if !supported || !duckDBExportSupported(physical, *command.Export) {
			response = rejectedCommand(command, "capability", "This Parquet export requires an ordinary read-only DuckDB owner.")
			response.Connected, response.TransactionStatus = true, physical.TransactionStatus()
			response.ExportPublication = "notPublished"
		} else {
			response = export.ExecuteToParquet(ctx, command, sinks)
		}
	} else {
		response = streaming.ExecuteWithSink(ctx, command, sinks)
	}
	if anchored && file != nil && response.Type == "error" {
		if response.SQLNotExecuted || response.SQLCompleted {
			response.ExportPublication = "notPublished"
		}
		if errors.Is(file.Failure(), exportfile.ErrNullCollision) {
			response.Category, response.Message = "export", exportfile.ErrNullCollision.Error()
		}
	}
	if file != nil && response.Type == "query.result" {
		if anchored && file.RowCount() != response.RowCount {
			failure := protocol.ErrorResponse(command, "export", "SQL completed, but the export row count could not be verified. No final file was saved.")
			failure.Connected, failure.TransactionStatus = true, response.TransactionStatus
			failure.SQLCompleted, failure.ExportPublication = true, "notPublished"
			response = failure
		} else if ctx.Err() != nil {
			failure := protocol.ErrorResponse(command, "cancelled", "Export was cancelled; no final file was saved. SQL completion was confirmed.")
			failure.Connected, failure.TransactionStatus = true, response.TransactionStatus
			failure.SQLCompleted, failure.ExportPublication = true, "notPublished"
			response = failure
		} else if err := file.CommitContext(ctx); err != nil {
			failure := protocol.ErrorResponse(command, "export", "SQL completed, but export failed. No final file was saved. "+err.Error())
			if errors.Is(err, exportfile.ErrCancelled) || ctx.Err() != nil {
				failure.Category, failure.Message = "cancelled", "Export was cancelled; no final file was saved. SQL completion was confirmed."
			}
			failure.Connected, failure.TransactionStatus = true, response.TransactionStatus
			failure.SQLCompleted, failure.ExportPublication = true, "notPublished"
			if errors.Is(err, exportfile.ErrPublicationUnknown) {
				failure.ExportPublication = "unknown"
				failure.Message = "SQL completed, but file publication could not be verified. Inspect the destination. Do not rerun SQL to recover the save."
			}
			failure.ResultSets = response.ResultSets
			response = failure
		} else {
			response.ExportPath, response.ExportFormat, response.ExportRowCount = command.Export.Path, command.Export.Format, file.RowCount()
		}
	}
	if display != nil {
		if display.err != nil && response.Type == "query.result" {
			failure := protocol.ErrorResponse(command, "result", "SQL completed, but its result could not be delivered losslessly. Do not rerun the operation to recover the result.")
			failure.Connected, failure.TransactionStatus, failure.SQLCompleted = true, response.TransactionStatus, true
			response = failure
		}
		response = display.finish(response)
	}
	return response
}
