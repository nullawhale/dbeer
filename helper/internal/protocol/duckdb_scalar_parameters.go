package protocol

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

const DuckDBScalarParametersCapability = "duckdbScalarParametersV1"

func duckDBScalarParameterType(kind string) string {
	switch kind {
	case "duckdbTinyInt":
		return "TINYINT"
	case "duckdbSmallInt":
		return "SMALLINT"
	case "duckdbInt32":
		return "INTEGER"
	case "duckdbTimeTZ":
		return "TIME WITH TIME ZONE"
	case "duckdbTimestampTZ":
		return "TIMESTAMP WITH TIME ZONE"
	case "duckdbInterval":
		return "INTERVAL"
	}
	return ""
}

// Preserve all previously negotiated shapes. Only a value that would have
// exceeded 38 digits can drop redundant leading integral zeros. A decimal
// with 38 fractional digits needs no integral digit at all.
func DuckDBDecimalParameterShape(value string) (precision, scale int, expanded bool) {
	integer, fraction, _ := strings.Cut(strings.TrimLeft(value, "+-"), ".")
	precision, scale = len(integer)+len(fraction), len(fraction)
	if precision <= 38 {
		return precision, scale, false
	}
	return max(1, len(strings.TrimLeft(integer, "0"))+scale), scale, true
}

func NeedsDuckDBScalarParameters(parameters []QueryParameter) bool {
	for _, p := range parameters {
		if duckDBScalarParameterType(p.Type) != "" {
			return true
		}
		if p.Type == "decimal" && p.Value != nil {
			if _, _, expanded := DuckDBDecimalParameterShape(*p.Value); expanded {
				return true
			}
		}
	}
	return false
}

func validDuckDBScalarParameter(kind, value string) bool {
	switch kind {
	case "duckdbTinyInt", "duckdbSmallInt", "duckdbInt32":
		width := map[string]int{"duckdbTinyInt": 8, "duckdbSmallInt": 16, "duckdbInt32": 32}[kind]
		integer, err := strconv.ParseInt(value, 10, width)
		return err == nil && strconv.FormatInt(integer, 10) == value
	case "duckdbTimeTZ", "duckdbTimestampTZ":
		_, _, ok := DuckDBZonedParameter(kind, value)
		return ok
	case "duckdbInterval":
		_, _, _, ok := DuckDBIntervalParameter(value)
		return ok
	}
	return false
}

var duckDBClockParameter = regexp.MustCompile(`^[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]{1,6})?$`)
var duckDBZoneParameter = regexp.MustCompile(`^[+-][0-9]{2}(:[0-9]{2}(:[0-9]{2})?)?$`)

// A TIME keeps the supplied offset. A TIMESTAMP stores an instant in UTC.
// Neither conversion depends on a machine or connection time zone.
func DuckDBZonedParameter(kind, value string) (int64, int32, bool) {
	start, layout, pattern := 8, "15:04:05.999999", duckDBClockParameter
	switch kind {
	case "duckdbTimeTZ":
	case "duckdbTimestampTZ":
		start, layout, pattern = 19, "2006-01-02 15:04:05.999999", parameterTimestamp
	default:
		return 0, 0, false
	}
	if len(value) <= start || len(value) > start+16 {
		return 0, 0, false
	}
	idx := strings.IndexAny(value[start:], "+-Z")
	if idx < 0 || !pattern.MatchString(value[:start+idx]) {
		return 0, 0, false
	}
	wall, err := time.Parse(layout, value[:start+idx])
	if err != nil {
		return 0, 0, false
	}
	zone := value[start+idx:]
	offset := 0
	if zone != "Z" {
		if !duckDBZoneParameter.MatchString(zone) {
			return 0, 0, false
		}
		for i, part := range strings.Split(zone[1:], ":") {
			n, err := strconv.Atoi(part)
			if err != nil || n >= 60 || i == 0 && n >= 16 {
				return 0, 0, false
			}
			offset += n * [...]int{3600, 60, 1}[i]
		}
		if zone[0] == '-' {
			offset = -offset
		}
	}
	if kind == "duckdbTimeTZ" {
		seconds := wall.Hour()*3600 + wall.Minute()*60 + wall.Second()
		return int64(seconds)*1_000_000 + int64(wall.Nanosecond()/1_000), int32(offset), true
	}
	instant := wall.Add(-time.Duration(offset) * time.Second)
	return instant.UnixMicro(), 0, wall.Year() >= 1 && instant.Year() >= 1 && instant.Year() <= 9999
}

// Use the same signed components as the native result reader. Months and
// days have no fixed duration and must never be flattened to microseconds.
func DuckDBIntervalParameter(value string) (int32, int32, int64, bool) {
	if len(value) > len("-2147483648 months -2147483648 days -9223372036854775808 microseconds") {
		return 0, 0, 0, false
	}
	fields := strings.Split(value, " ")
	if len(fields) != 6 || fields[1] != "months" || fields[3] != "days" || fields[5] != "microseconds" {
		return 0, 0, 0, false
	}
	var components [3]int64
	for i, bits := range [...]int{32, 32, 64} {
		part := fields[2*i]
		n, err := strconv.ParseInt(part, 10, bits)
		if err != nil || strconv.FormatInt(n, 10) != part {
			return 0, 0, 0, false
		}
		components[i] = n
	}
	return int32(components[0]), int32(components[1]), components[2], true
}
