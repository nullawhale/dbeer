package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBAtomicCreateColumnsWireScope(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-atomic-create-migration-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Preview json.RawMessage
		Mixed   struct{ AppendObject tableedit.MigrationObject }
		Columns struct {
			Capability, Risk    string
			DuckDBAppendColumns []tableedit.Column
		}
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || fixture.Columns.Capability != DuckDBAtomicMigrationColumnsCapability ||
		fixture.Columns.Risk != tableedit.DuckDBAtomicMigrationColumnsRisk || len(fixture.Columns.DuckDBAppendColumns) != 2 {
		t.Fatal("invalid migration columns contract", err)
	}
	preview, err := ParseCommand(fixture.Preview)
	if err != nil {
		t.Fatal(err)
	}
	draft := preview.Structure.Migration.Draft
	create := draft.Objects[0]
	for _, object := range []tableedit.MigrationObject{create, fixture.Mixed.AppendObject} {
		object.DuckDBAppendColumns = fixture.Columns.DuckDBAppendColumns
		draft.Objects = []tableedit.MigrationObject{object}
		data, err := json.Marshal(preview)
		if err != nil {
			t.Fatal(err)
		}
		command, err := ParseCommand(data)
		if err != nil || command.Structure.ValidDuckDBAtomicCreateMigration(command.Type) || !command.Structure.ValidDuckDBAtomicCreateAppend(command.Type) {
			t.Fatal("a sequence of same-table changes lost its exclusive owner", err)
		}
		var store tableedit.MigrationStore
		if _, err := store.Preview(t.Context(), nil, *draft); !errors.Is(err, tableedit.ErrInvalid) {
			t.Fatal("DuckDB-specific columns reached a generic migration", err)
		}
		for _, invalid := range []string{`null`, `[]`, `[{"name":"new","nullable":true,"type":{"kind":"blob"}}]`,
			`[{"name":"new","type":{"kind":"blob"},"nullable":false,"default":{"kind":"none"}}]`,
			`[{"name":"new","type":{"kind":"blob"},"nullable":true,"default":{"kind":"none"},"sql":"x"}]`} {
			columns, err := json.Marshal(fixture.Columns.DuckDBAppendColumns)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseCommand(bytes.Replace(data, columns, []byte(invalid), 1)); err == nil {
				t.Fatal("malformed extra columns entered the protocol")
			}
		}
		for _, alias := range []string{"ACTIVE FLAG", object.Draft.Columns[0].Name} {
			column := object.DuckDBAppendColumns[0]
			column.Name = alias
			draft.Objects[0].DuckDBAppendColumns = []tableedit.Column{object.DuckDBAppendColumns[0], column}
			if tableedit.ValidDuckDBAtomicCreateAppendDraft(*draft) {
				t.Fatal("a duplicate column was admitted")
			}
		}
		draft.Objects[0].DuckDBAppendColumns = nil
		for i := 1; i < tableedit.DuckDBAtomicMaxStatements; i++ {
			column := object.DuckDBAppendColumns[0]
			column.Name = "extra" + strconv.Itoa(i)
			draft.Objects[0].DuckDBAppendColumns = append(draft.Objects[0].DuckDBAppendColumns, column)
		}
		if !tableedit.ValidDuckDBAtomicCreateAppendDraft(*draft) {
			t.Fatal("eight same-table statements were refused")
		}
		other := create
		other.ID, other.Target.Table = "next", "next"
		draft.Objects = append(draft.Objects, other)
		if tableedit.ValidDuckDBAtomicCreateAppendDraft(*draft) {
			t.Fatal("the ninth statement was admitted")
		}
	}
}

func TestDuckDBAtomicCreateMigrationWireScope(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-atomic-create-migration-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version                      int
		Capability                   string
		Connection, Load, Preview    json.RawMessage
		Plan                         tableedit.MigrationPlan
		Outcome, RolledBack, Unknown tableedit.MigrationOutcome
		Typed                        struct {
			Capability string
			Drafts     []tableedit.Draft
		}
		Group struct {
			Capability        string
			AdditionalObjects []tableedit.MigrationObject
		}
		Mixed struct {
			Capability   string
			Load         json.RawMessage
			AppendObject tableedit.MigrationObject
		}
		AppendGroup struct {
			Capability, Risk string
			AdditionalAppend tableedit.MigrationObject
		}
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || fixture.Version != 1 || fixture.Capability != DuckDBAtomicCreateMigrationCapability {
		t.Fatal("invalid DuckDB atomic creation fixture", err)
	}
	conn, err := ParseCommand(fixture.Connection)
	if err != nil || conn.Connection == nil || conn.Connection.SessionPurpose != DuckDBAtomicCreateMigrationPurpose ||
		conn.Connection.DuckDB == nil || !conn.Connection.DuckDB.ReviewedWrites || conn.Connection.Policy == nil || conn.Connection.Policy.ReadOnly {
		t.Fatal("exact native grouped writer scope did not survive framing", err)
	}
	readOnly := *conn.Connection
	readOnly.Policy = &ExecutionPolicy{Environment: "development", ReadOnly: true}
	if readOnly.Valid() {
		t.Fatal("read-only profile was accepted as an atomic group writer")
	}
	load, err := ParseCommand(fixture.Load)
	if err != nil || load.Structure == nil || !load.Structure.ValidDuckDBAtomicCreateMigration(load.Type) {
		t.Fatal("the dedicated owner could not load exact absence", err)
	}
	preview, err := ParseCommand(fixture.Preview)
	if err != nil || preview.Structure == nil || !preview.Structure.ValidDuckDBAtomicCreateMigration(preview.Type) ||
		!fixture.Plan.DuckDBAtomicCreate || fixture.Plan.Engine != "duckdb" || len(fixture.Plan.Steps) != 2 ||
		!fixture.Outcome.DuckDBAtomicCreate || !fixture.RolledBack.DuckDBAtomicCreate || !fixture.Unknown.DuckDBAtomicCreate {
		t.Fatal("typed atomic plan or original receipt did not survive framing", err)
	}
	if fixture.Typed.Capability != DuckDBTypedStructureCreateCapability || len(fixture.Typed.Drafts) != 2 {
		t.Fatal("typed atomic migration fixture did not retain the additive contract")
	}
	for i, draft := range fixture.Typed.Drafts {
		preview.Structure.Migration.Draft.Objects[i].Draft = draft
	}
	data, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	typed, err := ParseCommand(data)
	if err != nil || typed.Structure == nil || !typed.Structure.ValidDuckDBAtomicCreateMigration(typed.Type) {
		t.Fatal("wide typed drafts were not admitted by the grouped owner", err)
	}
	if fixture.Group.Capability != DuckDBAtomicCreateGroupCapability || len(fixture.Group.AdditionalObjects) != 2 {
		t.Fatal("group fixture missing exact additive scope")
	}
	group := *typed.Structure.Migration.Draft
	group.Objects = append(append([]tableedit.MigrationObject{}, group.Objects...), fixture.Group.AdditionalObjects...)
	if !tableedit.ValidDuckDBAtomicCreateMigrationDraft(group) {
		t.Fatal("four ordered independent typed CREATEs did not survive migration admission")
	}
	group.Objects[3].Target.Table = "EXTRA FACTS"
	if tableedit.ValidDuckDBAtomicCreateMigrationDraft(group) {
		t.Fatal("a folded alias among later targets was admitted")
	}
	group.Objects[3].Target.Table = "Final facts"
	group.Objects[3].After = []string{group.Objects[2].ID}
	if !tableedit.ValidDuckDBAtomicCreateMigrationDraft(group) {
		t.Fatal("an explicit CREATE prerequisite was refused")
	}
	group.Objects[2].After = []string{group.Objects[1].ID}
	for _, invalid := range [][]string{nil, {"missing"}, {"second"}, {"first", "first"}, {group.Objects[3].ID}} {
		group.Objects[1].After = invalid
		if tableedit.ValidDuckDBAtomicCreateMigrationDraft(group) {
			t.Fatal("missing, duplicate, self or cyclic prerequisites were accepted")
		}
	}
	group.Objects[1].After = []string{}
	group.Objects[2].After = []string{}
	group.Objects[3].After = []string{}
	for len(group.Objects) < tableedit.DuckDBAtomicCreateMaxTables {
		object := group.Objects[3]
		object.ID = "additional-" + strconv.Itoa(len(group.Objects))
		object.Target.Table = object.ID
		group.Objects = append(group.Objects, object)
	}
	if !tableedit.ValidDuckDBAtomicCreateMigrationDraft(group) {
		t.Fatal("the eight-table group limit was refused")
	}
	excess := group.Objects[3]
	excess.ID, excess.Target.Table = "excess", "excess"
	group.Objects = append(group.Objects, excess)
	if tableedit.ValidDuckDBAtomicCreateMigrationDraft(group) {
		t.Fatal("a ninth table exceeded the scoped group limit")
	}
	typed.Structure.Migration.Draft.Objects[1].Draft.Keys[0].Columns[0] = "value"
	if typed.Structure.ValidDuckDBAtomicCreateMigration(typed.Type) {
		t.Fatal("typed migration admitted a non-BIGINT primary key")
	}
	existing, err := ParseCommand(fixture.Mixed.Load)
	if err != nil || fixture.Mixed.Capability != DuckDBAtomicCreateAppendCapability ||
		existing.Structure == nil || existing.Structure.ValidDuckDBAtomicCreateMigration(existing.Type) ||
		!existing.Structure.ValidDuckDBAtomicCreateAppend(existing.Type) ||
		*existing.Structure.Target != fixture.Mixed.AppendObject.Target {
		t.Fatal("existing-table load did not remain exclusive to the mixed migration owner", err)
	}
	mixed := *preview.Structure.Migration.Draft
	mixed.Objects = []tableedit.MigrationObject{mixed.Objects[0], fixture.Mixed.AppendObject}
	mixedRequest := tableedit.Request{Migration: &tableedit.MigrationRequest{Draft: &mixed}}
	if mixedRequest.ValidDuckDBAtomicCreateMigration(preview.Type) || !mixedRequest.ValidDuckDBAtomicCreateAppend(preview.Type) {
		t.Fatal("mixed CREATE and append did not require additive admission")
	}
	mixed.Objects[0], mixed.Objects[1] = mixed.Objects[1], mixed.Objects[0]
	if !mixedRequest.ValidDuckDBAtomicCreateAppend(preview.Type) {
		t.Fatal("append-first order was refused")
	}
	mixed.Objects[1].After = []string{mixed.Objects[0].ID}
	if !mixedRequest.ValidDuckDBAtomicCreateAppend(preview.Type) {
		t.Fatal("a CREATE after an append was refused")
	}
	mixed.Objects[0].After = []string{mixed.Objects[1].ID}
	if mixedRequest.ValidDuckDBAtomicCreateAppend(preview.Type) {
		t.Fatal("a cyclic mixed migration was admitted")
	}
	mixed.Objects[0].After = []string{}
	mixed.Objects[1].After = []string{}
	if fixture.AppendGroup.Capability != DuckDBAtomicCreateAppendGroupCapability || fixture.AppendGroup.Risk != tableedit.DuckDBAtomicCreateAppendGroupRisk {
		t.Fatal("invalid group append contract")
	}
	extended := tableedit.MigrationDraft{Version: 1, Objects: []tableedit.MigrationObject{
		fixture.Mixed.AppendObject, fixture.AppendGroup.AdditionalAppend,
	}, Repairs: []tableedit.MigrationRepair{}}
	if !tableedit.ValidDuckDBAtomicCreateAppendDraft(extended) || tableedit.ValidDuckDBAtomicCreateMigrationDraft(extended) {
		t.Fatal("independent appends did not require the mixed owner")
	}
	extended.Objects = append(extended.Objects, mixed.Objects[1])
	for len(extended.Objects) < tableedit.DuckDBAtomicCreateMaxTables {
		object := fixture.AppendGroup.AdditionalAppend
		object.ID = "more-" + strconv.Itoa(len(extended.Objects))
		object.Target.Table = object.ID
		extended.Objects = append(extended.Objects, object)
	}
	if !tableedit.ValidDuckDBAtomicCreateAppendDraft(extended) {
		t.Fatal("the eight-table mixed group was refused")
	}
	last := &extended.Objects[len(extended.Objects)-1]
	for i := range extended.Objects {
		for _, prerequisite := range extended.Objects[:i] {
			extended.Objects[i].After = append(extended.Objects[i].After, prerequisite.ID)
		}
	}
	if !tableedit.ValidDuckDBAtomicCreateAppendDraft(extended) {
		t.Fatal("a complete eight-table acyclic graph was refused")
	}
	extended.Objects[0].After = []string{last.ID}
	if tableedit.ValidDuckDBAtomicCreateAppendDraft(extended) {
		t.Fatal("a cycle through the last append was admitted")
	}
	extended.Objects[0].After = []string{}
	last.After = []string{}
	last.Target.Table = "SECOND SOURCE"
	if tableedit.ValidDuckDBAtomicCreateAppendDraft(extended) {
		t.Fatal("an alias for a previous append was admitted")
	}
	last.Target.Table = last.ID
	extended.Objects = append(extended.Objects, excess)
	if tableedit.ValidDuckDBAtomicCreateAppendDraft(extended) {
		t.Fatal("a ninth mixed operation entered the group")
	}
	mixed.Objects[1].Target.Table = "SENTINEL"
	if mixedRequest.ValidDuckDBAtomicCreateAppend(preview.Type) {
		t.Fatal("case aliases entered the mixed migration")
	}
	apply := tableedit.Apply{PlanID: fixture.Plan.ID, Digest: fixture.Plan.Digest, ExecutionID: fixture.Outcome.ExecutionID}
	for _, kind := range []string{"structure.preview", "structure.apply", "structure.migration.export", "structure.migration.reconcile"} {
		request := tableedit.Request{Migration: &tableedit.MigrationRequest{Apply: &apply}}
		if request.ValidDuckDBAtomicCreateMigration(kind) {
			t.Fatalf("atomic owner unexpectedly admitted %s", kind)
		}
	}
	for _, kind := range []string{"structure.migration.apply.result", "structure.migration.status.result"} {
		reply := tableedit.MigrationReply{Outcome: &fixture.Unknown}
		encoded, err := json.Marshal(Response{Type: kind, RequestID: "result", SessionID: "migration-owner", QueryID: "query",
			TransactionStatus: "unknown", Structure: &tableedit.Reply{Migration: &reply}})
		var wire map[string]json.RawMessage
		if err != nil || json.Unmarshal(encoded, &wire) != nil || wire["transactionStatus"] != nil ||
			string(wire["connected"]) != "false" || wire["structure"] == nil {
			t.Fatal("retired native owner did not preserve a decodable unknown receipt", err)
		}
	}
}
