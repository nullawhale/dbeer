//go:build cgo && darwin && arm64

package duckdb

import (
	"strconv"
	"strings"

	"dbeer/helper/internal/duckscalar"
	"dbeer/helper/internal/protocol"
)

// These are frequency keys only. They are never accepted as numeric
// aggregates, editable values, filter operands or search literals.
func profileRepresentationKind(native string) string {
	switch native {
	case "FLOAT":
		return "float32"
	case "DOUBLE":
		return "float64"
	case "BIT", "INTERVAL", "TIME WITH TIME ZONE", "TIMESTAMP WITH TIME ZONE", "TIMESTAMPTZ_NS":
		return "native"
	}
	return ""
}

func exactProfileRepresentation(native string, cell protocol.NativeValue) bool {
	if !cell.Valid() {
		return false
	}
	if cell.Kind == "null" {
		return true
	}
	if cell.Kind != profileRepresentationKind(native) || cell.Value == nil {
		return false
	}
	text := *cell.Value
	switch native {
	case "FLOAT", "DOUBLE":
		return true // NativeValue validates the fixed-width IEEE bits.
	case "BIT":
		return len(text) > 0 && strings.Trim(text, "01") == ""
	case "INTERVAL":
		if len(text) > 80 {
			return false
		}
		parts := strings.Split(text, " ")
		if len(parts) != 6 || parts[1] != "months" || parts[3] != "days" || parts[5] != "microseconds" {
			return false
		}
		for i, width := range []int{32, 32, 64} {
			number, err := strconv.ParseInt(parts[i*2], 10, width)
			if err != nil || strconv.FormatInt(number, 10) != parts[i*2] {
				return false
			}
		}
		return true
	case "TIME WITH TIME ZONE":
		i := strings.IndexAny(text, "+-")
		if i < 8 || len(text) > 24 {
			return false
		}
		clock, offset := text[:i], text[i+1:]
		if canonical, ok := duckscalar.Canonical("TIME", clock); (!ok || clock != canonical) && clock != "24:00:00" {
			return false
		}
		fields := strings.Split(offset, ":")
		if len(fields) > 3 || offset == "00" && text[i] == '-' || len(fields) > 1 && fields[len(fields)-1] == "00" {
			return false
		}
		for j, part := range fields {
			if len(part) != 2 || part[0] < '0' || part[0] > '9' || part[1] < '0' || part[1] > '9' || j == 0 && part > "15" || j != 0 && part > "59" {
				return false
			}
		}
		return true
	case "TIMESTAMP WITH TIME ZONE", "TIMESTAMPTZ_NS":
		if text == "infinity" || text == "-infinity" {
			return true
		}
		instant, utc := strings.CutSuffix(text, "+00")
		t := "TIMESTAMP"
		if native == "TIMESTAMPTZ_NS" {
			t = "TIMESTAMP_NS"
		}
		canonical, ok := duckscalar.Canonical(t, instant)
		return utc && ok && canonical == instant
	}
	return false
}
