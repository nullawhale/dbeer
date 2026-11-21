package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDuckDBAgentFileIdentityOnlyOnOrdinaryLocalConnect(t *testing.T) {
	const source = `{"engine":"duckdb","host":"","port":0,"database":"","user":"","password":"","sslMode":"disable","duckdb":{"path":"/synthetic/data.duckdb"},"policy":{"environment":"unspecified","readOnly":true}}`
	const witness = `{"device":"4294967295","inode":"18446744073709551615"}`
	appendWitness := func(payload, identity string) string {
		return strings.TrimSuffix(payload, "}") + `,"duckdbFileIdentity":` + identity + "}"
	}
	parse := func(kind, payload string) (Command, error) {
		return ParseCommand([]byte(`{"type":"` + kind + `","requestId":"witness-fixture","connection":` + payload + "}"))
	}
	witnessed := appendWitness(source, witness)
	command, err := parse("connect", witnessed)
	if err != nil || command.Connection == nil || command.Connection.DuckDBFileIdentity == nil {
		t.Fatal("valid ordinary DuckDB file witness refused")
	}
	if device, inode, valid := command.Connection.DuckDBFileIdentity.Numbers(); !valid || device != ^uint32(0) || inode != ^uint64(0) {
		t.Fatal("the file witness lost its exact unsigned values")
	}
	marshaled, err := json.Marshal(command)
	if err != nil || !strings.Contains(string(marshaled), `"duckdbFileIdentity":`+witness) {
		t.Fatal("the file witness did not round-trip canonically")
	}
	ordinary, err := parse("connect", source)
	if err != nil || ordinary.Connection.DuckDBFileIdentity != nil {
		t.Fatal("ordinary DuckDB became dependent on the new extension")
	}
	for _, kind := range []string{"sqlite.create", "duckdb.create", "ssh.probe", "ssh.trust", "execute"} {
		if _, err := parse(kind, witnessed); err == nil {
			t.Fatalf("%s accepted a connect-only DuckDB witness", kind)
		}
	}
	if _, valid := parseConnection(json.RawMessage(witnessed)); valid {
		t.Fatal("the shared nested connection parser accepted the ordinary-connect witness")
	}
	for _, nested := range []string{
		`{"type":"schema.start","requestId":"schema","schemaComparison":{"source":{"connection":` + witnessed + `},"target":{"connection":` + witnessed + `}}}`,
		`{"type":"schema.bundle.start","requestId":"bundle","schemaComparison":{"source":{"connection":` + witnessed + `}}}`,
		`{"type":"dbtools.preview","requestId":"export","databaseTools":{"connection":` + witnessed + `,"operation":"dump","format":"sql","path":"/synthetic/data.sql","toolPath":"/synthetic/bin"}}`,
	} {
		if _, err := ParseCommand([]byte(nested)); err == nil {
			t.Fatal("a nested comparison or export accepted the ordinary-connect witness")
		}
	}
	for _, invalid := range []string{
		strings.Replace(witnessed, `"engine":"duckdb"`, `"engine":"sqlite"`, 1),
		strings.Replace(witnessed, `"host":""`, `"host":"fixture.invalid"`, 1),
		strings.Replace(witnessed, `"readOnly":true`, `"readOnly":false`, 1),
		strings.Replace(witnessed, `,"policy":{"environment":"unspecified","readOnly":true}`, "", 1),
		strings.Replace(witnessed, `"sslMode":"disable"`, `"sslMode":"require"`, 1),
		strings.Replace(witnessed, `"path":"/synthetic/data.duckdb"`, `"path":":memory:"`, 1),
		strings.TrimSuffix(witnessed, "}") + `,"sessionPurpose":"monitor"}`,
	} {
		if _, err := parse("connect", invalid); err == nil {
			t.Fatal("an ineligible native connection accepted a file witness")
		}
	}
}

func TestDuckDBAgentFileWitnessRejectsMalformedTypedValues(t *testing.T) {
	for _, candidate := range []string{
		`null`, `{}`, `[]`, `{"device":"2"}`, `{"device":"2","inode":null}`, `{"device":2,"inode":"1"}`,
		`{"Device":"2","inode":"1"}`, `{"device":"2","inode":"1","path":"/synthetic/foreign.duckdb"}`,
		`{"device":"2","device":"3","inode":"1"}`, `{"device":"2","inode":"1","inode":"2"}`,
		`{"device":"02","inode":"1"}`, `{"device":"+2","inode":"1"}`, `{"device":"-2","inode":"1"}`,
		`{"device":"4294967296","inode":"1"}`, `{"device":"2","inode":"18446744073709551616"}`,
		`{"device":"2","inode":"0"}`, `{"device":"2","inode":"01"}`, `{"device":"2","inode":"1 "}`,
	} {
		frame := `{"type":"connect","requestId":"malformed","connection":{"engine":"duckdb","host":"","port":0,"database":"","user":"","password":"","sslMode":"disable","duckdb":{"path":"/synthetic/db.duckdb"},"policy":{"environment":"unspecified","readOnly":true},"duckdbFileIdentity":` + candidate + "}}"
		if _, err := ParseCommand([]byte(frame)); err == nil {
			t.Fatal("malformed DuckDB file witness accepted")
		}
	}
}
