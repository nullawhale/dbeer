//go:build cgo && darwin && arm64

package duckdb

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"

	"dbeer/helper/internal/protocol"
	native "github.com/duckdb/duckdb-go/v2"
)

var errResultType = errors.New("This DuckDB result type cannot be captured exactly. Explicitly cast the column to a supported type and run the read again.")

func captureShape(info native.TypeInfo, depth int) int {
	// The upstream driver decodes JSON into ordinary Go numbers and maps.
	// Refuse aliases until their exact native representation can be retained.
	if info == nil || info.Alias() != "" || depth > protocol.MaxNativeValueDepth {
		return 0
	}
	switch info.InternalType() {
	case native.TYPE_BOOLEAN, native.TYPE_TINYINT, native.TYPE_SMALLINT, native.TYPE_INTEGER, native.TYPE_BIGINT,
		native.TYPE_UTINYINT, native.TYPE_USMALLINT, native.TYPE_UINTEGER, native.TYPE_UBIGINT,
		native.TYPE_HUGEINT, native.TYPE_UHUGEINT, native.TYPE_BIGNUM, native.TYPE_DECIMAL,
		native.TYPE_FLOAT, native.TYPE_DOUBLE, native.TYPE_VARCHAR, native.TYPE_BLOB, native.TYPE_BIT,
		native.TYPE_ENUM, native.TYPE_UUID, native.TYPE_INTERVAL:
		return 1
	}
	// The upstream rows decoder allocates entire variable-length lists and
	// builds ordered maps before the adapter can enforce its capture budget.
	const maxFixedNodes = 4096
	switch details := info.Details().(type) {
	case *native.ArrayDetails:
		child := captureShape(details.Child, depth+1)
		if child != 0 && details.Size <= uint64((maxFixedNodes-1)/child) {
			return 1 + int(details.Size)*child
		}
	case *native.StructDetails:
		nodes := 1
		for _, field := range details.Entries {
			child := captureShape(field.Info(), depth+1)
			if child == 0 || nodes+child+1 > maxFixedNodes {
				return 0
			}
			nodes += child + 1
		}
		return nodes
	case *native.UnionDetails:
		var widest int
		for _, member := range details.Members {
			child := captureShape(member.Type, depth+1)
			if child == 0 || child+2 > maxFixedNodes {
				return 0
			}
			widest = max(widest, child)
		}
		return widest + 2
	}
	return 0
}

func nativeScalar(name, text string) protocol.NativeValue {
	value := protocol.NativeScalar("native", text)
	value.Engine, value.NativeType = "duckdb", name
	return value
}

func exactDecimal(decimal native.Decimal) string {
	coefficient := decimal.Value.String()
	scale := int(decimal.Scale)
	if scale == 0 {
		return coefficient
	}
	digits, negative := strings.CutPrefix(coefficient, "-")
	if len(digits) <= scale {
		digits = strings.Repeat("0", scale+1-len(digits)) + digits
	}
	point := len(digits) - scale
	sign := ""
	if negative {
		sign = "-"
	}
	return sign + digits[:point] + "." + digits[point:]
}

func captureValue(value any, info native.TypeInfo, nodes *int) (protocol.NativeValue, error) {
	if *nodes >= protocol.MaxNativeValueNodes {
		return protocol.NativeValue{}, errResultType
	}
	(*nodes)++
	if value == nil {
		return protocol.NativeValue{Kind: "null"}, nil
	}
	if info == nil {
		return protocol.NativeValue{}, errResultType
	}
	switch v := value.(type) {
	case bool:
		return protocol.NativeScalar("boolean", strconv.FormatBool(v)), nil
	case int8, int16, int32, int64, uint8, uint16, uint32, uint64:
		return protocol.NativeScalar("integer", fmt.Sprint(v)), nil
	case *big.Int:
		return protocol.NativeScalar("integer", v.String()), nil
	case native.Decimal:
		return protocol.NativeScalar("decimal", exactDecimal(v)), nil
	case float32:
		return protocol.NativeFloat32(v), nil
	case float64:
		return protocol.NativeFloat64(v), nil
	case string:
		switch info.InternalType() {
		case native.TYPE_BIT:
			return nativeScalar("BIT", v), nil
		case native.TYPE_ENUM:
			return nativeScalar("ENUM", v), nil
		default:
			return protocol.NativeScalar("text", v), nil
		}
	case []byte:
		if info.InternalType() == native.TYPE_UUID {
			if len(v) != 16 {
				return protocol.NativeValue{}, errResultType
			}
			uuid := native.UUID(v)
			return nativeScalar("UUID", uuid.String()), nil
		}
		return protocol.NativeBinary(v), nil
	case native.Bit:
		return nativeScalar("BIT", v.String()), nil
	case native.Interval:
		return nativeScalar("INTERVAL", fmt.Sprintf("%d months %d days %d microseconds", v.Months, v.Days, v.Micros)), nil
	case []any:
		if details, ok := info.Details().(*native.ArrayDetails); ok && uint64(len(v)) == details.Size {
			return captureArray(v, details.Child, nodes)
		}
	case map[string]any:
		if details, ok := info.Details().(*native.StructDetails); ok && len(details.Entries) == len(v) {
			entries := make([]protocol.NativeEntry, 0, len(v))
			for _, field := range details.Entries {
				item, found := v[field.Name()]
				if !found {
					return protocol.NativeValue{}, errResultType
				}
				captured, err := captureValue(item, field.Info(), nodes)
				if err != nil {
					return protocol.NativeValue{}, err
				}
				entries = append(entries, protocol.NativeEntry{Key: protocol.NativeScalar("text", field.Name()), Value: captured})
			}
			return protocol.NativeValue{Kind: "object", Entries: entries}, nil
		}
	case native.Union:
		if details, ok := info.Details().(*native.UnionDetails); ok {
			for _, member := range details.Members {
				if member.Name == v.Tag {
					captured, err := captureValue(v.Value, member.Type, nodes)
					if err != nil {
						return protocol.NativeValue{}, err
					}
					return protocol.NativeValue{Kind: "object", Entries: []protocol.NativeEntry{{Key: protocol.NativeScalar("text", v.Tag), Value: captured}}}, nil
				}
			}
		}
	}
	return protocol.NativeValue{}, errResultType
}

func captureArray(values []any, child native.TypeInfo, nodes *int) (protocol.NativeValue, error) {
	if len(values) > protocol.MaxNativeValueNodes-*nodes {
		return protocol.NativeValue{}, errResultType
	}
	items := make([]protocol.NativeValue, len(values))
	for i, value := range values {
		item, err := captureValue(value, child, nodes)
		if err != nil {
			return protocol.NativeValue{}, err
		}
		items[i] = item
	}
	return protocol.NativeValue{Kind: "tuple", Items: items}, nil
}

func display(value protocol.NativeValue, nested bool) string {
	switch value.Kind {
	case "null":
		return "NULL"
	case "float32":
		bits, _ := strconv.ParseUint(*value.Value, 16, 32)
		return strconv.FormatFloat(float64(math.Float32frombits(uint32(bits))), 'g', -1, 32)
	case "float64":
		bits, _ := strconv.ParseUint(*value.Value, 16, 64)
		return strconv.FormatFloat(math.Float64frombits(bits), 'g', -1, 64)
	case "tuple":
		items := make([]string, len(value.Items))
		for i, item := range value.Items {
			items[i] = display(item, true)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case "object":
		items := make([]string, len(value.Entries))
		for i, entry := range value.Entries {
			items[i] = display(entry.Key, true) + ": " + display(entry.Value, true)
		}
		return "{" + strings.Join(items, ", ") + "}"
	case "text", "binary", "native":
		if nested {
			return strconv.Quote(*value.Value)
		}
	}
	return *value.Value
}
