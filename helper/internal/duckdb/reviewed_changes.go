//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

var errReviewedChangeSource = errors.New("The DuckDB table or file changed. Reload the grid and review the edits again.")

type reviewedChangeLease struct {
	source string
	plan   []reviewedStatement
}

func (s *Session) SupportsReviewedChanges() bool {
	return s.conn.Ptr != nil && s.managedWrites && s.managedChangesIdentity != ""
}

// ReviewedChanges runs only on the dedicated managed owner and never accepts
// caller SQL. Ordinary Execute still admits only the bounded read path.
func (s *Session) ReviewedChanges(ctx context.Context, c protocol.Command) protocol.Response {
	return s.reviewedChanges(ctx, c, nil)
}

func (s *Session) reviewedChanges(ctx context.Context, c protocol.Command, loseAck func(reviewedTxCommand) bool) protocol.Response {
	lease := s.changesReview
	s.changesReview = nil
	if s.SupportsRetainedStructureStatus() || !s.SupportsReviewedChanges() {
		return s.failure(ctx, c, "capability", "This DuckDB owner does not support reviewed row changes.", false)
	}
	if !s.sameFile() {
		s.Close()
		return s.failure(ctx, c, "conflict", errReviewedChangeSource.Error(), false)
	}
	r := c.Changes
	if (c.Type != "changes.preview" && c.Type != "changes.apply") || c.SQL != "" || c.Export != nil || len(c.Parameters) != 0 ||
		r == nil || !r.Valid() || r.Columns[0].Engine != "duckdb" {
		return s.failure(ctx, c, "validation", errReviewedWriteInvalid.Error(), false)
	}
	proof, err := s.reviewedGridChangeTable(ctx, r.Schema, r.Table)
	if !s.sameFile() {
		s.Close()
		return s.failure(ctx, c, "conflict", errReviewedChangeSource.Error(), false)
	}
	if err != nil || proof.identity != r.SourceServerIdentity {
		return s.failure(ctx, c, "conflict", errReviewedChangeSource.Error(), false)
	}
	tx, err := s.newReviewedGridTransaction(proof, r)
	if err != nil {
		return s.failure(ctx, c, "validation", err.Error(), false)
	}
	if c.Type == "changes.preview" {
		if ctx.Err() != nil {
			return s.failure(ctx, c, "cancelled", "DuckDB change preview was cancelled.", false)
		}
		s.changesReview = &reviewedChangeLease{proof.identity, tx.plan}
		return previewReviewedChanges(c, tx.plan)
	}
	if lease == nil || lease.source != proof.identity || !slices.EqualFunc(lease.plan, tx.plan, func(a, b reviewedStatement) bool {
		return a.sql == b.sql && a.kind == b.kind && slices.Equal(a.args, b.args)
	}) {
		return s.failure(ctx, c, "policy", "Preview these exact DuckDB changes on this owner before applying them.", false)
	}

	release, err := s.reserveManagedWriter(ctx)
	if err != nil {
		if err == errReviewedChangeSource {
			s.Close()
		}
		return s.failure(ctx, c, "conflict", errReviewedChangeSource.Error(), false)
	}
	defer release()
	tx.loseAck = loseAck
	if err := s.applyReviewedChanges(ctx, tx, proof); err != nil {
		return s.failedReviewedChanges(ctx, c, tx, err)
	}
	if !s.sameFile() {
		s.Close()
	}
	count := len(tx.plan)
	return protocol.Response{Type: "query.result", RequestID: c.RequestID, SessionID: c.SessionID, QueryID: c.QueryID,
		CommandTag: "APPLY", RowCount: int64(count), AppliedChangeCount: &count, SQLCompleted: true,
		Connected: s.conn.Ptr != nil, TransactionStatus: "idle", AcknowledgedTransactionStatus: "idle"}
}

func (s *Session) newReviewedGridTransaction(proof reviewedChangeTable, request *protocol.ChangesRequest) (*reviewedTransaction, error) {
	if proof.typedCount != 0 {
		plan, err := reviewedTypedRowPlan(proof, request)
		if err != nil {
			return nil, err
		}
		return &reviewedTransaction{owner: s.conn, catalog: proof.target.Catalog, plan: plan,
			receipt: reviewedTxReceipt{State: reviewedTxArmed}}, nil
	}
	writes, err := reviewedRowWrites(proof, request)
	if err != nil {
		return nil, err
	}
	return newReviewedTransaction(s.conn, proof.target, writes)
}

func reviewedRowWrites(proof reviewedChangeTable, request *protocol.ChangesRequest) ([]reviewedWrite, error) {
	if len(request.Columns) != 2 || request.Columns[0].Name != proof.columns[0] || request.Columns[1].Name != proof.columns[1] ||
		request.Columns[0].NativeType != "BIGINT" || request.Columns[1].NativeType != "BIGINT" {
		return nil, errReviewedChangeSource
	}
	writes := make([]reviewedWrite, 0, len(request.Changes))
	keys := make(map[int64]struct{}, len(request.Changes))
	for _, change := range request.Changes {
		var keyCell protocol.CellValue
		write := reviewedWrite{Kind: reviewedWriteKind(change.Kind)}
		if write.Kind != reviewedInsert {
			keyCell = change.Original[proof.key]
			before, beforeNull, beforeOK := change.Original[1-proof.key].DuckDBBigInt()
			if !beforeOK {
				return nil, errReviewedWriteInvalid
			}
			write.Before = reviewedNullableInt{Value: before, Null: beforeNull}
		}
		for _, assignment := range change.Values {
			if write.Kind == reviewedInsert && assignment.Column == proof.target.Key {
				keyCell = assignment.Value
				continue
			}
			after, afterNull, afterOK := assignment.Value.DuckDBBigInt()
			if assignment.Column != proof.target.Value || !afterOK {
				return nil, errReviewedWriteInvalid
			}
			write.After = reviewedNullableInt{Value: after, Null: afterNull}
		}
		key, keyNull, keyOK := keyCell.DuckDBBigInt()
		if !keyOK || keyNull {
			return nil, errReviewedWriteInvalid
		}
		if _, duplicate := keys[key]; duplicate {
			return nil, errReviewedWriteInvalid
		}
		keys[key] = struct{}{}
		write.Key = key
		writes = append(writes, write)
	}
	return writes, nil
}

func previewReviewedChanges(c protocol.Command, plan []reviewedStatement) protocol.Response {
	preview := catalogReply(c, []string{"operation", "sql", "parameters"})
	preview.CommandTag = "PREVIEW"
	for index, statement := range plan {
		values := make([]any, len(statement.args))
		for i, value := range statement.args {
			if value.null {
				continue
			}
			switch value.nativeType {
			case "INTEGER", "BIGINT":
				values[i] = json.Number(value.text)
			case "BOOLEAN":
				values[i] = value.text == "true"
			default:
				values[i] = value.text
			}
		}
		encoded, _ := json.Marshal(values)
		operation, sql, bindings := c.Changes.Changes[index].Kind, statement.sql, string(encoded)
		preview.Rows = append(preview.Rows, []*string{&operation, &sql, &bindings})
	}
	preview.RowCount, preview.DisplayedRowCount = int64(len(plan)), len(plan)
	return preview
}

func (s *Session) applyReviewedChanges(ctx context.Context, tx *reviewedTransaction, reviewed reviewedChangeTable) error {
	if err := tx.Begin(ctx); err != nil {
		return err
	}
	locked, err := s.reviewedGridChangeTable(ctx, reviewed.target.Schema, reviewed.target.Table)
	if err != nil {
		return err
	}
	if locked != reviewed {
		return errReviewedChangeSource
	}
	for range tx.plan {
		if !s.sameFile() {
			return errReviewedChangeSource
		}
		if err := tx.ApplyNext(ctx); err != nil {
			return err
		}
	}
	if !s.sameFile() {
		return errReviewedChangeSource
	}
	return tx.Commit(ctx)
}

func (s *Session) failedReviewedChanges(ctx context.Context, c protocol.Command, tx *reviewedTransaction, cause error) protocol.Response {
	receipt := tx.Status()
	if receipt.State == reviewedTxActive || receipt.State == reviewedTxRollbackOnly {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = tx.Rollback(cleanup)
		cancel()
		receipt = tx.Status()
	}
	started := false
	conflict := errors.Is(cause, errReviewedWriteCount) || errors.Is(cause, errReviewedChangeSource) || errors.Is(cause, errReviewedChangeShape)
	for _, step := range receipt.Steps {
		started = started || step.Dispatched
		conflict = conflict || step.ErrorType == db.ErrorTypeTransaction || step.ErrorType == db.ErrorTypeConstraint
	}
	if receipt.RetireOwner || !s.sameFile() {
		s.Close()
	}
	if receipt.State == reviewedTxUnknown {
		failure := protocol.ErrorResponse(c, "connection", "DuckDB did not confirm the requested outcome. Check the database before applying again.")
		failure.OutcomeUnknown = true
		return failure
	}
	if conflict {
		return s.failure(ctx, c, "conflict", "A DuckDB row or its source changed. No changes were committed.", started)
	}
	if errors.Is(cause, errReviewedWriteCancel) {
		return s.failure(ctx, c, "cancelled", "DuckDB change apply was cancelled. No changes were committed.", started)
	}
	return s.failure(ctx, c, "sql", "DuckDB could not apply the reviewed changes. No changes were committed.", started)
}
