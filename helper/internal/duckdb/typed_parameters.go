//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"strconv"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/queryparams"
	"dbeer/helper/internal/safety"
	db "github.com/duckdb/duckdb-go-bindings"
)

// Only immutable ownership properties are read here. The Manager can gate a
// queued request while the original owner is still processing another one.
func (s *Session) SupportsDuckDBTypedParameters() bool {
	return !s.managedWrites && !s.agentIdentityVerified && !s.transferSourceVerified && !s.valueSearch && s.schemaWatch == nil
}

func runRawTypedRead(ctx context.Context, conn db.Connection, sql string, parameters []protocol.QueryParameter,
	callbacks rawReadCallbacks) (rawReadReceipt, error) {
	if len(sql) > 1<<20 {
		return rawReadReceipt{}, errRawAdmission
	}
	bound, err := queryparams.Bind("duckdb", sql, parameters)
	if err != nil {
		return rawReadReceipt{}, errRawAdmission
	}
	statements := safety.Classify("duckdb", bound.AssessmentSQL)
	if len(statements) != 1 || statements[0].Kind != safety.Read {
		return rawReadReceipt{}, errRawAdmission
	}
	return runRawBoundSelect(ctx, conn, bound.SQL, callbacks, func(stmt db.PreparedStatement) bool {
		return bindTypedParameters(stmt, bound.Parameters)
	})
}

// Slots are numbered by the compiler and verified against the native parser.
// The generated built-in casts supply exact type metadata even for SQL NULL.
func bindTypedParameters(stmt db.PreparedStatement, parameters []protocol.QueryParameter) bool {
	if db.NParams(stmt) != db.IdxT(len(parameters)) {
		return false
	}
	for i, parameter := range parameters {
		index := db.IdxT(i + 1)
		if db.ParameterName(stmt, index) != strconv.Itoa(i+1) || db.ParamType(stmt, index) != typedParameterType(parameter.Type) {
			return false
		}
		var state db.State
		switch {
		case parameter.Value == nil:
			state = db.BindNull(stmt, index)
		case parameter.Type == "integer":
			value, err := strconv.ParseInt(*parameter.Value, 10, 64)
			if err != nil {
				return false
			}
			state = db.BindInt64(stmt, index, value)
		case parameter.Type == "boolean":
			state = db.BindBoolean(stmt, index, *parameter.Value == "true")
		default:
			value := *parameter.Value
			state = db.BindVarcharLength(stmt, index, value, db.IdxT(len(value)))
		}
		if state != db.StateSuccess {
			return false
		}
	}
	return true
}

func typedParameterType(kind string) db.Type {
	switch kind {
	case "text":
		return db.TypeVarchar
	case "integer":
		return db.TypeBigInt
	case "decimal":
		return db.TypeDecimal
	case "boolean":
		return db.TypeBoolean
	case "date":
		return db.TypeDate
	case "timestamp":
		return db.TypeTimestamp
	default:
		return db.TypeInvalid
	}
}
