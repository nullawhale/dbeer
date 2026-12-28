package tableedit

import (
	"reflect"
	"slices"
	"strings"
)

const DuckDBSequenceLimit = "Create a new sequence and a new table in main. Choose a BIGINT column without a default or a generated expression."
const DuckDBSequenceRisk = "Create both objects in one DuckDB transaction. The new sequence starts at 1. Future allocations may leave gaps."

// Sequence defaults are intent, never SQL supplied by a caller.
type DuckDBSequence struct {
	Name   string `json:"name"`
	Column string `json:"column"`
}

func (s DuckDBSequence) Expression() string {
	if len(s.Name) == 0 || len(s.Name) > 63 || s.Name[0] < 'a' || s.Name[0] > 'z' || !Identifier(s.Column) {
		return ""
	}
	for _, c := range s.Name[1:] {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return ""
		}
	}
	return "nextval('main." + s.Name + "')"
}

func (d Draft) WithoutDuckDBSequence() Draft {
	d.DuckDBSequence = nil
	return d
}

func ValidDuckDBSequenceCreate(d Draft, target Target) bool {
	seq := d.DuckDBSequence
	if seq == nil || seq.Expression() == "" || !ValidDuckDBCreateConstraints(d.WithoutDuckDBSequence(), target) {
		return false
	}
	for _, c := range d.Columns {
		if c.Name == seq.Column {
			return c.Type.Kind == "bigint" && c.Generated == nil && c.Identity == nil && c.Default.Kind == "none"
		}
	}
	return false
}

func (r Request) ValidDuckDBSequenceCreate(command string) bool {
	return r.validDuckDBStructure(command, true) &&
		(command != "structure.preview" || ValidDuckDBSequenceCreate(*r.Draft, Target{}))
}

func DuckDBSequenceIntent(c Condition) (Draft, bool) {
	s := c.DuckDBSequence
	c.DuckDBSequence = nil
	d, ok := DuckDBCreateIntent(c)
	d.DuckDBSequence = s
	return d, ok && ValidDuckDBSequenceCreate(d, Target{})
}

func DuckDBSequenceColumns(d Draft) []ObservedColumn {
	columns := DuckDBCreateColumns(d)
	for i := range columns {
		if columns[i].Name == d.DuckDBSequence.Column {
			expr := d.DuckDBSequence.Expression()
			columns[i].DefaultExpression = &expr
		}
	}
	return columns
}

func validDuckDBSequenceObservation(b Baseline) bool {
	columns := slices.Clone(b.Columns)
	found := false
	for i, col := range columns {
		if col.DefaultExpression == nil || !strings.HasPrefix(*col.DefaultExpression, "nextval(") {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(*col.DefaultExpression, "nextval('main."), "')")
		seq := DuckDBSequence{Name: name, Column: col.Name}
		if found || col.NativeType != "BIGINT" || col.DuckDBGeneratedExpression != nil ||
			seq.Expression() != *col.DefaultExpression {
			return false
		}
		columns[i].DefaultExpression = nil
		found = true
	}
	return found && len(b.Indexes) == 0 && IsDigest(b.NativeTargetID) && validDuckDBCreatedDefinition(b.Target, columns, b.Keys)
}

func duckDBSequenceObserved(before, after Baseline, condition Condition) bool {
	d, ok := DuckDBSequenceIntent(condition)
	return ok && slices.Equal(before.Limitations, []string{DuckDBSequenceLimit}) &&
		slices.Equal(after.Limitations, []string{DuckDBSequenceRisk}) && validDuckDBSequenceObservation(after) &&
		reflect.DeepEqual(after.Columns, DuckDBSequenceColumns(d)) && reflect.DeepEqual(after.Keys, DuckDBCreateKeys(d))
}
