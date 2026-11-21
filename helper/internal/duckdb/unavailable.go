//go:build !cgo || !darwin || !arm64

package duckdb

import (
	"context"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
)

func Available() bool { return false }

func Open(context.Context, protocol.Connection) (adapter.Session, error) {
	return nil, &adapter.ConnectionError{Category: "capability", Message: "DuckDB is unavailable in this helper build."}
}
