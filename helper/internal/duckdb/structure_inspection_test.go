//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"errors"
	"reflect"
	"strconv"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBStructureInspectionReadsCurrentNamesAfterRestart(t *testing.T) {
	file := schemaFixture(t, `CREATE TABLE parent(id BIGINT PRIMARY KEY,value BIGINT, later VARCHAR, extra BOOLEAN)`,
		`CREATE TABLE child(id INTEGER PRIMARY KEY, ref BIGINT REFERENCES parent(id), label VARCHAR DEFAULT 'quoted''value', lower_label VARCHAR GENERATED ALWAYS AS (lower(label)))`,
		`CREATE UNIQUE INDEX by_value ON parent(value,id)`, `CREATE VIEW occupied AS SELECT id FROM parent`,
		`CREATE TABLE special(id BIGINT, flags BIGINT DEFAULT abs(-9))`, `INSERT INTO parent(id) VALUES(5)`)
	openOwner := func() *Session {
		settings := connection(file)
		settings.DuckDB.ReviewedWrites = true
		settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
		settings.SessionPurpose = protocol.DuckDBAtomicCreateMigrationPurpose
		session, err := Open(t.Context(), settings)
		if err != nil {
			t.Fatal(err)
		}
		return session.(*Session)
	}
	first := openOwner()
	request := tableedit.DuckDBInspection{PlanID: "plan", ExecutionID: "lost-reply",
		Device: strconv.FormatUint(uint64(uint32(first.identity.device)), 10), Inode: strconv.FormatUint(first.identity.inode, 10),
		Tables: []string{"parent", "child", "absent", "occupied", "special"}}
	first.Close()
	owner := openOwner()
	defer owner.Close()
	before := snapshotBytes(t, file)
	inspected, err := owner.InspectDuckDBStructure(t.Context(), request)
	if err != nil || !reflect.DeepEqual(inspected.Request, request) || len(inspected.Objects) != 5 {
		t.Fatal("missing structure inspection", err)
	}
	for i, expected := range []string{"table", "table", "absent", "occupied", "unsupported"} {
		o := inspected.Objects[i]
		if o.State != expected || o.Name != request.Tables[i] || (o.Definition != nil) != (expected == "table") {
			t.Fatalf("invalid result for table %d: %s", i, o.State)
		}
	}
	parent, child := inspected.Objects[0].Definition, inspected.Objects[1].Definition
	if len(parent.Columns) != 4 || parent.Columns[3].Name != "extra" || len(parent.Indexes) != 1 || !parent.Indexes[0].Unique ||
		!reflect.DeepEqual(parent.Indexes[0].Columns, []string{"value", "id"}) || len(child.Keys) != 2 ||
		child.Keys[1].Reference.Table != "parent" || child.Columns[2].DefaultExpression == nil || child.Columns[3].DuckDBGeneratedExpression == nil {
		t.Fatal("incomplete typed inspection")
	}
	for _, mutate := range []func(*tableedit.DuckDBInspection){
		func(r *tableedit.DuckDBInspection) { r.Device = "0" },
		func(r *tableedit.DuckDBInspection) { r.Inode += "0" },
		func(r *tableedit.DuckDBInspection) { r.Tables = []string{"parent", "PARENT"} },
		func(r *tableedit.DuckDBInspection) { r.ExecutionID = "" },
	} {
		bad := request
		mutate(&bad)
		if value, err := owner.InspectDuckDBStructure(t.Context(), bad); value != nil || !errors.Is(err, tableedit.ErrStale) {
			t.Fatal("accepted wrong observation owner")
		}
	}
	if !bytes.Equal(before, snapshotBytes(t, file)) || owner.TransactionStatus() != "idle" {
		t.Fatal("observation changed the selected database")
	}
}

func TestDuckDBStructureInspectionDoesNotRecoverAnAcknowledgementFromNames(t *testing.T) {
	p := newCreateMigrationProbe(t)
	settings := connection(p.actor.selected)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	settings.SessionPurpose = protocol.DuckDBAtomicCreateMigrationPurpose
	native, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	defer native.Close()
	owner := native.(*Session)
	request := tableedit.DuckDBInspection{PlanID: "plan", ExecutionID: "unknown", Device: strconv.FormatUint(uint64(uint32(owner.identity.device)), 10),
		Inode: strconv.FormatUint(owner.identity.inode, 10), Tables: []string{p.targets[0].Table, p.targets[1].Table}}
	initial, err := owner.InspectDuckDBStructure(t.Context(), request)
	if err != nil || initial.Objects[0].State != "absent" || initial.Objects[1].State != "absent" {
		t.Fatal("expected empty names", err)
	}
	// Simulate an unrelated creator after the original acknowledgement was lost.
	managedFixtureSQL(t, p.peer.conn, p.statements[0].sql)
	current, err := owner.InspectDuckDBStructure(t.Context(), request)
	if err != nil || current.Objects[0].State != "table" || current.Objects[1].State != "absent" {
		t.Fatal("current structures not independent from receipt", err)
	}
	p.absentOn(t, p.peer, 1)
}

func TestDuckDBStructureInspectionRetainsMetadataAndBothRenameNames(t *testing.T) {
	file := schemaFixture(t, `CREATE TABLE renamed(id BIGINT PRIMARY KEY, label VARCHAR DEFAULT 'item', lower_label VARCHAR GENERATED ALWAYS AS (lower(label)))`,
		`COMMENT ON TABLE renamed IS 'Inventory'`, `COMMENT ON COLUMN renamed.label IS 'quoted''value'`,
		`CREATE TABLE indexed(id BIGINT PRIMARY KEY, label VARCHAR)`,
		`CREATE INDEX by_label ON indexed ((system.main.lower(label)), id)`)
	open := func(purpose string) *Session {
		settings := connection(file)
		settings.DuckDB.ReviewedWrites = true
		settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
		settings.SessionPurpose = purpose
		physical, err := Open(t.Context(), settings)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(physical.Close)
		switch v := physical.(type) {
		case duckDBTableActionsOwner:
			return v.Session
		case duckDBReconstructionOwner:
			return v.Session
		}
		t.Fatal("unexpected owner")
		return nil
	}
	actions := open(protocol.DuckDBTableActionsPurpose)
	rebuild := open(protocol.DuckDBReconstructionPurpose)
	request := tableedit.DuckDBInspection{PlanID: "plan", ExecutionID: "lost-reply",
		Device: strconv.FormatUint(uint64(uint32(actions.identity.device)), 10), Inode: strconv.FormatUint(actions.identity.inode, 10),
		Tables: []string{"original", "renamed"}, IncludeMetadata: true}
	before := snapshotBytes(t, file)
	if _, err := rebuild.InspectDuckDBStructure(t.Context(), request); !errors.Is(err, tableedit.ErrStale) {
		t.Fatal("accepted multiple names outside table actions")
	}
	result, err := actions.InspectDuckDBStructure(t.Context(), request)
	if err != nil || len(result.Objects) != 2 || result.Objects[0].State != "absent" || result.Objects[1].Definition == nil {
		t.Fatal("missing both sides of rename", err)
	}
	def := result.Objects[1].Definition
	c := def.DuckDBComments
	if c == nil || !def.ValidComments() || c.Table == nil || *c.Table != "Inventory" || c.Columns[0] != nil ||
		c.Columns[1] == nil || *c.Columns[1] != "quoted'value" || c.Columns[2] != nil || def.Columns[1].DefaultExpression == nil || def.Columns[2].DuckDBGeneratedExpression == nil {
		t.Fatal("lost definition metadata")
	}
	request.Tables = append(request.Tables, "indexed")
	if _, err := actions.InspectDuckDBStructure(t.Context(), request); !errors.Is(err, tableedit.ErrStale) {
		t.Fatal("accepted unrelated third name")
	}
	request.Tables = []string{"indexed"}
	request.IncludeViews = true
	if _, err := actions.InspectDuckDBStructure(t.Context(), request); !errors.Is(err, tableedit.ErrStale) {
		t.Fatal("returned view inventory outside reconstruction")
	}
	request.IncludeViews = false
	result, err = rebuild.InspectDuckDBStructure(t.Context(), request)
	if err != nil || result.Objects[0].Definition == nil || len(result.Objects[0].Definition.Indexes) != 1 || result.Objects[0].Definition.Indexes[0].Definition == nil {
		t.Fatal("missing typed ART expression", err)
	}
	request.IncludeMetadata = false
	for _, name := range []string{"renamed", "indexed"} {
		request.Tables = []string{name}
		legacy, err := rebuild.InspectDuckDBStructure(t.Context(), request)
		if err != nil || legacy.Objects[0].State != "unsupported" || legacy.Objects[0].Definition != nil {
			t.Fatal("returned unnegotiated metadata", err)
		}
	}
	if !bytes.Equal(before, snapshotBytes(t, file)) {
		t.Fatal("observation changed the database")
	}
}

func requireLostCommitInspection(t *testing.T, actor *Session, settings protocol.Connection, apply tableedit.Apply,
	store *tableedit.MigrationStore, historical *tableedit.MigrationOutcome) {
	t.Helper()
	r := tableedit.DuckDBInspection{
		PlanID: apply.PlanID, ExecutionID: apply.ExecutionID, Device: strconv.FormatUint(uint64(uint32(actor.identity.device)), 10),
		Inode: strconv.FormatUint(actor.identity.inode, 10), Tables: []string{"olds", "news"},
	}
	if result, err := actor.InspectDuckDBStructure(t.Context(), r); result != nil || !errors.Is(err, tableedit.ErrStale) {
		t.Fatal("an indeterminate writer accepted a current inspection")
	}
	store.Close()
	actor.Close()
	fresh, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	snapshot, err := fresh.(*Session).InspectDuckDBStructure(t.Context(), r)
	if err != nil || snapshot == nil || len(snapshot.Objects) != 2 {
		t.Fatal("missing fresh inspection", err)
	}
	for i, expected := range []int{5, 3} {
		definition := snapshot.Objects[i].Definition
		if definition == nil || len(definition.Columns) != expected || definition.Columns[expected-1].Name != "audit\"note" {
			t.Fatal("current structure does not show the entire group")
		}
	}
	retained := store.Status()
	if !reflect.DeepEqual(retained.Outcome, historical) || retained.Outcome.State != "outcomeUnknown" {
		t.Fatal("an observation of the committed group rewrote a lost acknowledgement")
	}
}

func TestDuckDBStructureInspectionViewsKeepTheExactProjectionAfterReopen(t *testing.T) {
	file := schemaFixture(t, "CREATE TABLE witness(id BIGINT PRIMARY KEY, label VARCHAR DEFAULT 'item', initial VARCHAR GENERATED ALWAYS AS (upper(label)))",
		"COMMENT ON COLUMN witness.label IS 'public name'", "CREATE INDEX by_label ON witness ((system.main.lower(label)),id)",
		"CREATE VIEW label_view AS SELECT label AS caption,id FROM main.witness",
		"COMMENT ON VIEW label_view IS 'bound projection'")
	open := func() duckDBReconstructionOwner {
		settings := connection(file)
		settings.DuckDB.ReviewedWrites = true
		settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
		settings.SessionPurpose = protocol.DuckDBReconstructionPurpose
		session, err := Open(t.Context(), settings)
		if err != nil {
			t.Fatal(err)
		}
		return session.(duckDBReconstructionOwner)
	}
	ctx := t.Context()
	before := open()
	expected, err := before.reconstructionViews(ctx)
	if err != nil || len(expected) != 1 {
		t.Fatal("missing initial view inventory", err)
	}
	request := tableedit.DuckDBInspection{PlanID: "plan", ExecutionID: "lost-reply",
		Device: strconv.FormatUint(uint64(uint32(before.identity.device)), 10), Inode: strconv.FormatUint(before.identity.inode, 10),
		Tables: []string{"witness"}, IncludeMetadata: true, IncludeViews: true}
	before.Close()
	owner := open()
	defer owner.Close()
	inspect := func() tableedit.DuckDBInspectedObject {
		t.Helper()
		result, err := owner.InspectDuckDBStructure(ctx, request)
		if err != nil || !reflect.DeepEqual(result.Request, request) || len(result.Objects) != 1 {
			t.Fatal("incomplete view inspection", err)
		}
		return result.Objects[0]
	}
	inventory := func() []tableedit.DuckDBReconstructionView {
		t.Helper()
		d := inspect().Definition
		if d == nil || !d.ValidViews("witness") || len(d.Columns) != 3 || d.Columns[2].DuckDBGeneratedExpression == nil ||
			d.Columns[1].DefaultExpression == nil || d.DuckDBComments == nil || !d.ValidComments() ||
			len(d.Indexes) != 1 || d.Indexes[0].Definition == nil {
			t.Fatal("incomplete observation of table with metadata and views")
		}
		return *d.DuckDBViews
	}
	initial := snapshotBytes(t, file)
	if !reflect.DeepEqual(expected, inventory()) || !bytes.Equal(initial, snapshotBytes(t, file)) {
		t.Fatal("reopening the database changed the inventory")
	}
	request.IncludeViews = false
	if d := inspect().Definition; d == nil || d.DuckDBViews != nil {
		t.Fatal("legacy inspection returned an unrequested view inventory")
	}
	request.IncludeViews = true
	settings := connection(file)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	peer, err := Open(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	conn := peer.(*Session).conn
	managedFixtureSQL(t, conn, "COMMENT ON VIEW label_view IS 'new comment'")
	if got := inventory(); len(got) != 1 || got[0].DefinitionDigest == expected[0].DefinitionDigest {
		t.Fatal("changed annotation matched original projection")
	}
	managedFixtureSQL(t, conn, "DROP VIEW label_view; CREATE VIEW label_view AS SELECT label AS title,id FROM main.witness; COMMENT ON VIEW label_view IS 'bound projection'")
	if got := inventory(); len(got) != 1 || got[0].DefinitionDigest == expected[0].DefinitionDigest {
		t.Fatal("renamed projected alias matched original")
	}
	managedFixtureSQL(t, conn, "DROP VIEW label_view")
	if got := inventory(); got == nil || len(got) != 0 {
		t.Fatal("removed view did not produce an explicit empty inventory")
	}
	managedFixtureSQL(t, conn, "CREATE VIEW computed_view AS SELECT upper(label) AS caption FROM witness")
	if got := inspect(); got.State != "unsupported" || got.Definition != nil {
		t.Fatal("incomplete inventory permitted a table-only match")
	}
}
