package session

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
)

func TestDuckDBOperationSupportOptInAndFallback(t *testing.T) {
	var fixture struct {
		Capability   string
		Connect      json.RawMessage
		Capabilities []string
		Report       protocol.OperationSupport
	}
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-operation-support-v1.json")
	if err != nil || json.Unmarshal(data, &fixture) != nil || fixture.Capability != protocol.DuckDBOperationSupportCapability ||
		!fixture.Report.Valid() {
		t.Fatal("invalid shared operation support fixture")
	}
	command, err := protocol.ParseCommand(fixture.Connect)
	if err != nil || !command.ValidDuckDBOperationSupportRequest() {
		t.Fatal("ordinary operation support negotiation rejected")
	}
	for _, invalid := range [][]byte{
		bytes.Replace(fixture.Connect, []byte(`"duckdbOperationSupport": true`), []byte(`"duckdbOperationSupport": false`), 1),
		bytes.Replace(fixture.Connect, []byte(`"connect"`), []byte(`"duckdb.create"`), 1),
		bytes.Replace(fixture.Connect, []byte(`"policy":`), []byte(`"sessionPurpose":"valueSearch","policy":`), 1),
		bytes.Replace(fixture.Connect, []byte(`"policy":`), []byte(`"duckdbLinkOwner":"origin","policy":`), 1),
		bytes.Replace(fixture.Connect, []byte(`"readOnly": true`), []byte(`"readOnly": false`), 1),
	} {
		if _, err := protocol.ParseCommand(invalid); err == nil {
			t.Fatal("non-ordinary owner or invalid opt-in was accepted")
		}
	}
	manager := New(func(context.Context, protocol.Connection) (adapter.Session, error) {
		return &readonlyFixture{testSession: testSession{closed: make(chan struct{})}}, nil
	})
	defer manager.Close()
	submit(t, manager, command)
	connected := receive(t, manager)
	if connected.Type != "connect.result" || !reflect.DeepEqual(connected.OperationSupport, &fixture.Report) ||
		!slices.Equal(connected.Capabilities, fixture.Capabilities) {
		t.Fatal("operation report disagrees with the actual adapter capabilities")
	}
	command.RequestID, command.DuckDBOperationSupport = "legacy", false
	submit(t, manager, command)
	legacy := receive(t, manager)
	if legacy.Type != "connect.result" || legacy.SessionID == connected.SessionID ||
		legacy.OperationSupport != nil || slices.Contains(legacy.Capabilities, fixture.Capability) {
		t.Fatal("legacy connection inherited another session's operation report")
	}
}

func TestDuckDBOperationSupportDoesNotGrantReviewedEdits(t *testing.T) {
	managed := protocol.Response{Capabilities: []string{protocol.DuckDBReviewedWriteCapability,
		"gridEditing", protocol.DuckDBReviewedRowsCapability, protocol.DuckDBCheckpointCapability, protocol.DuckDBLocalMonitorCapability}}
	attachDuckDBSessionOperations(&managed, protocol.ExecutionPolicy{})
	if managed.OperationSupport == nil || !managed.OperationSupport.Valid() {
		t.Fatal("missing managed session report")
	}
	states := map[string]string{}
	for _, item := range managed.OperationSupport.Operations {
		states[item.Operation] = item.State
	}
	if states["gridEditing"] != "requiresMetadata" || states["structure.apply"] != "unavailable" ||
		states["session.monitor"] != "available" || states[protocol.DuckDBCheckpointCapability] != "requiresMetadata" ||
		states["explain.plan"] != "unavailable" || states[protocol.QueryParametersCapability] != "unavailable" {
		t.Fatal("managed report crossed an operation boundary")
	}
}
