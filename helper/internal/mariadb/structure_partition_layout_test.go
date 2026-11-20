package mariadb

import (
	"testing"

	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBRangeLayoutRejectsUnmodeledPartitions(t *testing.T) {
	col := sc.Column{Ref: sc.Ref{Name: "id"}, Type: sc.Known(sc.TypeUse{
		Ref: sc.Ref{Name: "int"}, Modifiers: sc.Known(sc.TypeModifiers{}),
	})}
	b := tableedit.Baseline{Facts: &tableedit.Facts{Table: sc.Table{Columns: sc.Complete([]sc.Column{col})}}}
	p := func(s string) *string { return &s }
	row := func(name, ordinal, bound string) []*string {
		return []*string{p(name), p(ordinal), p("RANGE"), p("`id`"), p(bound), nil, nil, nil, p("default"), p("")}
	}
	first, last := row("p1", "1", "-10"), row("p2", "2", "MAXVALUE")
	if layout := mariaDBRangeLayoutForRows(b, [][]*string{first, last}); layout.Column != "id" || len(layout.Partitions) != 2 {
		t.Fatal("complete signed RANGE evidence rejected")
	}
	for _, mismatch := range []struct {
		field int
		value string
	}{
		{0, "p1"}, {1, "3"}, {2, "HASH"}, {3, "id+1"}, {4, "-11"}, {5, "child"}, {6, "KEY"},
	} {
		bad := append([]*string(nil), last...)
		bad[mismatch.field] = p(mismatch.value)
		if layout := mariaDBRangeLayoutForRows(b, [][]*string{first, bad}); len(layout.Partitions) != 0 {
			t.Fatal("unmodeled partition layout returned usable evidence")
		}
	}
}
