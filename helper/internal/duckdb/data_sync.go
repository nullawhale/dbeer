//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash"
	"reflect"
	"time"

	"dbeer/helper/internal/protocol"
	tc "dbeer/helper/internal/tablecapture"
)

type comparisonWitness struct {
	main, wal  transferFileRevision
	descriptor tc.Descriptor
	relation   catalogRelation
}

func (s *Session) comparisonUnchanged(w comparisonWitness) bool {
	main, wal, err := s.transferRevision()
	if err != nil || main != w.main || wal != w.wal {
		return false
	}
	sidecar, err := transferRevision(s.resolved+backupCheckpoint, true)
	return err == nil && sidecar == (transferFileRevision{})
}

// Reproduce the exact canonical rows.jsonl byte stream used by tablecapture.
// Full physical column order and the entire native PK order are mandatory.
type comparisonDigest struct{ hash.Hash }

func (digest comparisonDigest) Row(values []*string) error {
	encoded, err := json.Marshal(values)
	if err != nil || len(encoded) > tc.MaxRowBytes {
		return tc.ErrUnsupported
	}
	digest.Write(encoded)
	digest.Write([]byte{'\n'})
	return nil
}

func (s *Session) verifyComparisonRows(ctx context.Context, w comparisonWitness, expected tc.Outcome) error {
	d := w.descriptor
	spec := tc.Spec{Table: d.Table, DescriptorDigest: d.Digest, ReadLimit: max(1, int(expected.StoredRows))}
	for _, c := range d.Columns {
		spec.Columns = append(spec.Columns, c.Name)
		if c.PrimaryKey > 0 {
			spec.Keys = append(spec.Keys, "")
		}
	}
	for _, c := range d.Columns {
		if c.PrimaryKey > len(spec.Keys) {
			return tc.ErrUnsupported
		}
		if c.PrimaryKey > 0 {
			spec.Keys[c.PrimaryKey-1] = c.Name
		}
	}
	var out tc.Outcome
	digest := comparisonDigest{sha256.New()}
	if err := s.readComparisonRows(ctx, d, w.relation, spec, comparisonReviewed, digest, &out); err != nil {
		return err
	}
	if out.ObservedAtLeast != expected.StoredRows || out.StoredRows != expected.StoredRows ||
		hex.EncodeToString(digest.Sum(nil)) != expected.CaptureDigest {
		return tc.ErrChanged
	}
	return nil
}

func (s *Session) comparisonSnapshot(ctx context.Context, expected tc.Outcome, target bool) (w comparisonWitness, err error) {
	if expected.Engine != "duckdb" || !expected.FullOriginals || expected.ExcludedColumns != 0 || len(expected.PartialReasons) != 0 ||
		expected.ObservedAtLeast != expected.StoredRows || expected.StoredRows < 0 || expected.StoredRows > 100000 || !expected.Table.Valid() {
		return w, tc.ErrUnsupported
	}
	err = s.withTableReadSnapshot(ctx, func(main, wal transferFileRevision) error {
		if target && wal != (transferFileRevision{}) {
			return tc.ErrChanged
		}
		d, relation, e := s.describeScalarComparisonTable(ctx, expected.Table, main, wal, comparisonReviewed)
		if e != nil || d.Digest != expected.DescriptorDigest || len(d.Columns) > protocol.MaxDuckDBChangeColumns {
			return tc.ErrChanged
		}
		w = comparisonWitness{main, wal, d, relation}
		return s.verifyComparisonRows(ctx, w, expected)
	})
	return w, err
}

func (s *Session) comparisonPlan(ctx context.Context, w comparisonWitness, request *protocol.ChangesRequest) (*reviewedTransaction, error) {
	table := w.descriptor.Table
	if request.Table != table.Name || request.Schema != table.Schema || request.SourceServerIdentity != w.descriptor.Digest {
		return nil, tc.ErrChanged
	}
	proof, err := s.readTypedFacts(ctx, table.Schema, table.Name, reviewedTypedChangeShape+reviewedTypedPlainConstraints+reviewedBigintNoForeignReferencesFilter, true, nil)
	if err != nil || proof.target.Catalog != w.relation.database || proof.typedCount != len(w.descriptor.Columns) {
		return nil, tc.ErrUnsupported
	}
	for i, c := range w.descriptor.Columns {
		if proof.typedColumns[i] != (reviewedGridColumn{name: c.Name, nativeType: c.NativeType, nullable: c.Nullable, primaryKey: c.PrimaryKey}) {
			return nil, tc.ErrChanged
		}
	}
	return s.newReviewedGridTransaction(proof, request)
}

func (s *Session) ReviewDuckDBData(ctx context.Context, op protocol.DuckDBDataOperation) (unknown bool, err error) {
	return s.reviewDuckDBData(ctx, op, nil)
}

func (s *Session) reviewDuckDBData(ctx context.Context, op protocol.DuckDBDataOperation, loseAck func(reviewedTxCommand) bool) (unknown bool, err error) {
	c := op.Destination
	if !s.transferSourceVerified || s.managedWrites || !TypedReviewedRowsAvailable() || !op.Changes.Valid() || op.Changes.DuckDBDefaults || op.Changes.Columns[0].Engine != "duckdb" ||
		!c.Valid() || c.DatabaseEngine() != "duckdb" || !c.DuckDB.ReviewedWrites || c.Policy == nil || c.Policy.ReadOnly ||
		c.SessionPurpose != "" || c.DuckDBFileIdentity != nil {
		return false, tc.ErrInvalid
	}
	src, err := s.comparisonSnapshot(ctx, op.Source, false)
	if err != nil {
		return false, err
	}
	path, identity, err := inspectFile(c.DuckDB.Path)
	if err != nil || identity == s.identity || path == s.resolved || path == s.resolved+".wal" || path+".wal" == s.resolved {
		return false, tc.ErrChanged
	}
	physical, err := OpenTransferSource(ctx, c.DuckDBComparisonReader())
	if err != nil {
		return false, err
	}
	reader := physical.(*Session)
	dst, err := reader.comparisonSnapshot(ctx, op.Target, true)
	if err == nil && reader.identity != s.identity && reflect.DeepEqual(src.descriptor.Columns, dst.descriptor.Columns) {
		_, err = reader.comparisonPlan(ctx, dst, &op.Changes)
	} else {
		err = tc.ErrChanged
	}
	reader.Close()
	if err != nil {
		return false, err
	}
	if !s.comparisonUnchanged(src) || !reader.comparisonUnchanged(dst) {
		return false, tc.ErrChanged
	}
	if !op.Apply {
		return false, ctx.Err()
	}

	// Only a confirmed request may switch to a new, attested managed owner.
	// Preflight required a clean destination so there is no WAL to replay.
	writable, err := OpenTransferTarget(ctx, c, false)
	if err != nil {
		return false, err
	}
	target := writable.(*transferTarget).Session
	defer target.Close()
	release, err := target.reserveManagedWriter(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	current := func() bool { return s.comparisonUnchanged(src) && target.comparisonUnchanged(dst) }
	if !current() || !target.SupportsDuckDBReviewedTypedRows() {
		return false, tc.ErrChanged
	}
	tx, err := target.comparisonPlan(ctx, dst, &op.Changes)
	if err != nil {
		return false, err
	}
	tx.loseAck = loseAck
	defer func() {
		if state := tx.Status().State; state == reviewedTxActive || state == reviewedTxRollbackOnly {
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if tx.Rollback(cleanup) != nil {
				unknown = true
			}
		}
		if tx.Status().State == reviewedTxUnknown {
			unknown = true
		}
		if unknown {
			target.Close()
		}
	}()
	if err = tx.Begin(ctx); err != nil {
		return false, err
	}
	d, _, err := target.describeScalarComparisonTable(ctx, op.Target.Table, dst.main, dst.wal, comparisonReviewed)
	if err != nil || d.Digest != dst.descriptor.Digest {
		return false, tc.ErrChanged
	}
	locked, err := target.comparisonPlan(ctx, dst, &op.Changes)
	if err != nil || !reflect.DeepEqual(locked.plan, tx.plan) {
		return false, tc.ErrChanged
	}
	if err = target.verifyComparisonRows(ctx, dst, op.Target); err != nil {
		return false, err
	}
	for range tx.plan {
		if !current() {
			return false, tc.ErrChanged
		}
		if err = tx.ApplyNext(ctx); err != nil {
			return false, err
		}
	}
	// The guarded changes must converge on the complete, originally captured
	// source, including unmoved rows and all NULL, empty and binary values.
	if err = target.verifyComparisonRows(ctx, dst, op.Source); err != nil {
		return false, err
	}
	if !current() {
		return false, tc.ErrChanged
	}
	if err = tx.Commit(ctx); err != nil {
		return false, err
	}
	if !target.sameFile() || !s.comparisonUnchanged(src) {
		return true, tc.ErrChanged
	}
	return false, nil
}
