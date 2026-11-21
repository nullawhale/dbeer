package session

import (
	"dbeer/helper/internal/tableedit"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestStructureWireSummaryRetainsPrivateFactsWithoutUnadvertisedV4Fields(t *testing.T) {
	unsigned := false
	charset := "utf8mb4"
	baseline := tableedit.Baseline{Engine: "mariadb", ID: "retained", Fingerprint: strings.Repeat("a", 64), Scope: "private-scope", NativeDefinition: "private native definition", Facts: &tableedit.Facts{Proof: true}, Columns: []tableedit.ObservedColumn{{Name: "n", NativeType: "bigint(20)", Unsigned: &unsigned, CanChangeSignedness: true}, {Name: "v", NativeType: "varchar(40)", Charset: &charset, Collation: &tableedit.TypeReference{Name: "utf8mb4_bin"}}}}
	original := tableedit.Reply{Baseline: &baseline, Outcome: &tableedit.Outcome{State: "applied", Observed: &baseline, Steps: []tableedit.StepOutcome{{State: "applied"}}}}
	rawBefore, e := json.Marshal(original)
	if e != nil {
		t.Fatal(e)
	}
	projected := structureWireReply(original, tableedit.Request{})
	if projected.Baseline == &baseline || projected.Outcome == original.Outcome || projected.Outcome.Observed == &baseline {
		t.Fatal("response projection reused mutable Store wrappers")
	}
	opted := structureWireReply(original, tableedit.Request{ObserveMariaDBSignedness: true})
	for _, b := range []*tableedit.Baseline{opted.Baseline, opted.Outcome.Observed} {
		if b.Columns[0].Unsigned == nil || *b.Columns[0].Unsigned || b.Columns[1].Unsigned != nil || b.Columns[1].Charset != nil || b.Columns[1].Collation != nil {
			t.Fatal("scope marker must expose only eligible signedness facts")
		}
	}
	for _, b := range []*tableedit.Baseline{projected.Baseline, projected.Outcome.Observed} {
		if b.Fingerprint != baseline.Fingerprint || b.Scope != baseline.Scope || b.Facts != baseline.Facts || b.NativeDefinition != baseline.NativeDefinition {
			t.Fatal("wire projection changed retained proof authority")
		}
		for _, c := range b.Columns {
			if c.Unsigned != nil || c.Charset != nil || c.Collation != nil {
				t.Fatal("unadvertised version4 control field crossed the wire")
			}
		}
	}
	rawAfter, e := json.Marshal(original)
	if e != nil || !reflect.DeepEqual(rawBefore, rawAfter) || baseline.Columns[0].Unsigned == nil || baseline.Columns[1].Charset == nil {
		t.Fatal("wire projection mutated complete retained summary or observation")
	}
	if projected.Outcome.State != "applied" || projected.Outcome.Steps[0].State != "applied" {
		t.Fatal("known native acknowledgement was replaced")
	}
	baseline.Engine = "mysql"
	if structureWireReply(original, tableedit.Request{}).Baseline != &baseline {
		t.Fatal("completed old-engine rich wire contract changed")
	}
	empty := tableedit.Reply{Baseline: &tableedit.Baseline{Engine: "mariadb", Columns: []tableedit.ObservedColumn{}}}
	if structureWireReply(empty, tableedit.Request{}).Baseline.Columns == nil {
		t.Fatal("complete empty columns became JSON null")
	}
}

func TestStructureWirePartialAdvancedObservationRetainsAcknowledgement(t *testing.T) {
	b := tableedit.Baseline{Engine: "mariadb", Fingerprint: strings.Repeat("a", 64), Advanced: &tableedit.AdvancedKindSupport{Kinds: []string{"mariaDBPartitions"}}, Facts: &tableedit.Facts{Proof: true}}
	retained := tableedit.Reply{Baseline: &b, Outcome: &tableedit.Outcome{State: "applied", Observed: &b, Steps: []tableedit.StepOutcome{{State: "applied"}}}}
	projected := structureWireReply(retained, tableedit.Request{ObserveMariaDBSignedness: true})
	if projected.Baseline != nil || projected.Outcome == nil || projected.Outcome.Observed != nil || projected.Outcome.State != "applied" || projected.Outcome.Steps[0].State != "applied" || projected.Outcome.RefreshError == "" {
		t.Fatal("deferred advanced observation crossed the wire or erased known acknowledgement")
	}
	if retained.Baseline != &b || retained.Outcome.Observed != &b || retained.Outcome.RefreshError != "" || b.Advanced == nil || b.Facts == nil {
		t.Fatal("partial observation fence changed retained native evidence")
	}
}

func TestExplicitMariaDBCreateProjectionRequiresTheRetainedEngineAndScope(t *testing.T) {
	target := tableedit.Target{Schema: "fixture", Table: "new_table"}
	advanced := tableedit.NewAdvancedSupport([]string{"mariaDBAria"}, "operation", 1, true, map[string]string{})
	for i := range advanced.Operations {
		advanced.Operations[i].Available = false
	}
	advanced.Relations = []tableedit.AdvancedRelationFact{{Target: target, Kind: "table", Persistence: "permanent", StorageEngine: "Aria"}}
	b := tableedit.Baseline{Engine: "mariadb", Target: target, Advanced: advanced}
	for _, engine := range []string{"", "Aria", "MyISAM"} {
		in := tableedit.Reply{Baseline: &b, Outcome: &tableedit.Outcome{MariaDBCreateEngine: engine,
			State: "applied", Steps: []tableedit.StepOutcome{{State: "applied"}}, Observed: &b}}
		out := structureWireReply(in, tableedit.Request{MariaDBCreateEngine: engine})
		if (out.Baseline != nil) != (engine == "Aria") || (out.Outcome.Observed != nil) != (engine == "Aria") ||
			out.Outcome.State != "applied" || out.Outcome.Steps[0].State != "applied" {
			t.Fatal("an unreviewed engine crossed the wire or an acknowledgement was lost")
		}
	}
	advanced.Operations[0].Available = true
	if err := advanced.Valid("mariadb"); !err || structureWireReply(tableedit.Reply{Baseline: &b}, tableedit.Request{MariaDBCreateEngine: "Aria"}).Baseline != nil {
		t.Fatal("an editable advanced baseline crossed the explicit Create reconciliation boundary")
	}
}

func TestStructureWireAutoIncrementRemovalCandidateRequiresLoadOptIn(t *testing.T) {
	const definition = "`id` bigint(20) NOT NULL COMMENT 'kept'"
	baseline := &tableedit.Baseline{Engine: "mariadb", NativeTargetID: "123",
		Columns: []tableedit.ObservedColumn{{Name: "id", AutoIncrementRemovalCandidate: definition}}}
	retained := tableedit.Reply{Baseline: baseline, Outcome: &tableedit.Outcome{Observed: baseline}}
	for _, optIn := range []bool{false, true} {
		response := structureWireReply(retained, tableedit.Request{ObserveMariaDBAutoIncrementRemoval: optIn})
		wanted := ""
		if optIn {
			wanted = definition
		}
		if response.Baseline.Columns[0].MariaDBAutoIncrementRemovalDefinition != wanted ||
			response.Outcome.Observed.Columns[0].MariaDBAutoIncrementRemovalDefinition != "" ||
			baseline.Columns[0].MariaDBAutoIncrementRemovalDefinition != "" {
			t.Fatal("the private DDL candidate crossed an unrequested or retained response")
		}
	}
	raw, err := json.Marshal(retained)
	if err != nil || strings.Contains(string(raw), definition) || strings.Contains(string(raw), "mariaDBAutoIncrementRemovalDefinition") {
		t.Fatal("retained and migration observations must omit the internal removal candidate")
	}
}

func TestMariaDBVirtualExpressionWireObservationOptIn(t *testing.T) {
	expression := "`n` + 1"
	baseline := tableedit.Baseline{Engine: "mariadb", Columns: []tableedit.ObservedColumn{
		{Name: "g", CandidateMariaDBVirtualExpression: &expression},
		{Name: "n"},
	}}
	retained := tableedit.Reply{Baseline: &baseline, Outcome: &tableedit.Outcome{Observed: &baseline}}
	raw, err := json.Marshal(tableedit.MigrationReply{Observed: []tableedit.Baseline{baseline}})
	if err != nil || strings.Contains(string(raw), "mariaDBVirtualExpression") {
		t.Fatal("the retained marker leaked into another structure workflow")
	}
	for _, observe := range []bool{false, true} {
		reply := structureWireReply(retained, tableedit.Request{ObserveMariaDBVirtualExpression: observe})
		if (reply.Baseline.Columns[0].MariaDBVirtualExpression != nil) != observe ||
			reply.Baseline.Columns[1].MariaDBVirtualExpression != nil ||
			reply.Outcome.Observed.Columns[0].MariaDBVirtualExpression != nil ||
			retained.Baseline.Columns[0].CandidateMariaDBVirtualExpression == nil ||
			retained.Baseline.Columns[0].MariaDBVirtualExpression != nil {
			t.Fatalf("incorrect VIRTUAL expression projection for opt-in %t", observe)
		}
	}
}

func TestMariaDBCollationWireObservationOptIn(t *testing.T) {
	b := tableedit.Baseline{Engine: "mariadb", Columns: []tableedit.ObservedColumn{
		{Name: "label", CandidateMariaDBCollation: "utf8mb4_bin"},
		{Name: "other"},
	}}
	raw, err := json.Marshal(tableedit.MigrationReply{Observed: []tableedit.Baseline{b}})
	if err != nil || strings.Contains(string(raw), "mariaDBCollation") {
		t.Fatal("private collation evidence leaked outside negotiated structure load")
	}
	retained := tableedit.Reply{Baseline: &b, Outcome: &tableedit.Outcome{Observed: &b}}
	for _, observe := range []bool{false, true} {
		reply := structureWireReply(retained, tableedit.Request{ObserveMariaDBCollation: observe})
		want := ""
		if observe {
			want = "utf8mb4_bin"
		}
		if reply.Baseline.Columns[0].MariaDBCollation != want || reply.Baseline.Columns[1].MariaDBCollation != "" ||
			reply.Outcome.Observed.Columns[0].MariaDBCollation != "" || b.Columns[0].MariaDBCollation != "" ||
			b.Columns[0].CandidateMariaDBCollation != "utf8mb4_bin" {
			t.Fatal("collation observation changed or escaped the negotiated load scope")
		}
	}
}

func TestStructureWireNativeStorageAppendRetainsOnlyMatchingObservation(t *testing.T) {
	target := tableedit.Target{Schema: "fixture", Table: "t"}
	advanced := tableedit.NewAdvancedSupport([]string{"mariaDBAria"}, "operation", 1, true, map[string]string{})
	for i := range advanced.Operations {
		advanced.Operations[i].Available = false
	}
	advanced.Relations = []tableedit.AdvancedRelationFact{{Target: target, Kind: "table", Persistence: "permanent", StorageEngine: "Aria"}}
	aria := tableedit.Baseline{Engine: "mariadb", Target: target, Advanced: advanced, MariaDBNativeStorageAppendReady: true}
	ordinary := tableedit.Baseline{Engine: "mariadb", Target: target}
	for _, tc := range []struct {
		name, engine string
		observed     *tableedit.Baseline
		visible      bool
	}{
		{name: "Aria original operation", engine: "Aria", observed: &aria, visible: true},
		{name: "ordinary replacement", engine: "Aria", observed: &ordinary},
		{name: "storage replacement", engine: "MyISAM", observed: &aria},
		{name: "legacy advanced observation", observed: &aria},
		{name: "ordinary operation", observed: &ordinary, visible: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retained := tableedit.Reply{Outcome: &tableedit.Outcome{MariaDBNativeStorageAppend: tc.engine, State: "applied",
				Steps: []tableedit.StepOutcome{{State: "applied"}}, Observed: tc.observed}}
			got := structureWireReply(retained, tableedit.Request{}).Outcome
			if (got.Observed != nil) != tc.visible || (got.RefreshError == "") != tc.visible ||
				got.State != "applied" || got.Steps[0].State != "applied" {
				t.Fatalf("unexpected scoped receipt: %+v", got)
			}
			if retained.Outcome.Observed != tc.observed || retained.Outcome.RefreshError != "" {
				t.Fatal("wire projection changed retained execution evidence")
			}
		})
	}
}

func TestStructureWireNumericRebuildAvailabilityRequiresLoadOptIn(t *testing.T) {
	baseline := &tableedit.Baseline{Engine: "mariadb", CandidateMariaDBNumericRebuild: true}
	retained := tableedit.Reply{Baseline: baseline, Outcome: &tableedit.Outcome{Observed: baseline}}
	for _, opted := range []bool{false, true} {
		reply := structureWireReply(retained, tableedit.Request{ObserveMariaDBNumericRebuild: opted})
		if reply.Baseline.MariaDBNumericRebuildAvailable != opted || reply.Outcome.Observed.MariaDBNumericRebuildAvailable || baseline.MariaDBNumericRebuildAvailable {
			t.Fatal("private rebuild eligibility crossed an unrequested or retained response")
		}
	}
	raw, err := json.Marshal(retained)
	if err != nil || strings.Contains(string(raw), "mariaDBNumericRebuildAvailable") {
		t.Fatal("retained and migration observations must omit private rebuild evidence")
	}
}

func TestStructureWireAutoIncrementEnableRequiresExplicitLoadOptIn(t *testing.T) {
	const definition = "`id` bigint(20) NOT NULL AUTO_INCREMENT COMMENT 'kept'"
	baseline := &tableedit.Baseline{Engine: "mariadb", Columns: []tableedit.ObservedColumn{{Name: "id", AutoIncrementEnableCandidate: definition}}}
	retained := tableedit.Reply{Baseline: baseline, Outcome: &tableedit.Outcome{Observed: baseline}}
	for _, opted := range []bool{false, true} {
		projected := structureWireReply(retained, tableedit.Request{ObserveMariaDBAutoIncrementEnable: opted, ObserveMariaDBAutoIncrementRemoval: true, ObserveMariaDBNumericRebuild: true})
		column := projected.Baseline.Columns[0]
		if (column.MariaDBAutoIncrementEnableDefinition == definition) != opted || column.MariaDBAutoIncrementRemovalDefinition != "" ||
			projected.Outcome.Observed.Columns[0].MariaDBAutoIncrementEnableDefinition != "" {
			t.Fatal("the new candidate escaped its own baseline load projection")
		}
	}
	private, err := json.Marshal(retained)
	if err != nil || strings.Contains(string(private), "mariaDBAutoIncrementEnableDefinition") {
		t.Fatal("retained or migration observation leaked private COPY candidate")
	}
}
