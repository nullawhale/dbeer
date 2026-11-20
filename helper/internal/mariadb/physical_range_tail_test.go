package mariadb

import (
	"encoding/json"
	"strings"
	"testing"

	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBRangeTailRejectsUnreviewedNativeChanges(t *testing.T) {
	target := tableedit.Target{Schema: "demo", Table: "ranged"}
	defaultGroup := "default"
	prior := mariaDBRangePartition{Name: "p_low", UpperBound: "-10", NodeGroup: &defaultGroup}
	added := mariaDBRangePartition{Name: "p_tail", UpperBound: "-5", NodeGroup: &defaultGroup}
	base := func(parts []mariaDBRangePartition) tableedit.Baseline {
		t.Helper()
		data, err := json.Marshal(mariaDBRangeLayout{Column: "id", Partitions: parts})
		if err != nil {
			t.Fatal(err)
		}
		clauses := []string{}
		for _, p := range parts {
			clauses = append(clauses, mariaDBRangeTailClause(p)+" ENGINE = InnoDB")
		}
		return tableedit.Baseline{Target: target, Advanced: &tableedit.AdvancedKindSupport{Kinds: []string{"mariaDBPartitions"}},
			Facts:            &tableedit.Facts{Proof: true, Table: sc.Table{Storage: sc.Known("InnoDB")}, EngineContext: []sc.Option{{Name: mariaDBRangeLayoutFact, Value: string(data)}}},
			NativeDefinition: "CREATE TABLE `ranged` (`id` int PRIMARY KEY, `value` int, KEY `retained` (`value`)) ENGINE=InnoDB COMMENT='kept'\n PARTITION BY RANGE (`id`) (" + strings.Join(clauses, ",") + ")"}
	}
	before := base([]mariaDBRangePartition{prior})
	after := base([]mariaDBRangePartition{prior, added})
	if !mariaDBRangeTailPreserved(before, after, added) {
		t.Fatal("the exact appended negative bound was rejected")
	}
	for _, delta := range [][2]string{{"(-10)", "(-11)"}, {"`p_low`", "`p_old`"}, {"COMMENT='kept'", "COMMENT='changed'"}, {"ENGINE = InnoDB", "ENGINE = InnoDB COMMENT 'unreviewed'"}, {"KEY `retained` (`value`)", "KEY `retained` (`id`)"}} {
		changed := after
		changed.NativeDefinition = strings.Replace(changed.NativeDefinition, delta[0], delta[1], 1)
		if mariaDBRangeTailPreserved(before, changed, added) {
			t.Fatalf("unreviewed native change was accepted for %q", delta[0])
		}
	}
	changed := after
	changed.Facts = &tableedit.Facts{Proof: true, Table: after.Facts.Table, EngineContext: append(append([]sc.Option(nil), after.Facts.EngineContext...), sc.Option{Name: "unexpected", Value: "changed"})}
	if mariaDBRangeTailPreserved(before, changed, added) {
		t.Fatal("unreviewed semantic catalog change was accepted")
	}
}
