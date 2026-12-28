package datatransfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"dbeer/helper/internal/protocol"
)

type transferPairKey struct{}

type transferPair struct {
	target  string
	recheck func() error
}

func DuckDBTransferDestination(ctx context.Context) string {
	pair, _ := ctx.Value(transferPairKey{}).(transferPair)
	return pair.target
}

func RecheckDuckDBTransferPair(ctx context.Context) error {
	pair, ok := ctx.Value(transferPairKey{}).(transferPair)
	if !ok {
		return nil
	}
	if pair.recheck == nil {
		return ErrChanged
	}
	return pair.recheck()
}

func validPairColumns(source, mapped []protocol.TransferColumn, appendRows bool) bool {
	if len(source) != len(mapped) || len(source) == 0 || len(source) > protocol.MaxDuckDBTransferTargetColumns {
		return false
	}
	for i, column := range source {
		if column.SourceIndex != i || !column.ValidDuckDBTarget() {
			return false
		}
		if appendRows {
			column.DuckDBInteger32 = false // verified against the native inventory separately
		}
		if mapped[i] != column {
			return false
		}
	}
	return true
}

// Keep the verified read-only owner open until the target transaction
// settles. Reject every difference from the immutable, ordered row stream,
// then recheck the complete file pair immediately before COMMIT.
func (m *Manager) reopenPair(ctx context.Context, p *plan) (context.Context, func(), error) {
	pair := transferPair{target: p.target.Connection.DuckDB.Path}
	sourceCtx := context.WithValue(ctx, transferPairKey{}, pair)
	endpoint := *p.duckDBSource
	session, source, err := m.openSource(sourceCtx, endpoint)
	if err != nil {
		return ctx, nil, err
	}
	closeSource := func() { session.Close() }
	hash := sha256.New()
	rows := int64(0)
	capture, err := source.TransferCapture(sourceCtx, endpoint.Schema, endpoint.Table, p.sourceDigest, func(row []protocol.CellValue) error {
		if rows >= p.rows || len(row) != len(p.columns) {
			return ErrChanged
		}
		mapped, _, err := MapRow(row, p.columns, "duckdb")
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(mapped)
		if err != nil || len(encoded) > protocol.MaxDuckDBTransferTargetBytes {
			return ErrChanged
		}
		hash.Write(encoded)
		hash.Write([]byte{'\n'})
		rows++
		return nil
	})
	if err != nil || capture.Digest != p.sourceDigest || !validPairColumns(capture.Columns, p.columns, p.appendRows) ||
		rows != p.rows || hex.EncodeToString(hash.Sum(nil)) != p.contentDigest {
		closeSource()
		if ctx.Err() != nil {
			return ctx, nil, ctx.Err()
		}
		return ctx, nil, ErrChanged
	}
	pair.recheck = func() error {
		description, err := source.TransferDescribe(sourceCtx, endpoint.Schema, endpoint.Table)
		if err != nil || description.Digest != p.sourceDigest {
			return ErrChanged
		}
		return nil
	}
	if err := pair.recheck(); err != nil {
		closeSource()
		return ctx, nil, err
	}
	return context.WithValue(ctx, transferPairKey{}, pair), closeSource, nil
}
