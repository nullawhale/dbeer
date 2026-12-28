//go:build cgo && darwin && arm64

package duckdb

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"
	"unsafe"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
	"github.com/google/uuid"
)

const rawMaxNodes = 4096
const rawMaxStringBytes = 512 << 10
const rawMaxBigNumBytes = 2048
const rawMaxTypeBytes = 65536

// The pinned bindings expose a VARIANT logical ID, but no length-aware
// accessor for its per-value type tag and payload. Never flatten it to JSON.
var errRawVariant = fmt.Errorf("%w The bundled driver cannot preserve VARIANT tags and values. Select a field of a known type or cast it explicitly.", errRawShape)

type rawShape struct {
	kind, physical   db.Type
	name             string
	width, scale     uint8
	key, child       *rawShape
	count            uint64
	fields           []rawField
	fixedNodes       int
	enumLabels       []string
	typeIdentity     string
	retainScalarType bool
}

type rawField struct {
	name string
	typ  *rawShape
}

var rawScalarNames = map[db.Type]string{
	db.TypeSQLNull: "SQLNULL", db.TypeBoolean: "BOOLEAN",
	db.TypeTinyInt: "TINYINT", db.TypeSmallInt: "SMALLINT", db.TypeInteger: "INTEGER", db.TypeBigInt: "BIGINT",
	db.TypeUTinyInt: "UTINYINT", db.TypeUSmallInt: "USMALLINT", db.TypeUInteger: "UINTEGER", db.TypeUBigInt: "UBIGINT",
	db.TypeHugeInt: "HUGEINT", db.TypeUHugeInt: "UHUGEINT", db.TypeBigNum: "BIGNUM",
	db.TypeFloat: "FLOAT", db.TypeDouble: "DOUBLE", db.TypeVarchar: "VARCHAR", db.TypeBlob: "BLOB",
	db.TypeUUID: "UUID", db.TypeInterval: "INTERVAL", db.TypeBit: "BIT",
	db.TypeDate: "DATE", db.TypeTime: "TIME", db.TypeTimeNS: "TIME_NS", db.TypeTimeTZ: "TIME WITH TIME ZONE",
	db.TypeTimestamp: "TIMESTAMP", db.TypeTimestampS: "TIMESTAMP_S", db.TypeTimestampMS: "TIMESTAMP_MS",
	db.TypeTimestampNS: "TIMESTAMP_NS", db.TypeTimestampTZ: "TIMESTAMP WITH TIME ZONE", db.TypeTimestampTZNS: "TIMESTAMPTZ_NS",
}

func describeRawType(typ db.LogicalType, depth int) (*rawShape, error) {
	return describeRawSQLType(typ, depth, nil)
}

func describeRawSQLType(typ db.LogicalType, depth int, reader *rawSQLTypeReader) (*rawShape, error) {
	if typ.Ptr == nil || depth > 8 {
		return nil, errRawShape
	}
	s := &rawShape{kind: db.GetTypeId(typ), fixedNodes: 1}
	// Only negotiated SQL reads retain scalar leaf metadata. Repeating a
	// complete container declaration for each child would inflate the wire
	// budget and is unnecessary for reconstructing nested scalar values.
	s.retainScalarType = depth > 0 && reader != nil && reader.nestedScalarTypes &&
		(s.kind == db.TypeDecimal || rawScalarNames[s.kind] != "")
	if s.kind == db.TypeVariant {
		return nil, errRawVariant
	}
	if s.kind == db.TypeEnum && reader != nil {
		return reader.describeEnum(typ)
	}
	if alias := db.LogicalTypeGetAlias(typ); alias != "" {
		if alias != "JSON" || s.kind != db.TypeVarchar {
			return nil, errRawShape
		}
		s.name = "JSON"
		return s, nil
	}
	if s.kind == db.TypeGeometry && reader != nil {
		return reader.describeGeometry(typ)
	}
	if name, ok := rawScalarNames[s.kind]; ok {
		s.name = name
		return s, nil
	}
	child := func(typ db.LogicalType) (*rawShape, error) {
		defer db.DestroyLogicalType(&typ)
		return describeRawSQLType(typ, depth+1, reader)
	}
	var err error
	switch s.kind {
	case db.TypeDecimal:
		s.width, s.scale, s.physical = db.DecimalWidth(typ), db.DecimalScale(typ), db.DecimalInternalType(typ)
		if s.width == 0 || s.width > 38 || s.scale > s.width {
			return nil, errRawShape
		}
		s.name = fmt.Sprintf("DECIMAL(%d,%d)", s.width, s.scale)
	case db.TypeList:
		s.child, err = child(db.ListTypeChildType(typ))
		if err != nil {
			return nil, err
		}
		s.name = s.child.name + "[]"
	case db.TypeArray:
		s.count = uint64(db.ArrayTypeArraySize(typ))
		if s.count == 0 || s.count >= rawMaxNodes {
			return nil, errRawLimit
		}
		s.child, err = child(db.ArrayTypeChildType(typ))
		if err != nil {
			return nil, err
		}
		if s.count > uint64((rawMaxNodes-1)/s.child.fixedNodes) {
			return nil, errRawLimit
		}
		s.fixedNodes += int(s.count) * s.child.fixedNodes
		s.name = fmt.Sprintf("%s[%d]", s.child.name, s.count)
	case db.TypeStruct, db.TypeUnion:
		if err := describeRawFields(s, typ, child); err != nil {
			return nil, err
		}
	case db.TypeMap:
		s.key, err = child(db.MapTypeKeyType(typ))
		if err != nil {
			return nil, err
		}
		s.child, err = child(db.MapTypeValueType(typ))
		if err != nil {
			return nil, err
		}
		s.name = "MAP(" + s.key.name + ", " + s.child.name + ")"
	default:
		return nil, errRawShape
	}
	if reader != nil {
		s.sealNestedEnums()
	}
	return s, nil
}

func describeRawFields(shape *rawShape, typ db.LogicalType, child func(db.LogicalType) (*rawShape, error)) error {
	name := "STRUCT"
	count, fieldName, fieldType := db.StructTypeChildCount, db.StructTypeChildName, db.StructTypeChildType
	if shape.kind == db.TypeUnion {
		name = "UNION"
		count, fieldName, fieldType = db.UnionTypeMemberCount, db.UnionTypeMemberName, db.UnionTypeMemberType
	}
	width := count(typ)
	if width == 0 || width > db.IdxT(rawMaxNodes/2) || shape.kind == db.TypeUnion && width > 256 {
		return errRawShape
	}
	shape.fields = make([]rawField, width)
	names := make([]string, width)
	size := 0
	for i := range shape.fields {
		field := fieldName(typ, db.IdxT(i))
		if !utf8.ValidString(field) || len(field) > rawMaxTypeBytes || strings.ContainsRune(field, 0) {
			return errRawShape
		}
		item, err := child(fieldType(typ, db.IdxT(i)))
		if err != nil {
			return err
		}
		shape.fields[i] = rawField{name: field, typ: item}
		names[i] = `"` + strings.ReplaceAll(field, `"`, `""`) + `" ` + item.name
		size += len(names[i]) + 2
		if shape.kind == db.TypeUnion {
			shape.fixedNodes = max(shape.fixedNodes, 2+item.fixedNodes)
		} else {
			shape.fixedNodes += 1 + item.fixedNodes
		}
		if size > rawMaxTypeBytes-len(name) || shape.fixedNodes > rawMaxNodes {
			return errRawLimit
		}
	}
	shape.name = name + "(" + strings.Join(names, ", ") + ")"
	return nil
}

type rawValueBudget struct{ nodes, bytes int }

// Access native flattened storage only after bounding the advertised extent.
// Native pointers never leave the owned chunk callback.
func rawAt[T any](vec db.Vector, index, extent uint64) (*T, error) {
	var value T
	stride := unsafe.Sizeof(value)
	if vec.Ptr == nil || index >= extent || stride == 0 || index > uint64(math.MaxInt)/uint64(stride) {
		return nil, errRawShape
	}
	data := db.VectorGetData(vec)
	if data == nil {
		return nil, errRawShape
	}
	return (*T)(unsafe.Add(data, uintptr(index)*stride)), nil
}

func rawString(vec db.Vector, index, extent uint64, limit int, budget *rawValueBudget) (string, error) {
	item, err := rawAt[db.StringT](vec, index, extent)
	if err != nil {
		return "", err
	}
	size := int(db.StringTLength(*item))
	if size > limit || size > rawMaxStringBytes-budget.bytes {
		return "", errRawLimit
	}
	budget.bytes += size
	return db.StringTData(item), nil
}

func rawSpan(vec db.Vector, index, extent uint64, remaining, stride int) (uint64, uint64, uint64, error) {
	item, err := rawAt[db.ListEntry](vec, index, extent)
	if err != nil {
		return 0, 0, 0, err
	}
	offset, length := db.ListEntryMembers(item)
	childExtent := uint64(db.ListVectorGetSize(vec))
	if offset > childExtent || length > childExtent-offset {
		return 0, 0, 0, errRawShape
	}
	if length > uint64(remaining/stride) {
		return 0, 0, 0, errRawLimit
	}
	return offset, length, childExtent, nil
}

func decodeRawValue(vec db.Vector, typ *rawShape, index, extent uint64, budget *rawValueBudget) (protocol.NativeValue, error) {
	if vec.Ptr == nil || index >= extent {
		return protocol.NativeValue{}, errRawShape
	}
	if budget.nodes >= rawMaxNodes {
		return protocol.NativeValue{}, errRawLimit
	}
	budget.nodes++
	value := protocol.NativeValue{Kind: "null"}
	if mask := db.VectorGetValidity(vec); typ.kind != db.TypeSQLNull && (mask == nil || db.ValidityRowIsValid(mask, db.IdxT(index))) {
		if typ.fixedNodes-1 > rawMaxNodes-budget.nodes {
			return protocol.NativeValue{}, errRawLimit
		}
		var err error
		value, err = decodeRawNonNull(vec, typ, index, extent, budget)
		if err != nil {
			return protocol.NativeValue{}, err
		}
	}
	// Child containers retain their ordered dictionary identity even when
	// empty, NULL, or carrying another member of a tagged UNION.
	if typ.retainScalarType || value.Kind == "native" || typ.typeIdentity != "" || typ.kind == db.TypeGeometry {
		value.Engine, value.NativeType, value.TypeIdentity = "duckdb", typ.name, typ.typeIdentity
	}
	return value, nil
}

func decodeRawNonNull(vec db.Vector, typ *rawShape, index, extent uint64, budget *rawValueBudget) (protocol.NativeValue, error) {
	switch typ.kind {
	case db.TypeEnum:
		return decodeRawEnum(vec, typ, index, extent, budget)
	case db.TypeList, db.TypeMap:
		return rawCollection(vec, typ, index, extent, budget)
	case db.TypeArray:
		return rawFixedArray(vec, typ, index, extent, budget)
	case db.TypeStruct, db.TypeUnion:
		return rawObject(vec, typ, index, extent, budget)
	case db.TypeVarchar, db.TypeBlob, db.TypeGeometry, db.TypeBigNum, db.TypeBit:
		return rawStringValue(vec, typ, index, extent, budget)
	case db.TypeDate, db.TypeTime, db.TypeTimeNS, db.TypeTimeTZ, db.TypeTimestamp, db.TypeTimestampS,
		db.TypeTimestampMS, db.TypeTimestampNS, db.TypeTimestampTZ, db.TypeTimestampTZNS:
		text, err := rawTemporalValue(vec, typ.kind, index, extent)
		return protocol.NativeScalar("native", text), err
	case db.TypeUUID:
		value, err := rawAt[db.HugeInt](vec, index, extent)
		if err != nil {
			return protocol.NativeValue{}, err
		}
		low, high := db.HugeIntMembers(value)
		var identifier uuid.UUID
		binary.BigEndian.PutUint64(identifier[:8], uint64(high)^(1<<63))
		binary.BigEndian.PutUint64(identifier[8:], low)
		return protocol.NativeScalar("native", identifier.String()), nil
	case db.TypeInterval:
		value, err := rawAt[db.Interval](vec, index, extent)
		if err != nil {
			return protocol.NativeValue{}, err
		}
		months, days, micros := db.IntervalMembers(value)
		return protocol.NativeScalar("native", fmt.Sprintf("%d months %d days %d microseconds", months, days, micros)), nil
	case db.TypeFloat:
		value, err := rawAt[float32](vec, index, extent)
		if err != nil {
			return protocol.NativeValue{}, err
		}
		return protocol.NativeFloat32(*value), nil
	case db.TypeDouble:
		value, err := rawAt[float64](vec, index, extent)
		if err != nil {
			return protocol.NativeValue{}, err
		}
		return protocol.NativeFloat64(*value), nil
	case db.TypeBoolean:
		value, err := rawAt[uint8](vec, index, extent)
		if err != nil || *value > 1 {
			return protocol.NativeValue{}, errRawShape
		}
		return protocol.NativeScalar("boolean", strconv.FormatBool(*value == 1)), nil
	}
	physical := typ.kind
	if typ.kind == db.TypeDecimal {
		physical = typ.physical
	}
	coefficient, err := rawInteger(physical, vec, index, extent)
	if err != nil {
		return protocol.NativeValue{}, err
	}
	if typ.kind == db.TypeDecimal {
		return rawDecimal(coefficient, typ)
	}
	return protocol.NativeScalar("integer", coefficient.String()), nil
}

func rawFixedArray(vec db.Vector, typ *rawShape, index, extent uint64, budget *rawValueBudget) (protocol.NativeValue, error) {
	if typ.count == 0 || extent > math.MaxUint64/typ.count {
		return protocol.NativeValue{}, errRawShape
	}
	if typ.count > uint64(rawMaxNodes-budget.nodes) {
		return protocol.NativeValue{}, errRawLimit
	}
	child := db.ArrayVectorGetChild(vec)
	items := make([]protocol.NativeValue, typ.count)
	for i := range items {
		item, err := decodeRawValue(child, typ.child, index*typ.count+uint64(i), extent*typ.count, budget)
		if err != nil {
			return protocol.NativeValue{}, err
		}
		items[i] = item
	}
	return protocol.NativeValue{Kind: "tuple", Items: items}, nil
}

func rawObject(vec db.Vector, typ *rawShape, index, extent uint64, budget *rawValueBudget) (protocol.NativeValue, error) {
	first, offset, count := 0, 0, len(typ.fields)
	if typ.kind == db.TypeUnion {
		// The pinned union stores its uint8 tag vector at child zero, then
		// each declared member. Only the selected member carries a value.
		tags := db.StructVectorGetChild(vec, 0)
		if tags.Ptr == nil {
			return protocol.NativeValue{}, errRawShape
		}
		tagType := db.VectorGetColumnType(tags)
		defer db.DestroyLogicalType(&tagType)
		if tagType.Ptr == nil || db.GetTypeId(tagType) != db.TypeUTinyInt {
			return protocol.NativeValue{}, errRawShape
		}
		if mask := db.VectorGetValidity(tags); mask != nil && !db.ValidityRowIsValid(mask, db.IdxT(index)) {
			return protocol.NativeValue{}, errRawShape
		}
		tag, err := rawAt[uint8](tags, index, extent)
		if err != nil || int(*tag) >= count {
			return protocol.NativeValue{}, errRawShape
		}
		first, offset, count = int(*tag), 1, 1
	}
	if count > (rawMaxNodes-budget.nodes)/2 {
		return protocol.NativeValue{}, errRawLimit
	}
	entries := make([]protocol.NativeEntry, count)
	for i := range entries {
		field := typ.fields[first+i]
		budget.nodes++
		if len(field.name) > rawMaxStringBytes-budget.bytes {
			return protocol.NativeValue{}, errRawLimit
		}
		budget.bytes += len(field.name)
		item, err := decodeRawValue(db.StructVectorGetChild(vec, db.IdxT(first+i+offset)), field.typ, index, extent, budget)
		if err != nil {
			return protocol.NativeValue{}, err
		}
		entries[i] = protocol.NativeEntry{Key: protocol.NativeScalar("text", field.name), Value: item}
	}
	return protocol.NativeValue{Kind: "object", Entries: entries}, nil
}

func rawCollection(vec db.Vector, typ *rawShape, index, extent uint64, budget *rawValueBudget) (protocol.NativeValue, error) {
	stride := 1
	if typ.kind == db.TypeMap {
		stride = 2
	}
	offset, length, childExtent, err := rawSpan(vec, index, extent, rawMaxNodes-budget.nodes, stride)
	if err != nil {
		return protocol.NativeValue{}, err
	}
	child := db.ListVectorGetChild(vec)
	if child.Ptr == nil {
		return protocol.NativeValue{}, errRawShape
	}
	if typ.kind == db.TypeList {
		items := make([]protocol.NativeValue, length)
		for i := range items {
			items[i], err = decodeRawValue(child, typ.child, offset+uint64(i), childExtent, budget)
			if err != nil {
				return protocol.NativeValue{}, err
			}
		}
		return protocol.NativeValue{Kind: "list", Items: items}, nil
	}
	childType := db.VectorGetColumnType(child)
	defer db.DestroyLogicalType(&childType)
	if childType.Ptr == nil || db.GetTypeId(childType) != db.TypeStruct || db.StructTypeChildCount(childType) != 2 ||
		db.StructTypeChildName(childType, 0) != "key" || db.StructTypeChildName(childType, 1) != "value" {
		return protocol.NativeValue{}, errRawShape
	}
	keys, values := db.StructVectorGetChild(child, 0), db.StructVectorGetChild(child, 1)
	entries := make([]protocol.NativeEntry, length)
	for i := range entries {
		position := offset + uint64(i)
		key, err := decodeRawValue(keys, typ.key, position, childExtent, budget)
		if err != nil {
			return protocol.NativeValue{}, err
		}
		if key.Kind == "null" {
			return protocol.NativeValue{}, errRawShape
		}
		value, err := decodeRawValue(values, typ.child, position, childExtent, budget)
		if err != nil {
			return protocol.NativeValue{}, err
		}
		entries[i] = protocol.NativeEntry{Key: key, Value: value}
	}
	return protocol.NativeValue{Kind: "map", Entries: entries}, nil
}

func rawStringValue(vec db.Vector, typ *rawShape, index, extent uint64, budget *rawValueBudget) (protocol.NativeValue, error) {
	limit := rawMaxStringBytes
	if typ.kind == db.TypeBigNum {
		limit = rawMaxBigNumBytes + 3
	} else if typ.kind == db.TypeBit {
		limit = (rawMaxStringBytes-budget.bytes)/8 + 1
	}
	value, err := rawString(vec, index, extent, limit, budget)
	if err != nil {
		return protocol.NativeValue{}, err
	}
	if typ.kind == db.TypeBigNum {
		return rawBigNum(value)
	}
	if typ.kind == db.TypeBlob || typ.kind == db.TypeGeometry {
		return protocol.NativeBinary([]byte(value)), nil
	}
	if typ.kind == db.TypeBit {
		return rawBitString(value, budget)
	}
	if !utf8.ValidString(value) {
		return protocol.NativeValue{}, errRawShape
	}
	if typ.name == "JSON" {
		if !json.Valid([]byte(value)) {
			return protocol.NativeValue{}, errRawShape
		}
		return protocol.NativeScalar("native", value), nil
	}
	return protocol.NativeScalar("text", value), nil
}

// The pinned BIT vector stores the count of leading one-padding bits, followed
// by right-aligned bytes. Bound the expanded output before walking the bytes.
func rawBitString(raw string, budget *rawValueBudget) (protocol.NativeValue, error) {
	if len(raw) < 2 || raw[0] > 7 {
		return protocol.NativeValue{}, errRawShape
	}
	padding := int(raw[0])
	mask := byte(0xff) << (8 - padding)
	if raw[1]&mask != mask {
		return protocol.NativeValue{}, errRawShape
	}
	length := (len(raw)-1)*8 - padding
	if length > rawMaxStringBytes-budget.bytes {
		return protocol.NativeValue{}, errRawLimit
	}
	budget.bytes += length
	var text strings.Builder
	text.Grow(length)
	for i := range length {
		position := i + padding
		bit := (raw[1+position/8] >> (7 - position%8)) & 1
		text.WriteByte('0' + bit)
	}
	return protocol.NativeScalar("native", text.String()), nil
}

type signedRawInt interface{ int8 | int16 | int32 | int64 }
type unsignedRawInt interface {
	uint8 | uint16 | uint32 | uint64
}

func signedRaw[T signedRawInt](vec db.Vector, index, extent uint64) (*big.Int, error) {
	value, err := rawAt[T](vec, index, extent)
	if err != nil {
		return nil, err
	}
	return big.NewInt(int64(*value)), nil
}

func unsignedRaw[T unsignedRawInt](vec db.Vector, index, extent uint64) (*big.Int, error) {
	value, err := rawAt[T](vec, index, extent)
	if err != nil {
		return nil, err
	}
	return new(big.Int).SetUint64(uint64(*value)), nil
}

func rawInteger(kind db.Type, vec db.Vector, index, extent uint64) (*big.Int, error) {
	switch kind {
	case db.TypeTinyInt:
		return signedRaw[int8](vec, index, extent)
	case db.TypeSmallInt:
		return signedRaw[int16](vec, index, extent)
	case db.TypeInteger:
		return signedRaw[int32](vec, index, extent)
	case db.TypeBigInt:
		return signedRaw[int64](vec, index, extent)
	case db.TypeUTinyInt:
		return unsignedRaw[uint8](vec, index, extent)
	case db.TypeUSmallInt:
		return unsignedRaw[uint16](vec, index, extent)
	case db.TypeUInteger:
		return unsignedRaw[uint32](vec, index, extent)
	case db.TypeUBigInt:
		return unsignedRaw[uint64](vec, index, extent)
	case db.TypeHugeInt:
		value, err := rawAt[db.HugeInt](vec, index, extent)
		if err != nil {
			return nil, err
		}
		lower, upper := db.HugeIntMembers(value)
		return rawWideInteger(big.NewInt(upper), lower), nil
	case db.TypeUHugeInt:
		value, err := rawAt[db.UHugeInt](vec, index, extent)
		if err != nil {
			return nil, err
		}
		lower, upper := db.UHugeIntMembers(value)
		return rawWideInteger(new(big.Int).SetUint64(upper), lower), nil
	}
	return nil, errRawShape
}

func rawWideInteger(upper *big.Int, lower uint64) *big.Int {
	upper.Lsh(upper, 64)
	return upper.Add(upper, new(big.Int).SetUint64(lower))
}

func rawDecimal(coefficient *big.Int, typ *rawShape) (protocol.NativeValue, error) {
	digits, negative := strings.CutPrefix(coefficient.String(), "-")
	if len(digits) > int(typ.width) {
		return protocol.NativeValue{}, errRawShape
	}
	if scale := int(typ.scale); scale != 0 {
		if len(digits) <= scale {
			digits = strings.Repeat("0", scale+1-len(digits)) + digits
		}
		point := len(digits) - scale
		digits = digits[:point] + "." + digits[point:]
	}
	if negative {
		digits = "-" + digits
	}
	return protocol.NativeScalar("decimal", digits), nil
}

// Internal BIGNUM encoding in the pinned native v2.0.0 archive. Revalidate
// with the focused native vector fixtures when changing the pinned archive.
func rawBigNum(raw string) (protocol.NativeValue, error) {
	if len(raw) < 4 {
		return protocol.NativeValue{}, errRawShape
	}
	positive := raw[0]&0x80 != 0
	mask := byte(0)
	if !positive {
		mask = 0xff
	}
	length := int((raw[0]^mask)&0x7f)<<16 | int(raw[1]^mask)<<8 | int(raw[2]^mask)
	if length != len(raw)-3 {
		return protocol.NativeValue{}, errRawShape
	}
	magnitude := []byte(raw[3:])
	if !positive {
		for i := range magnitude {
			magnitude[i] ^= mask
		}
	}
	value := new(big.Int).SetBytes(magnitude)
	if !positive {
		value.Neg(value)
	}
	return protocol.NativeScalar("integer", value.String()), nil
}

func displayRawValue(value protocol.NativeValue, nested bool) string {
	switch value.Kind {
	case "null":
		return "NULL"
	case "float32":
		bits, _ := strconv.ParseUint(*value.Value, 16, 32)
		return strconv.FormatFloat(float64(math.Float32frombits(uint32(bits))), 'g', -1, 32)
	case "float64":
		bits, _ := strconv.ParseUint(*value.Value, 16, 64)
		return strconv.FormatFloat(math.Float64frombits(bits), 'g', -1, 64)
	case "list", "tuple":
		items := make([]string, len(value.Items))
		for i, item := range value.Items {
			items[i] = displayRawValue(item, true)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case "map", "object":
		items := make([]string, len(value.Entries))
		for i, entry := range value.Entries {
			items[i] = displayRawValue(entry.Key, true) + ": " + displayRawValue(entry.Value, true)
		}
		return "{" + strings.Join(items, ", ") + "}"
	case "text", "binary", "native":
		if nested {
			return strconv.Quote(*value.Value)
		}
	}
	return *value.Value
}
