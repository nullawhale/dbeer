package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBTransferTargetSharedScope(t *testing.T) {
	file, err := os.ReadFile("../../../protocol/fixtures/duckdb-transfer-target-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version           int
		Capability        string
		BooleanCapability string
		BooleanColumn     TransferColumn
		Preview           json.RawMessage
	}
	if err := json.Unmarshal(file, &fixture); err != nil || fixture.Version != Version || fixture.Capability != DuckDBTransferTargetCapability {
		t.Fatal("invalid DuckDB destination fixture", err)
	}
	command, err := ParseCommand(fixture.Preview)
	if err != nil || command.Transfer == nil || !command.Transfer.Target.Valid() || command.Transfer.Target.ValidSource() {
		t.Fatal("the managed destination fixture was not scoped to its target", err)
	}
	request := command.Transfer
	if fixture.BooleanCapability != DuckDBTransferBooleanTargetCapability || fixture.BooleanColumn.Type != "boolean" ||
		!fixture.BooleanColumn.ValidDuckDBTarget() {
		t.Fatal("invalid DuckDB boolean mapping fixture")
	}
	boolean := *request
	boolean.Columns = []TransferColumn{fixture.BooleanColumn}
	if !boolean.Valid("transfer.preview") {
		t.Fatal("a boolean mapping was refused")
	}
	boolean.Columns[0].Scale = 1
	if boolean.Valid("transfer.preview") {
		t.Fatal("a boolean with decimal metadata was admitted")
	}
	destination := request.Target
	destination.Schema = "elsewhere"
	if request.Valid("transfer.preview") {
		t.Fatal("a target outside main was admitted")
	}
	destination.Schema = "main"
	destination.Connection.Policy.ReadOnly = true
	if request.Valid("transfer.preview") {
		t.Fatal("a read-only target was admitted")
	}
	destination.Connection.Policy.ReadOnly = false
	request.Columns[0].Precision = 39
	if request.Valid("transfer.preview") {
		t.Fatal("an inexact destination decimal was admitted")
	}
}

func TestDuckDBTransferAppendSharedScope(t *testing.T) {
	file, err := os.ReadFile("../../../protocol/fixtures/duckdb-transfer-target-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		AppendCapability string
		AppendPreview    json.RawMessage
		AppendTarget     DuckDBTransferAppend
	}
	if err := json.Unmarshal(file, &fixture); err != nil || fixture.AppendCapability != DuckDBTransferAppendCapability || !fixture.AppendTarget.Valid() {
		t.Fatal("invalid append fixture", err)
	}
	cmd, err := ParseCommand(fixture.AppendPreview)
	if err != nil || cmd.Transfer == nil || !cmd.Transfer.DuckDBAppend || cmd.Transfer.TargetDigest != fixture.AppendTarget.Digest ||
		!fixture.AppendTarget.Matches(cmd.Transfer.Columns) {
		t.Fatal("the typed append fixture could not be decoded", err)
	}
	for _, invalid := range []string{"false", "null", "0"} {
		altered := bytes.Replace(fixture.AppendPreview, []byte(`"duckDBAppend": true`), []byte(`"duckDBAppend": `+invalid), 1)
		if _, err := ParseCommand(altered); err == nil {
			t.Fatal("malformed opt-in changed the destination mode")
		}
	}
	request := *cmd.Transfer
	request.DuckDBAppend = false
	if request.Valid("transfer.preview") {
		t.Fatal("append digest entered create mode")
	}
	request.DuckDBAppend = true
	request.TargetDigest = ""
	if request.Valid("transfer.preview") {
		t.Fatal("unbound existing target was admitted")
	}
	request.Columns = nil
	if !request.Valid("transfer.describe") {
		t.Fatal("append describe was rejected")
	}
	request.Target.Connection = Connection{Engine: "postgresql", Host: "localhost", Port: 5432, Database: "example", User: "example", SSLMode: "disable"}
	if !request.Target.Valid() || request.Valid("transfer.describe") {
		t.Fatal("append admitted a server destination")
	}
	apply := TransferRequest{JobID: "job", PlanDigest: fixture.AppendTarget.Digest, Confirmed: true, DuckDBAppend: true}
	if apply.Valid("transfer.apply") {
		t.Fatal("a retained apply accepted a new intent")
	}
	fixture.AppendTarget.Columns[0].Nullable = true
	if fixture.AppendTarget.Valid() {
		t.Fatal("nullable primary key approved")
	}
}
