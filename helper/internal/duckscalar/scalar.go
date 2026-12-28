// Package duckscalar defines the lossless scalar spelling shared by the
// DuckDB catalog, reviewed edits and typed queries. Callers still select
// their own negotiated subset before accepting a value.
package duckscalar

import (
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// These portable column kinds are private to the DuckDB dialect.
var types = map[string]string{
	"duckdbTinyInt":     "TINYINT",
	"duckdbSmallInt":    "SMALLINT",
	"duckdbUTinyInt":    "UTINYINT",
	"duckdbUSmallInt":   "USMALLINT",
	"duckdbUInteger":    "UINTEGER",
	"duckdbUBigInt":     "UBIGINT",
	"duckdbHugeInt":     "HUGEINT",
	"duckdbUHugeInt":    "UHUGEINT",
	"duckdbUUID":        "UUID",
	"duckdbDate":        "DATE",
	"duckdbTime":        "TIME",
	"duckdbTimeNS":      "TIME_NS",
	"duckdbTimestampS":  "TIMESTAMP_S",
	"duckdbTimestampMS": "TIMESTAMP_MS",
	"duckdbTimestamp":   "TIMESTAMP",
	"duckdbTimestampNS": "TIMESTAMP_NS",
}

func NativeType(kind string) string { return types[kind] }

// Kind accepts only the canonical catalog spelling of a DuckDB-only type.
func Kind(native string) string {
	for kind, name := range types {
		if name == native {
			return kind
		}
	}
	return ""
}

func Extended(t string) bool { return t != "BOOLEAN" && ValueKind(t) != "" }

func ValueKind(t string) string {
	switch t {
	case "BOOLEAN":
		return "boolean"
	case "TINYINT", "SMALLINT", "UTINYINT", "USMALLINT", "UINTEGER", "UBIGINT", "HUGEINT", "UHUGEINT":
		return "integer"
	case "UUID", "DATE", "TIME", "TIME_NS", "TIMESTAMP_S", "TIMESTAMP_MS", "TIMESTAMP", "TIMESTAMP_NS":
		return "native"
	}
	return ""
}

// Canonical accepts no rounding, implicit zone or integer wraparound.
func Canonical(t, value string) (string, bool) {
	switch t {
	case "TINYINT", "SMALLINT":
		width := 8
		if t == "SMALLINT" {
			width = 16
		}
		n, err := strconv.ParseInt(value, 10, width)
		return value, err == nil && strconv.FormatInt(n, 10) == value
	case "UUID":
		id, err := uuid.Parse(value)
		return value, err == nil && id.String() == value
	}
	switch ValueKind(t) {
	case "boolean":
		return value, value == "true" || value == "false"
	case "integer":
		if width := map[string]int{"UTINYINT": 8, "USMALLINT": 16, "UINTEGER": 32, "UBIGINT": 64}[t]; width != 0 {
			n, err := strconv.ParseUint(value, 10, width)
			return value, err == nil && strconv.FormatUint(n, 10) == value
		}
		digits, limit := value, "340282366920938463463374607431768211455"
		if t == "HUGEINT" {
			limit = "170141183460469231731687303715884105727"
			if strings.HasPrefix(digits, "-") {
				digits, limit = digits[1:], "170141183460469231731687303715884105728"
			}
		}
		return value, digits != "" && (value == "0" || digits[0] != '0') && strings.Trim(digits, "0123456789") == "" &&
			(len(digits) < len(limit) || len(digits) == len(limit) && digits <= limit)
	case "native":
		return calendar(t, value)
	}
	return "", false
}

func calendar(t, value string) (string, bool) {
	clock := value
	if t == "DATE" || strings.HasPrefix(t, "TIMESTAMP") {
		if len(value) < 10 || value[:4] == "0000" {
			return "", false
		}
		if _, err := time.Parse("2006-01-02", value[:10]); err != nil {
			return "", false
		}
		if t == "DATE" {
			return value, len(value) == 10
		}
		if len(value) < 19 || value[10] != ' ' {
			return "", false
		}
		clock = value[11:]
	}
	digits := map[string]int{"TIME": 6, "TIME_NS": 9, "TIMESTAMP_S": 0, "TIMESTAMP_MS": 3, "TIMESTAMP": 6, "TIMESTAMP_NS": 9}[t]
	if len(clock) < 8 || len(clock) > 9+digits {
		return "", false
	}
	if _, err := time.Parse("15:04:05", clock[:8]); err != nil {
		return "", false
	}
	if len(clock) > 8 {
		if clock[8] != '.' || len(clock) == 9 || strings.Trim(clock[9:], "0123456789") != "" {
			return "", false
		}
		value = strings.TrimSuffix(strings.TrimRight(value, "0"), ".")
	}
	if t == "TIMESTAMP_NS" && (value < "1677-09-21 00:12:43.145224194" || value > "2262-04-11 23:47:16.854775806") {
		return "", false
	}
	return value, true
}
