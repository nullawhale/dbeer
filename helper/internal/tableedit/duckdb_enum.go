package tableedit

import (
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

const DuckDBEnumLimit = "Create a named ENUM and a new table in main. The last column is nullable and uses the new type."
const DuckDBEnumRisk = "Create both objects in one DuckDB transaction. Label order determines ENUM comparisons."

// The extra column has an explicit named type. It is never inferred from an
// anonymous dictionary or represented as a user-supplied SQL type string.
type DuckDBEnum struct {
	Name   string   `json:"name"`
	Column string   `json:"column"`
	Labels []string `json:"labels"`
}

func (e DuckDBEnum) Valid() bool {
	if !duckDBProjectionName(e.Name) || !Identifier(e.Column) || len(e.Labels) == 0 || len(e.Labels) > 32 {
		return false
	}
	size := len("ENUM()")
	for i, label := range e.Labels {
		if len(label) > 512 || !utf8.ValidString(label) || strings.ContainsRune(label, 0) || slices.Contains(e.Labels[:i], label) {
			return false
		}
		size += 2 + len(label) + strings.Count(label, "'")
		if i > 0 {
			size += 2
		}
	}
	return size <= 16<<10
}

func (e DuckDBEnum) Observed() ObservedColumn {
	return ObservedColumn{Name: e.Column, NativeType: "ENUM", Nullable: true}
}

func (d Draft) WithoutDuckDBEnum() Draft {
	d.DuckDBEnum = nil
	return d
}

func ValidDuckDBEnumCreate(d Draft, target Target) bool {
	e := d.DuckDBEnum
	if e == nil || !e.Valid() || len(d.Columns) >= DuckDBCreateMaxColumns ||
		!ValidDuckDBCreateConstraints(d.WithoutDuckDBEnum(), target) {
		return false
	}
	return !slices.ContainsFunc(d.Columns, func(c Column) bool { return foldDuckDBIdentifier(c.Name) == foldDuckDBIdentifier(e.Column) })
}

func (r Request) ValidDuckDBEnumCreate(command string) bool {
	return r.validDuckDBStructure(command, true) && (command != "structure.preview" || ValidDuckDBEnumCreate(*r.Draft, Target{}))
}

func DuckDBEnumIntent(c Condition) (Draft, bool) {
	e := c.DuckDBEnum
	c.DuckDBEnum = nil
	d, ok := DuckDBCreateIntent(c)
	d.DuckDBEnum = e
	return d, ok && ValidDuckDBEnumCreate(d, Target{})
}

func DuckDBEnumColumns(d Draft) []ObservedColumn {
	return append(DuckDBCreateColumns(d), d.DuckDBEnum.Observed())
}

func validDuckDBEnumObservation(b Baseline) bool {
	n := len(b.Columns)
	if n < 2 || n > DuckDBCreateMaxColumns || b.DuckDBEnum == nil || !b.DuckDBEnum.Valid() ||
		!slices.Equal(b.Limitations, []string{DuckDBEnumRisk}) || !reflect.DeepEqual(b.Columns[n-1], b.DuckDBEnum.Observed()) ||
		len(b.Indexes) != 0 || !IsDigest(b.NativeTargetID) || !validDuckDBCreatedDefinition(b.Target, b.Columns[:n-1], b.Keys) {
		return false
	}
	return !slices.ContainsFunc(b.Columns[:n-1], func(c ObservedColumn) bool {
		return foldDuckDBIdentifier(c.Name) == foldDuckDBIdentifier(b.DuckDBEnum.Column)
	})
}

func duckDBEnumObserved(before, after Baseline, c Condition) bool {
	d, ok := DuckDBEnumIntent(c)
	return ok && slices.Equal(before.Limitations, []string{DuckDBEnumLimit}) && validDuckDBEnumObservation(after) &&
		reflect.DeepEqual(d.DuckDBEnum, after.DuckDBEnum) && reflect.DeepEqual(after.Columns, DuckDBEnumColumns(d)) && reflect.DeepEqual(after.Keys, DuckDBCreateKeys(d))
}
