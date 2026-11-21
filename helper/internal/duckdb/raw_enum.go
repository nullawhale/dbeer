//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

const rawEnumMaxColumns = 4
const rawEnumMaxLabels = 128
const rawEnumMaxLabelBytes = 512

// ENUM dictionaries from the C string API lose embedded NUL. Cast bound
// ordinals in a separate volatile database and read length-bearing VARCHAR.
const rawEnumDictionarySQL = `SELECT CASE WHEN system.main.bit_length(CAST(label AS VARCHAR)) <= 4096
	THEN CAST(label AS VARCHAR) END FROM system.main.unnest(?)
	WITH ORDINALITY AS dictionary(label, ordinal) ORDER BY ordinal`

type rawEnumConverter struct {
	ctx      context.Context
	database db.Database
	conn     db.Connection
}

func (c *rawEnumConverter) close() {
	db.Disconnect(&c.conn)
	db.Close(&c.database)
}

func (c *rawEnumConverter) describe(typ db.LogicalType) (*rawShape, error) {
	if c == nil || typ.Ptr == nil || db.GetTypeId(typ) != db.TypeEnum {
		return describeRawType(typ, 0)
	}
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	count := db.EnumDictionarySize(typ)
	if count > rawEnumMaxLabels {
		return nil, errRawLimit
	}
	alias := db.LogicalTypeGetAlias(typ)
	if count == 0 || db.EnumInternalType(typ) != db.TypeUTinyInt ||
		len(alias) > rawMaxTypeBytes || !utf8.ValidString(alias) || strings.ContainsRune(alias, 0) {
		return nil, errRawShape
	}
	if c.conn.Ptr == nil {
		database, err := openNativeFile("", "READ_WRITE")
		if err != nil {
			return nil, errRawShape
		}
		c.database = database
		if db.Connect(c.database, &c.conn) != db.StateSuccess || !proveRawAccessMode(c.conn, "read_write") {
			return nil, errRawShape
		}
	}
	dictionary, err := c.readDictionary(typ, count)
	if err != nil {
		return nil, err
	}
	encoded, _ := json.Marshal([]any{alias, dictionary})
	hash := sha256.Sum256(encoded)
	return &rawShape{kind: db.TypeEnum, physical: db.TypeUTinyInt, name: "ENUM", fixedNodes: 1,
		enumLabels: dictionary, typeIdentity: "duckdb:enum:" + hex.EncodeToString(hash[:])}, nil
}

func (c *rawEnumConverter) readDictionary(typ db.LogicalType, count uint32) ([]string, error) {
	values := make([]db.Value, count)
	defer func() {
		for i := range values {
			db.DestroyValue(&values[i])
		}
	}()
	for i := range values {
		if err := c.ctx.Err(); err != nil {
			return nil, err
		}
		values[i] = db.CreateEnumValue(typ, uint64(i))
		if values[i].Ptr == nil || db.GetEnumValue(values[i]) != uint64(i) {
			return nil, errRawShape
		}
	}
	list := db.CreateListValue(typ, values)
	defer db.DestroyValue(&list)
	if list.Ptr == nil {
		return nil, errRawShape
	}

	var statement db.PreparedStatement
	var result db.Result
	stop := interruptRawRead(c.ctx, c.conn)
	defer func() {
		stop()
		db.DestroyResult(&result)
		db.DestroyPrepare(&statement)
	}()
	if db.Prepare(c.conn, rawEnumDictionarySQL, &statement) != db.StateSuccess ||
		db.PreparedStatementType(statement) != db.StatementTypeSelect || db.NParams(statement) != 1 ||
		db.BindValue(statement, 1, list) != db.StateSuccess || db.ExecutePrepared(statement, &result) != db.StateSuccess ||
		db.ResultIsStreaming(result) || db.ResultReturnType(result) != db.ResultTypeQueryResult ||
		db.ColumnCount(&result) != 1 || db.ColumnType(&result, 0) != db.TypeVarchar {
		if err := c.ctx.Err(); err != nil {
			return nil, err
		}
		return nil, errRawShape
	}

	// The native list and materialized projection are bounded to one chunk.
	chunk := db.FetchChunk(result)
	defer db.DestroyDataChunk(&chunk)
	if chunk.Ptr == nil || db.DataChunkGetColumnCount(chunk) != 1 || db.DataChunkGetSize(chunk) != db.IdxT(count) {
		return nil, errRawShape
	}
	vector := db.DataChunkGetVector(chunk, 0)
	dictionary := make([]string, count)
	seen := make(map[string]struct{}, count)
	var budget rawValueBudget
	for i := range dictionary {
		if err := c.ctx.Err(); err != nil {
			return nil, err
		}
		if mask := db.VectorGetValidity(vector); mask != nil && !db.ValidityRowIsValid(mask, db.IdxT(i)) {
			return nil, errRawLimit
		}
		label, err := rawString(vector, uint64(i), uint64(count), rawEnumMaxLabelBytes, &budget)
		if err != nil {
			return nil, err
		}
		if _, duplicate := seen[label]; duplicate || !utf8.ValidString(label) {
			return nil, errRawShape
		}
		seen[label] = struct{}{}
		dictionary[i] = label
	}
	if extra := db.FetchChunk(result); extra.Ptr != nil {
		db.DestroyDataChunk(&extra)
		return nil, errRawShape
	}
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	if db.ResultError(&result) != "" {
		return nil, errRawShape
	}
	return dictionary, nil
}

func decodeRawEnum(vec db.Vector, typ *rawShape, index, extent uint64, budget *rawValueBudget) (protocol.NativeValue, error) {
	ordinal, err := rawAt[uint8](vec, index, extent)
	if err != nil || int(*ordinal) >= len(typ.enumLabels) {
		return protocol.NativeValue{}, errRawShape
	}
	label := typ.enumLabels[*ordinal]
	if len(label) > rawMaxStringBytes-budget.bytes {
		return protocol.NativeValue{}, errRawLimit
	}
	budget.bytes += len(label)
	return protocol.NativeScalar("native", label), nil
}
