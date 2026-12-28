//go:build cgo && darwin && arm64

package duckdb

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

// Accept one projected native column and a conjunction of equality tests.
// Every test must survive as a separate native scan filter with its exact
// type and literal spelling. A private trial rebuilds a validated single
// predicate from these parts and never dispatches the source SQL.
const tuningIdentifier = `([a-z_][a-z0-9_]{0,62})`

var tuningSelect = regexp.MustCompile(`^(?i:SELECT)[[:space:]]+` + tuningIdentifier +
	`[[:space:]]+(?i:FROM)[[:space:]]+` + tuningIdentifier + `[.]` + tuningIdentifier +
	`[[:space:]]+(?i:WHERE)[[:space:]]+`)
var tuningEquality = regexp.MustCompile(`^` + tuningIdentifier +
	`[[:space:]]*=[[:space:]]*(-?(?:0|[1-9][0-9]{0,37})(?:[.][0-9]{1,38})?|true|false|'[^'\\[:cntrl:]]{0,256}'(?:::BLOB)?)` +
	`(?:[[:space:]]+(?i:AND)[[:space:]]+|[[:space:]]*;?$)`)

type duckDBTuningQuery struct {
	target     tableedit.Target
	projection string
	filters    []tuningPredicate
}

type tuningPredicate struct {
	column, literal string
}

func parseDuckDBTuningQuery(source protocol.ExplainRequest) (duckDBTuningQuery, bool) {
	var empty duckDBTuningQuery
	if len(source.SQL) > 4096 || source.Mode != "plan" || source.Parameters != nil || source.Options != nil ||
		source.PlanKind != "" || source.WriteIntent != nil || source.DuckDBWorkingCopy || source.DuckDBFormat != "" || source.Context == nil ||
		source.Context.TransactionStatus != "idle" {
		return empty, false
	}
	sql := strings.TrimSpace(source.SQL)
	head := tuningSelect.FindStringSubmatch(sql)
	if head == nil {
		return empty, false
	}
	query := duckDBTuningQuery{projection: head[1], target: tableedit.Target{Schema: head[2], Table: head[3]}}
	seen := map[string]bool{}
	for rest := sql[len(head[0]):]; rest != ""; {
		test := tuningEquality.FindStringSubmatch(rest)
		if test == nil || seen[test[1]] || len(seen) == protocol.MaxDuckDBChangeColumns {
			return empty, false
		}
		seen[test[1]] = true
		query.filters = append(query.filters, tuningPredicate{test[1], test[2]})
		rest = rest[len(test[0]):]
	}
	return query, len(query.filters) != 0
}

func (p tuningPredicate) matchesType(nativeType string) bool {
	switch nativeType {
	case "INTEGER", "BIGINT":
		bits := 64
		if nativeType == "INTEGER" {
			bits = 32
		}
		value, err := strconv.ParseInt(p.literal, 10, bits)
		return err == nil && strconv.FormatInt(value, 10) == p.literal
	case "BOOLEAN":
		return p.literal == "true" || p.literal == "false"
	case "VARCHAR":
		return strings.HasPrefix(p.literal, "'") && strings.HasSuffix(p.literal, "'")
	case "BLOB":
		return strings.HasPrefix(p.literal, "'") && strings.HasSuffix(p.literal, "'::BLOB")
	default:
		if !protocol.DuckDBChangeNativeType(nativeType) {
			return false
		}
		digits := strings.TrimSuffix(strings.TrimPrefix(nativeType, "DECIMAL("), ")")
		width, fraction, _ := strings.Cut(digits, ",")
		precision, _ := strconv.Atoi(width)
		scale, _ := strconv.Atoi(fraction)
		return tableedit.ValidDuckDBDecimalValue(p.literal, precision, scale)
	}
}

func (query duckDBTuningQuery) matchesScanFilters(raw string) bool {
	filters := []string{raw}
	if len(query.filters) > 1 {
		if json.Unmarshal([]byte(raw), &filters) != nil || len(filters) != len(query.filters) {
			return false
		}
	}
	for i, filter := range query.filters {
		if filters[i] != "("+filter.column+" = "+filter.literal+")" {
			return false
		}
	}
	return true
}
