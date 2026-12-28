//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"strconv"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/queryparams"
	"dbeer/helper/internal/safety"
	db "github.com/duckdb/duckdb-go-bindings"
	"github.com/google/uuid"
)

// Only immutable ownership properties are read here. The Manager can gate a
// queued request while the original owner is still processing another one.
func (s *Session) SupportsDuckDBTypedParameters() bool {
	return !s.managedWrites && !s.agentIdentityVerified && !s.transferSourceVerified && !s.valueSearch && s.schemaWatch == nil
}

func (s *Session) SupportsDuckDBScalarParameters() bool {
	return s.scalarParameters && s.SupportsDuckDBTypedParameters()
}

func (s *Session) admitsTypedParameters(parameters []protocol.QueryParameter) bool {
	return s.SupportsDuckDBTypedParameters() && (s.scalarParameters || !protocol.NeedsDuckDBScalarParameters(parameters))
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
		case parameter.Type == "duckdbTinyInt", parameter.Type == "duckdbSmallInt", parameter.Type == "duckdbInt32":
			width := map[string]int{"duckdbTinyInt": 8, "duckdbSmallInt": 16, "duckdbInt32": 32}[parameter.Type]
			value, err := strconv.ParseInt(*parameter.Value, 10, width)
			if err != nil {
				return false
			}
			switch width {
			case 8:
				state = db.BindInt8(stmt, index, int8(value))
			case 16:
				state = db.BindInt16(stmt, index, int16(value))
			default:
				state = db.BindInt32(stmt, index, int32(value))
			}
		case parameter.Type == "duckdbInterval":
			months, days, micros, ok := protocol.DuckDBIntervalParameter(*parameter.Value)
			if !ok {
				return false
			}
			state = db.BindInterval(stmt, index, db.NewInterval(months, days, micros))
		case parameter.Type == "duckdbTimeTZ", parameter.Type == "duckdbTimestampTZ":
			micros, offset, ok := protocol.DuckDBZonedParameter(parameter.Type, *parameter.Value)
			if !ok {
				return false
			}
			if parameter.Type == "duckdbTimeTZ" {
				value := db.CreateTimeTZValue(db.CreateTimeTZ(micros, offset))
				state = db.BindValue(stmt, index, value)
				db.DestroyValue(&value)
			} else {
				state = db.BindTimestampTZ(stmt, index, db.NewTimestamp(micros))
			}
		case parameter.Type == "integer":
			value, err := strconv.ParseInt(*parameter.Value, 10, 64)
			if err != nil {
				return false
			}
			state = db.BindInt64(stmt, index, value)
		case parameter.Type == "boolean":
			state = db.BindBoolean(stmt, index, *parameter.Value == "true")
		case parameter.Type == "uuid":
			identifier, err := uuid.Parse(*parameter.Value)
			if err != nil {
				return false
			}
			value := db.CreateUUID(db.NewUHugeInt(binary.BigEndian.Uint64(identifier[8:]), binary.BigEndian.Uint64(identifier[:8])))
			state = db.BindValue(stmt, index, value)
			db.DestroyValue(&value)
		case parameter.Type == "binary":
			value, err := base64.StdEncoding.DecodeString(*parameter.Value)
			if err != nil {
				return false
			}
			state = db.BindBlob(stmt, index, value)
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
	case "duckdbTinyInt":
		return db.TypeTinyInt
	case "duckdbSmallInt":
		return db.TypeSmallInt
	case "duckdbInt32":
		return db.TypeInteger
	case "duckdbTimeTZ":
		return db.TypeTimeTZ
	case "duckdbTimestampTZ":
		return db.TypeTimestampTZ
	case "duckdbInterval":
		return db.TypeInterval
	case "text":
		return db.TypeVarchar
	case "integer":
		return db.TypeBigInt
	case "utinyint":
		return db.TypeUTinyInt
	case "usmallint":
		return db.TypeUSmallInt
	case "uinteger":
		return db.TypeUInteger
	case "ubigint":
		return db.TypeUBigInt
	case "hugeint":
		return db.TypeHugeInt
	case "uhugeint":
		return db.TypeUHugeInt
	case "decimal":
		return db.TypeDecimal
	case "boolean":
		return db.TypeBoolean
	case "date":
		return db.TypeDate
	case "timestamp":
		return db.TypeTimestamp
	case "time":
		return db.TypeTime
	case "time_ns":
		return db.TypeTimeNS
	case "timestamp_s":
		return db.TypeTimestampS
	case "timestamp_ms":
		return db.TypeTimestampMS
	case "timestamp_ns":
		return db.TypeTimestampNS
	case "uuid":
		return db.TypeUUID
	case "binary":
		return db.TypeBlob
	default:
		return db.TypeInvalid
	}
}
