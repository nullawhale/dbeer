package session

import (
	"context"
	"dbeer/helper/internal/mariadb"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestMariaDBNormalManagerStructureWirePreservesFullInternalProofLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	setup, e := mariadb.Open(context.Background(), settings)
	if e != nil {
		t.Fatal("native setup owner unavailable")
	}
	defer setup.Close()
	name := fmt.Sprintf("g1_wire_%d", time.Now().UnixNano())
	qualified := mariadb.QuoteIdentifier(settings.Database) + "." + mariadb.QuoteIdentifier(name)
	defer setup.Execute(context.Background(), protocol.Command{SQL: "DROP TABLE IF EXISTS " + qualified})
	manager := New(mariadb.Open)
	defer manager.Close()
	settings.SessionPurpose = "structure"
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	submit(t, manager, protocol.Command{Type: "connect", RequestID: "open-wire", Connection: &settings})
	connected := receive(t, manager)
	if connected.Type != "connect.result" || slices.Contains(connected.Capabilities, protocol.StructureDestructiveCapability) {
		t.Fatal("test must exercise the honest partial capability contract")
	}
	run := func(c protocol.Command) protocol.Response {
		t.Helper()
		c.SessionID = connected.SessionID
		c.RequestID = tableedit.Token()
		if c.QueryID == "" {
			c.QueryID = tableedit.Token()
		}
		submit(t, manager, c)
		return mariaDBManagerTerminal(t, manager)
	}
	target := tableedit.Target{Schema: settings.Database, Table: name, Create: true}
	loaded := run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target}})
	if loaded.Structure == nil || loaded.Structure.Baseline == nil || loaded.Structure.Baseline.Columns == nil {
		t.Fatal("missing-target empty summary is not a valid native array")
	}
	draft := tableedit.Draft{Columns: []tableedit.Column{{Name: "id", Type: tableedit.DataType{Kind: "bigint"}, Default: tableedit.Default{Kind: "none"}}, {Name: "payload", Type: tableedit.DataType{Kind: "varchar", Length: 40}, Nullable: true, Default: tableedit.Default{Kind: "none"}}}}
	preview := run(protocol.Command{Type: "structure.preview", Structure: &tableedit.Request{BaselineID: loaded.Structure.Baseline.ID, Draft: &draft}})
	if preview.Structure == nil || preview.Structure.Plan == nil {
		t.Fatal("normal native CREATE preview unavailable")
	}
	plan := preview.Structure.Plan
	apply := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
	assessment := run(protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &apply}}})
	if assessment.Assessment == nil || assessment.Assessment.Decision != "confirm" {
		t.Fatal("exact native CREATE review unavailable")
	}
	applied := run(protocol.Command{Type: "structure.apply", Authorization: assessment.Assessment.Authorization, Structure: &tableedit.Request{Apply: &apply}})
	if applied.Structure == nil || applied.Structure.Outcome == nil || applied.Structure.Outcome.State != "applied" || applied.Structure.Outcome.Observed == nil {
		t.Fatal("acknowledged native CREATE did not retain an observed wire outcome")
	}
	observed := applied.Structure.Outcome.Observed
	check := func(b *tableedit.Baseline) {
		t.Helper()
		for _, c := range b.Columns {
			if c.Unsigned != nil || c.Charset != nil || c.Collation != nil {
				t.Fatal("unadvertised version4 observed fields crossed normal response boundary")
			}
		}
	}
	check(observed)
	encoded, e := json.Marshal(applied)
	if e != nil || len(encoded) == 0 {
		t.Fatal("acknowledged native outcome cannot be encoded")
	}
	full, e := setup.(tableedit.Adapter).StructureLoad(context.Background(), tableedit.Target{Schema: settings.Database, Table: name})
	if e != nil || full.Columns[0].Unsigned == nil || full.Columns[1].Charset == nil || full.Fingerprint != observed.Fingerprint {
		t.Fatal("wire projection weakened or changed full native preservation proof")
	}
	status := run(protocol.Command{Type: "structure.status", Structure: &tableedit.Request{}})
	if status.Structure == nil || status.Structure.Outcome == nil || status.Structure.Outcome.State != "applied" || status.Structure.Outcome.Observed == nil {
		t.Fatal("retained acknowledgement/status lost after response projection")
	}
	check(status.Structure.Outcome.Observed)
	if replay := run(protocol.Command{Type: "structure.apply", Authorization: assessment.Assessment.Authorization, Structure: &tableedit.Request{Apply: &apply}}); replay.Category != "policy" {
		t.Fatal("wire projection altered one-use authority")
	}
}

func TestMariaDBManagerSignednessUsesScopedCapabilityLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native signedness setup owner unavailable")
	}
	defer setup.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("g1_signedness_wire_%d", time.Now().UnixNano())}
	q := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + q})
	for _, sql := range []string{"CREATE TABLE " + q + " (id INT PRIMARY KEY, amount BIGINT, note VARCHAR(20)) ENGINE=InnoDB", "INSERT INTO " + q + " VALUES (1,9223372036854775807,'retained'),(2,NULL,NULL)"} {
		if reply := setup.Execute(ctx, protocol.Command{SQL: sql}); reply.Type != "query.result" {
			t.Fatal("native signedness fixture could not be prepared")
		}
	}
	manager := New(mariadb.Open)
	defer manager.Close()
	settings.SessionPurpose = "structure"
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
	connected := receive(t, manager)
	if connected.Type != "connect.result" || !slices.Contains(connected.Capabilities, protocol.StructureMariaDBSignednessCapability) || slices.Contains(connected.Capabilities, protocol.StructureDestructiveCapability) {
		t.Fatal("signedness did not advertise its independent capability")
	}
	if !slices.Contains(connected.Capabilities, protocol.StructureMariaDBIntegerNarrowingCapability) {
		t.Fatal("integer narrowing did not advertise its scoped capability")
	}
	run := func(command protocol.Command) protocol.Response {
		t.Helper()
		command.SessionID, command.RequestID, command.QueryID = connected.SessionID, tableedit.Token(), tableedit.Token()
		submit(t, manager, command)
		deadline := time.NewTimer(30 * time.Second)
		defer deadline.Stop()
		for {
			select {
			case reply, ok := <-manager.Responses():
				if !ok || reply.RequestID != command.RequestID {
					t.Fatal("signedness owner lost its matching reply")
				}
				if reply.Type != "query.started" {
					return reply
				}
			case <-deadline.C:
				t.Fatalf("signedness manager timed out during %s", command.Type)
			}
		}
	}
	checkColumns := func(b *tableedit.Baseline, unsigned bool) {
		t.Helper()
		if b == nil || len(b.Columns) != 3 || b.Columns[0].Unsigned != nil || b.Columns[1].Unsigned == nil || *b.Columns[1].Unsigned != unsigned || b.Columns[2].Unsigned != nil || b.Columns[2].Charset != nil || b.Columns[2].Collation != nil {
			t.Fatal("wire metadata did not expose only the proven independent signedness column")
		}
	}
	legacyLoad := run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target}})
	if legacyLoad.Structure == nil || legacyLoad.Structure.Baseline == nil || len(legacyLoad.Structure.Baseline.Columns) != 3 || legacyLoad.Structure.Baseline.Columns[1].Unsigned != nil {
		t.Fatal("legacy load projected a signedness control field")
	}
	loaded := run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target, ObserveMariaDBSignedness: true}})
	if loaded.Structure == nil {
		t.Fatal("native signedness baseline is missing")
	}
	checkColumns(loaded.Structure.Baseline, false)
	unsigned := true
	draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "amount", Unsigned: &unsigned}}}
	preview := func() protocol.Response {
		return run(protocol.Command{Type: "structure.preview", Structure: &tableedit.Request{BaselineID: loaded.Structure.Baseline.ID, Draft: &draft}})
	}
	draft.Changes[0].Type = &tableedit.DataType{Kind: "bigint"}
	if refused := preview(); refused.Type != "error" {
		t.Fatal("a mixed signedness and type conversion crossed the normal manager boundary")
	}
	draft.Changes[0].Type = nil
	prepared := preview()
	if prepared.Structure == nil || prepared.Structure.Plan == nil || len(prepared.Structure.Plan.ValidationChecks) != 1 {
		t.Fatal("native signedness preview is missing")
	}
	plan := prepared.Structure.Plan
	request := func(operation string) (tableedit.Apply, string) {
		t.Helper()
		execution := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
		assessment := run(protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: operation, Structure: &execution}}})
		if assessment.Assessment == nil || assessment.Assessment.Decision != "confirm" || assessment.Assessment.Authorization == "" {
			t.Fatal("exact signedness operation approval unavailable")
		}
		return execution, assessment.Assessment.Authorization
	}
	validation, authorization := request("structure.validate")
	validated := run(protocol.Command{Type: "structure.validate", Authorization: authorization, Structure: &tableedit.Request{Validation: &validation}})
	if validated.Structure == nil || validated.Structure.Validation == nil || len(validated.Structure.Validation.Checks) != 1 || validated.Structure.Validation.Checks[0].State != "passed" {
		t.Fatal("read-only range validation was not retained through ordinary wire dispatch")
	}
	execution, authorization := request("structure.apply")
	applied := run(protocol.Command{Type: "structure.apply", Authorization: authorization, Structure: &tableedit.Request{Apply: &execution, ObserveMariaDBSignedness: true}})
	if applied.Structure == nil || applied.Structure.Outcome == nil || applied.Structure.Outcome.State != "applied" {
		t.Fatal("signedness apply receipt is missing")
	}
	checkColumns(applied.Structure.Outcome.Observed, true)
	legacyStatus := run(protocol.Command{Type: "structure.status", Structure: &tableedit.Request{}})
	if legacyStatus.Structure == nil || legacyStatus.Structure.Outcome == nil || legacyStatus.Structure.Outcome.ExecutionID != execution.ExecutionID ||
		legacyStatus.Structure.Outcome.Observed == nil || len(legacyStatus.Structure.Outcome.Observed.Columns) != 3 || legacyStatus.Structure.Outcome.Observed.Columns[1].Unsigned != nil {
		t.Fatal("legacy status projected signedness facts or lost the receipt")
	}
	status := run(protocol.Command{Type: "structure.status", Structure: &tableedit.Request{ObserveMariaDBSignedness: true}})
	if status.Structure == nil || status.Structure.Outcome == nil || status.Structure.Outcome.ExecutionID != execution.ExecutionID {
		t.Fatal("signedness original-owner status lost the acknowledged execution")
	}
	checkColumns(status.Structure.Outcome.Observed, true)
	if replay := run(protocol.Command{Type: "structure.apply", Authorization: authorization, Structure: &tableedit.Request{Apply: &execution}}); replay.Category != "policy" {
		t.Fatal("signedness approval could be replayed")
	}

	target.Table += "_narrow"
	narrow := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + narrow})
	for _, sql := range []string{"CREATE TABLE " + narrow + " (amount BIGINT) ENGINE=InnoDB", "INSERT INTO " + narrow + " VALUES (-2147483648),(2147483647),(NULL)"} {
		if reply := setup.Execute(ctx, protocol.Command{SQL: sql}); reply.Type != "query.result" {
			t.Fatal("native narrowing fixture could not be prepared")
		}
	}
	loaded = run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target}})
	if loaded.Structure == nil || loaded.Structure.Baseline == nil || loaded.Structure.Baseline.Columns[0].Unsigned != nil ||
		loaded.Structure.Baseline.Columns[0].MariaDBIntegerNarrowingDefinition != "" {
		t.Fatal("ordinary narrowing load did not preserve the legacy summary boundary")
	}
	draft.Changes[0] = tableedit.ColumnChange{Name: "amount", Type: &tableedit.DataType{Kind: "integer"}}
	if denied := preview(); denied.Type != "error" || denied.Category != "unsupported" {
		t.Fatal("legacy owner admitted a narrowing preview without an opted load")
	}
	loaded = run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target, ObserveMariaDBIntegerNarrowing: true}})
	if loaded.Structure == nil || loaded.Structure.Baseline == nil ||
		loaded.Structure.Baseline.Columns[0].MariaDBIntegerNarrowingDefinition != "`amount` INT DEFAULT NULL" {
		t.Fatal("the opted load did not expose the reviewed narrowing candidate")
	}
	prepared = preview()
	if prepared.Structure == nil || prepared.Structure.Plan == nil || len(prepared.Structure.Plan.ValidationChecks) != 1 ||
		prepared.Structure.Plan.ValidationChecks[0].ID != "mariadb-bigint-int-range" {
		t.Fatal("exact narrowing was unavailable through normal manager Preview")
	}
	plan = prepared.Structure.Plan
	validation, authorization = request("structure.validate")
	validated = run(protocol.Command{Type: "structure.validate", Authorization: authorization, Structure: &tableedit.Request{Validation: &validation}})
	if validated.Structure == nil || validated.Structure.Validation == nil || len(validated.Structure.Validation.Checks) != 1 || validated.Structure.Validation.Checks[0].State != "passed" {
		t.Fatal("normal manager lost narrowing range validation")
	}
	execution, authorization = request("structure.apply")
	applied = run(protocol.Command{Type: "structure.apply", Authorization: authorization, Structure: &tableedit.Request{Apply: &execution}})
	if applied.Structure == nil || applied.Structure.Outcome == nil || applied.Structure.Outcome.State != "applied" ||
		applied.Structure.Outcome.Observed == nil || applied.Structure.Outcome.Observed.Columns[0].NativeType != "int(11)" {
		t.Fatal("normal manager lost the verified narrowing observation")
	}
	status = run(protocol.Command{Type: "structure.status", Structure: &tableedit.Request{}})
	if status.Structure == nil || status.Structure.Outcome == nil || status.Structure.Outcome.ExecutionID != execution.ExecutionID ||
		status.Structure.Outcome.Observed == nil || status.Structure.Outcome.Observed.Columns[0].NativeType != "int(11)" ||
		status.Structure.Outcome.Observed.Columns[0].MariaDBIntegerNarrowingDefinition != "" {
		t.Fatal("original-owner status lost the narrowing receipt")
	}
	if replay := run(protocol.Command{Type: "structure.apply", Authorization: authorization, Structure: &tableedit.Request{Apply: &execution}}); replay.Category != "policy" {
		t.Fatal("narrowing approval could be replayed")
	}

	target.Table += "_charset"
	charsetTable := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + charsetTable})
	for _, sql := range []string{
		"CREATE TABLE " + charsetTable + " (id INT PRIMARY KEY, label VARCHAR(40) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci",
		"INSERT INTO " + charsetTable + " VALUES (1,CONVERT(X'E282AC' USING utf8mb4)),(2,NULL)",
	} {
		if reply := setup.Execute(ctx, protocol.Command{SQL: sql}); reply.Type != "query.result" {
			t.Fatal("native charset fixture could not be prepared")
		}
	}
	if !slices.Contains(connected.Capabilities, protocol.StructureMariaDBCharsetCapability) {
		t.Fatal("missing dedicated charset capability")
	}
	loaded = run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target}})
	if loaded.Structure == nil || loaded.Structure.Baseline == nil || loaded.Structure.Baseline.Columns[1].MariaDBCharset != "" {
		t.Fatal("a legacy load exposed the new charset actuator")
	}
	charset := "latin1"
	draft.Changes[0] = tableedit.ColumnChange{Name: "label", Charset: &charset, Collation: &tableedit.TypeReference{Name: "latin1_bin"}}
	if denied := preview(); denied.Type != "error" || denied.Category != "unsupported" {
		t.Fatal("the legacy owner could preview charset COPY")
	}
	loaded = run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target, ObserveMariaDBCharset: true}})
	if loaded.Structure == nil || loaded.Structure.Baseline == nil || loaded.Structure.Baseline.Columns[1].MariaDBCharset != "utf8mb4" ||
		loaded.Structure.Baseline.Columns[0].MariaDBCharset != "" {
		t.Fatal("the opted owner did not observe the exact eligible column")
	}
	prepared = preview()
	if prepared.Structure == nil || prepared.Structure.Plan == nil || len(prepared.Structure.Plan.ValidationChecks) != 1 ||
		prepared.Structure.Plan.ValidationChecks[0].ID != "mariadb-charset-roundtrip" {
		t.Fatal("the opted owner could not review the conversion")
	}
	plan = prepared.Structure.Plan
	validation, authorization = request("structure.validate")
	validated = run(protocol.Command{Type: "structure.validate", Authorization: authorization, Structure: &tableedit.Request{Validation: &validation}})
	if validated.Structure == nil || validated.Structure.Validation == nil || len(validated.Structure.Validation.Checks) != 1 ||
		validated.Structure.Validation.Checks[0].State != "passed" {
		t.Fatal("normal manager lost charset round-trip evidence")
	}
	checkBytes := func(charset, encoded string) {
		t.Helper()
		observed := setup.Execute(ctx, protocol.Command{SQL: "SELECT CHARSET(label),HEX(label) FROM " + charsetTable + " WHERE id=1"})
		if observed.Type != "query.result" || len(observed.Rows) != 1 || len(observed.Rows[0]) != 2 ||
			observed.Rows[0][0] == nil || *observed.Rows[0][0] != charset || observed.Rows[0][1] == nil || *observed.Rows[0][1] != encoded {
			t.Fatal("native charset or encoded bytes disagree with the reviewed phase")
		}
	}
	checkBytes("utf8mb4", "E282AC")
	execution, authorization = request("structure.apply")
	applied = run(protocol.Command{Type: "structure.apply", Authorization: authorization, Structure: &tableedit.Request{Apply: &execution}})
	status = run(protocol.Command{Type: "structure.status", Structure: &tableedit.Request{}})
	if applied.Structure == nil || applied.Structure.Outcome == nil || applied.Structure.Outcome.State != "applied" ||
		applied.Structure.Outcome.Observed == nil || applied.Structure.Outcome.Observed.Columns[1].MariaDBCharset != "" ||
		status.Structure == nil || status.Structure.Outcome == nil || status.Structure.Outcome.ExecutionID != execution.ExecutionID ||
		status.Structure.Validation == nil || status.Structure.Validation.ExecutionID != validation.ExecutionID {
		t.Fatal("original status lost the retained charset outcome or validation")
	}
	checkBytes("latin1", "80")
	if replay := run(protocol.Command{Type: "structure.apply", Authorization: authorization, Structure: &tableedit.Request{Apply: &execution}}); replay.Category != "policy" {
		t.Fatal("charset approval could be replayed")
	}
}

func TestMariaDBManagerReviewedVarcharWidenLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native VARCHAR setup owner unavailable")
	}
	defer setup.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("g1_widen_wire_%d", time.Now().UnixNano())}
	q := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + q})
	if result := setup.Execute(ctx, protocol.Command{SQL: "CREATE TABLE " + q + " (n INT, v VARCHAR(32) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL) ENGINE=InnoDB ROW_FORMAT=DYNAMIC DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci"}); result.Type != "query.result" {
		t.Fatal("native VARCHAR fixture could not be prepared")
	}
	manager := New(mariadb.Open)
	defer manager.Close()
	submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
	query := receive(t, manager)
	if query.Type != "connect.result" || slices.Contains(query.Capabilities, protocol.StructureMariaDBVarcharWidenCapability) {
		t.Fatal("ordinary SQL owner acquired the dedicated VARCHAR actuator")
	}
	settings.SessionPurpose = "structure"
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
	owner := receive(t, manager)
	if owner.Type != "connect.result" || !slices.Contains(owner.Capabilities, protocol.StructureMariaDBVarcharWidenCapability) ||
		slices.Contains(owner.Capabilities, protocol.StructureDestructiveCapability) {
		t.Fatal("structure owner lacks the isolated VARCHAR capability")
	}
	run := func(command protocol.Command) protocol.Response {
		t.Helper()
		command.SessionID, command.RequestID, command.QueryID = owner.SessionID, tableedit.Token(), tableedit.Token()
		submit(t, manager, command)
		if command.Type == "structure.apply" && command.Authorization != "" {
			return mariaDBManagerTerminalWithin(t, manager, 10*time.Second)
		}
		return mariaDBManagerTerminal(t, manager)
	}
	load := func(opted bool) *tableedit.Baseline {
		t.Helper()
		reply := run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target, ObserveMariaDBVarcharWiden: opted}})
		if reply.Structure == nil || reply.Structure.Baseline == nil || len(reply.Structure.Baseline.Columns) != 2 ||
			(reply.Structure.Baseline.Columns[1].MariaDBVarcharWidenCollation == "utf8mb4_bin") != opted ||
			reply.Structure.Baseline.Columns[0].MariaDBVarcharWidenCollation != "" {
			t.Fatal("the wire projection did not isolate the VARCHAR evidence")
		}
		return reply.Structure.Baseline
	}
	b := load(false)
	draft := tableedit.Draft{AuthoringVersion: 2, Changes: []tableedit.ColumnChange{{Name: "v", Type: &tableedit.DataType{Kind: "varchar", Length: 60}}}}
	preview := func() protocol.Response {
		return run(protocol.Command{Type: "structure.preview", Structure: &tableedit.Request{BaselineID: b.ID, Draft: &draft}})
	}
	if legacy := preview(); legacy.Structure == nil || legacy.Structure.Plan == nil {
		t.Fatal("legacy widening was changed")
	}
	draft.MariaDBVarcharWiden = true
	if refused := preview(); refused.Type != "error" || refused.Category != "unsupported" {
		t.Fatal("locked widening was permitted without an opted-in owner baseline")
	}
	b = load(true)
	reviewed := preview()
	if reviewed.Structure == nil || reviewed.Structure.Plan == nil || len(reviewed.Structure.Plan.SQL) != 1 ||
		len(reviewed.Structure.Plan.ValidationChecks) != 0 || reviewed.Structure.Plan.Destructive {
		t.Fatal("the opted-in owner could not prepare the dedicated widening")
	}
	plan := reviewed.Structure.Plan
	execution := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
	assessment := run(protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &execution}}})
	if assessment.Assessment == nil || assessment.Assessment.Decision != "confirm" || assessment.Assessment.Authorization == "" {
		t.Fatal("the reviewed operation did not receive exact authorization")
	}
	authorization := assessment.Assessment.Authorization
	command := protocol.Command{Type: "structure.apply", Authorization: authorization, Structure: &tableedit.Request{Apply: &execution}}
	for _, response := range []protocol.Response{run(command), run(protocol.Command{Type: "structure.status", Structure: &tableedit.Request{}})} {
		if response.Structure == nil || response.Structure.Outcome == nil || response.Structure.Outcome.State != "applied" ||
			response.Structure.Outcome.ExecutionID != execution.ExecutionID || response.Structure.Outcome.Observed == nil ||
			response.Structure.Outcome.Observed.Columns[1].NativeType != "varchar(60)" ||
			response.Structure.Outcome.Observed.Columns[1].MariaDBVarcharWidenCollation != "" {
			t.Fatal("original owner did not retain the exact marker-free result")
		}
	}
	if replay := run(command); replay.Category != "policy" {
		t.Fatal("the widening authorization could be replayed")
	}
}

func TestMariaDBManagerReviewedVarcharNarrowingLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	peer, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native VARCHAR setup owner unavailable")
	}
	defer peer.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("g1_narrow_wire_%d", time.Now().UnixNano())}
	q := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	defer peer.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + q})
	setup := func(sql string) {
		t.Helper()
		if result := peer.Execute(ctx, protocol.Command{SQL: sql}); result.Type != "query.result" {
			t.Fatal("fixture statement failed")
		}
	}
	setup("CREATE TABLE " + q + " (id INT PRIMARY KEY, label VARCHAR(63) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL) ENGINE=InnoDB ROW_FORMAT=DYNAMIC DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci")
	setup("INSERT INTO " + q + " VALUES (1,REPEAT(_utf8mb4 0xF09F8C8D,32)),(2,NULL),(3,'')")
	manager := New(mariadb.Open)
	defer manager.Close()
	submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
	generic := mariaDBManagerTerminal(t, manager)
	if generic.Type != "connect.result" || slices.Contains(generic.Capabilities, protocol.StructureMariaDBVarcharNarrowingCapability) {
		t.Fatal("ordinary SQL owner acquired the dedicated narrowing scope")
	}
	settings.SessionPurpose = "structure"
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
	owner := mariaDBManagerTerminal(t, manager)
	if owner.Type != "connect.result" || !slices.Contains(owner.Capabilities, protocol.StructureMariaDBVarcharNarrowingCapability) ||
		slices.Contains(owner.Capabilities, protocol.StructureDestructiveCapability) {
		t.Fatal("structure owner did not get the narrowly scoped capability")
	}
	run := func(command protocol.Command) protocol.Response {
		t.Helper()
		command.SessionID, command.RequestID, command.QueryID = owner.SessionID, tableedit.Token(), tableedit.Token()
		submit(t, manager, command)
		return mariaDBManagerTerminal(t, manager)
	}
	load := func(opted bool) *tableedit.Baseline {
		t.Helper()
		reply := run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target, ObserveMariaDBVarcharNarrowing: opted}})
		if reply.Structure == nil || reply.Structure.Baseline == nil || len(reply.Structure.Baseline.Columns) != 2 ||
			reply.Structure.Baseline.Columns[0].MariaDBVarcharNarrowingAvailable ||
			reply.Structure.Baseline.Columns[1].MariaDBVarcharNarrowingAvailable != opted {
			t.Fatal("legacy or opted-in VARCHAR projection mismatch")
		}
		return reply.Structure.Baseline
	}
	b := load(false)
	draft := tableedit.Draft{Columns: []tableedit.Column{}, AuthoringVersion: 4, AllowDestructive: true, MariaDBVarcharNarrowing: true,
		Changes: []tableedit.ColumnChange{{Name: "label", Type: &tableedit.DataType{Kind: "varchar", Length: 32}}}}
	preview := func() protocol.Response {
		return run(protocol.Command{Type: "structure.preview", Structure: &tableedit.Request{BaselineID: b.ID, Draft: &draft}})
	}
	if denied := preview(); denied.Type != "error" || denied.Category != "unsupported" {
		t.Fatal("normal V4 route accepted the scoped draft without a dedicated load")
	}
	review := func() *tableedit.Plan {
		t.Helper()
		b = load(true)
		reply := preview()
		if reply.Structure == nil || reply.Structure.Plan == nil || !reply.Structure.Plan.Destructive ||
			len(reply.Structure.Plan.ValidationChecks) != 1 || reply.Structure.Plan.ValidationChecks[0].ID != "mariadb-varchar-length" {
			t.Fatal("the exact dedicated validation plan was unavailable")
		}
		return reply.Structure.Plan
	}
	assess := func(kind, expectedKind string, request tableedit.Apply) string {
		t.Helper()
		r := run(protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: kind, Structure: &request}}})
		if r.Assessment == nil || r.Assessment.Decision != "confirm" || r.Assessment.Authorization == "" ||
			len(r.Assessment.Operations) != 1 || r.Assessment.Operations[0].Kind != expectedKind {
			t.Fatal("reviewed plan did not receive an operation-scoped grant")
		}
		return r.Assessment.Authorization
	}
	plan := review()
	validation := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
	validationGrant := assess("structure.validate", "read", validation)
	check := run(protocol.Command{Type: "structure.validate", Authorization: validationGrant, Structure: &tableedit.Request{Validation: &validation}})
	if check.Structure == nil || check.Structure.Validation == nil || len(check.Structure.Validation.Checks) != 1 ||
		check.Structure.Validation.Checks[0].InvalidRows == nil || *check.Structure.Validation.Checks[0].InvalidRows != "0" {
		t.Fatal("read-only length validation did not retain the exact count")
	}
	wrong := run(protocol.Command{Type: "structure.apply", Authorization: validationGrant, Structure: &tableedit.Request{Apply: &validation}})
	if wrong.Type != "error" || wrong.Category != "policy" {
		t.Fatal("read-only grant could be used for COPY")
	}
	apply := func(p *tableedit.Plan, step string) *tableedit.Outcome {
		t.Helper()
		request := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
		grant := assess("structure.apply", "destructive", request)
		command := protocol.Command{Type: "structure.apply", Authorization: grant, Structure: &tableedit.Request{Apply: &request}}
		executed := run(command)
		retained := run(protocol.Command{Type: "structure.status", Structure: &tableedit.Request{}})
		if executed.Structure == nil || executed.Structure.Outcome == nil || retained.Structure == nil || retained.Structure.Outcome == nil ||
			len(executed.Structure.Outcome.Steps) != 1 || executed.Structure.Outcome.Steps[0].State != step ||
			executed.Structure.Outcome.ExecutionID != request.ExecutionID || retained.Structure.Outcome.ExecutionID != request.ExecutionID ||
			!reflect.DeepEqual(executed.Structure.Outcome, retained.Structure.Outcome) {
			t.Fatal("original owner did not retain the requested terminal receipt")
		}
		if replay := run(command); replay.Type != "error" || replay.Category != "policy" {
			t.Fatal("native narrowing grant could be replayed")
		}
		return executed.Structure.Outcome
	}
	setup("INSERT INTO " + q + " VALUES (4,REPEAT(' ',33))")
	if stopped := apply(plan, "notStarted"); stopped.State != "failed" || stopped.Observed != nil || stopped.RefreshError == "" {
		t.Fatal("post-validation over-length row did not prevent COPY under lock")
	}
	setup("DELETE FROM " + q + " WHERE id=4")
	if completed := apply(review(), "applied"); completed.Observed == nil || completed.Observed.Columns[1].NativeType != "varchar(32)" ||
		completed.Observed.Columns[1].MariaDBVarcharNarrowingAvailable || completed.RefreshError != "" {
		t.Fatal("narrowing receipt did not retain verified marker-free metadata")
	}
}

func TestMariaDBManagerReviewedDecimalNarrowingLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	peer, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native DECIMAL setup owner unavailable")
	}
	defer peer.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("g1_decimal_wire_%d", time.Now().UnixNano())}
	q := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	defer peer.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + q})
	setup := func(sql string) {
		t.Helper()
		if result := peer.Execute(ctx, protocol.Command{SQL: sql}); result.Type != "query.result" {
			t.Fatal("fixture statement failed")
		}
	}
	setup("CREATE TABLE " + q + " (id INT PRIMARY KEY, amount DECIMAL(50,20) DEFAULT NULL) ENGINE=InnoDB ROW_FORMAT=DYNAMIC")
	setup("INSERT INTO " + q + " VALUES (1,9999999999999999999999.99999999999999999900),(2,NULL),(3,-0.12345678901234567800)")
	manager := New(mariadb.Open)
	defer manager.Close()
	submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
	generic := mariaDBManagerTerminal(t, manager)
	if generic.Type != "connect.result" || slices.Contains(generic.Capabilities, protocol.StructureMariaDBDecimalNarrowingCapability) {
		t.Fatal("ordinary SQL owner acquired the dedicated narrowing scope")
	}
	settings.SessionPurpose = "structure"
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
	owner := mariaDBManagerTerminal(t, manager)
	if owner.Type != "connect.result" || !slices.Contains(owner.Capabilities, protocol.StructureMariaDBDecimalNarrowingCapability) ||
		slices.Contains(owner.Capabilities, protocol.StructureDestructiveCapability) {
		t.Fatal("structure owner did not get the narrowly scoped capability")
	}
	run := func(command protocol.Command) protocol.Response {
		t.Helper()
		command.SessionID, command.RequestID, command.QueryID = owner.SessionID, tableedit.Token(), tableedit.Token()
		submit(t, manager, command)
		return mariaDBManagerTerminal(t, manager)
	}
	load := func(opted bool) *tableedit.Baseline {
		t.Helper()
		reply := run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target, ObserveMariaDBDecimalNarrowing: opted}})
		if reply.Structure == nil || reply.Structure.Baseline == nil || len(reply.Structure.Baseline.Columns) != 2 ||
			reply.Structure.Baseline.Columns[0].MariaDBDecimalNarrowingAvailable ||
			reply.Structure.Baseline.Columns[1].MariaDBDecimalNarrowingAvailable != opted {
			t.Fatal("legacy or opted-in DECIMAL projection mismatch")
		}
		return reply.Structure.Baseline
	}
	b := load(false)
	draft := tableedit.Draft{Columns: []tableedit.Column{}, AuthoringVersion: 4, AllowDestructive: true, MariaDBDecimalNarrowing: true,
		Changes: []tableedit.ColumnChange{{Name: "amount", Type: &tableedit.DataType{Kind: "numeric", Precision: 40, Scale: 18}}}}
	preview := func() protocol.Response {
		return run(protocol.Command{Type: "structure.preview", Structure: &tableedit.Request{BaselineID: b.ID, Draft: &draft}})
	}
	if denied := preview(); denied.Type != "error" || denied.Category != "unsupported" {
		t.Fatal("normal V4 route accepted the scoped draft without a dedicated load")
	}
	review := func() *tableedit.Plan {
		t.Helper()
		b = load(true)
		reply := preview()
		if reply.Structure == nil || reply.Structure.Plan == nil || !reply.Structure.Plan.Destructive ||
			len(reply.Structure.Plan.ValidationChecks) != 1 || reply.Structure.Plan.ValidationChecks[0].ID != "mariadb-decimal-range" {
			t.Fatal("the exact dedicated validation plan was unavailable")
		}
		return reply.Structure.Plan
	}
	assess := func(kind, expectedKind string, request tableedit.Apply) string {
		t.Helper()
		r := run(protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: kind, Structure: &request}}})
		if r.Assessment == nil || r.Assessment.Decision != "confirm" || r.Assessment.Authorization == "" ||
			len(r.Assessment.Operations) != 1 || r.Assessment.Operations[0].Kind != expectedKind {
			t.Fatal("reviewed plan did not receive an operation-scoped grant")
		}
		return r.Assessment.Authorization
	}
	plan := review()
	validation := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
	validationGrant := assess("structure.validate", "read", validation)
	check := run(protocol.Command{Type: "structure.validate", Authorization: validationGrant, Structure: &tableedit.Request{Validation: &validation}})
	if check.Structure == nil || check.Structure.Validation == nil || len(check.Structure.Validation.Checks) != 1 ||
		check.Structure.Validation.Checks[0].InvalidRows == nil || *check.Structure.Validation.Checks[0].InvalidRows != "0" {
		t.Fatal("read-only decimal validation did not retain the exact count")
	}
	wrong := run(protocol.Command{Type: "structure.apply", Authorization: validationGrant, Structure: &tableedit.Request{Apply: &validation}})
	if wrong.Type != "error" || wrong.Category != "policy" {
		t.Fatal("read-only grant could be used for COPY")
	}
	apply := func(p *tableedit.Plan, step string) *tableedit.Outcome {
		t.Helper()
		request := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
		grant := assess("structure.apply", "destructive", request)
		command := protocol.Command{Type: "structure.apply", Authorization: grant, Structure: &tableedit.Request{Apply: &request}}
		executed := run(command)
		retained := run(protocol.Command{Type: "structure.status", Structure: &tableedit.Request{}})
		if executed.Structure == nil || executed.Structure.Outcome == nil || retained.Structure == nil || retained.Structure.Outcome == nil ||
			len(executed.Structure.Outcome.Steps) != 1 || executed.Structure.Outcome.Steps[0].State != step ||
			executed.Structure.Outcome.ExecutionID != request.ExecutionID || retained.Structure.Outcome.ExecutionID != request.ExecutionID ||
			!reflect.DeepEqual(executed.Structure.Outcome, retained.Structure.Outcome) {
			t.Fatal("original owner did not retain the requested terminal receipt")
		}
		if replay := run(command); replay.Type != "error" || replay.Category != "policy" {
			t.Fatal("native narrowing grant could be replayed")
		}
		return executed.Structure.Outcome
	}
	setup("INSERT INTO " + q + " VALUES (4,0.12345678901234567891),(5,10000000000000000000000.00000000000000000000)")
	if stopped := apply(plan, "notStarted"); stopped.State != "failed" || stopped.Observed != nil || stopped.RefreshError == "" {
		t.Fatal("post-validation nonrepresentable rows did not prevent COPY under lock")
	}
	setup("DELETE FROM " + q + " WHERE id IN (4,5)")
	if completed := apply(review(), "applied"); completed.Observed == nil || completed.Observed.Columns[1].NativeType != "decimal(40,18)" ||
		completed.Observed.Columns[1].EditableType == nil ||
		*completed.Observed.Columns[1].EditableType != (tableedit.DataType{Kind: "numeric", Precision: 40, Scale: 18}) ||
		completed.Observed.Columns[1].MariaDBDecimalNarrowingAvailable || completed.RefreshError != "" {
		t.Fatal("narrowing receipt did not retain verified marker-free metadata")
	}
}
