package protocol

import (
	"strings"
	"testing"
)

func TestDuckDBConnectAcceptsOnlyOrdinaryLocalFile(t *testing.T) {
	const local = `{"engine":"duckdb","host":"","port":0,"database":"","user":"","password":"","sslMode":"disable","duckdb":{"path":"/synthetic/data.duckdb"}}`
	connect := func(kind, payload string) (Command, error) {
		return ParseCommand([]byte(`{"type":"` + kind + `","requestId":"fixture","connection":` + payload + `}`))
	}
	for _, policy := range []string{"", `,"policy":{"environment":"production","readOnly":false}`, `,"policy":{"environment":"production","readOnly":true}`} {
		cmd, err := connect("connect", strings.TrimSuffix(local, "}")+policy+"}")
		if err != nil || cmd.Connection == nil || cmd.Connection.DatabaseEngine() != "duckdb" || cmd.Connection.DuckDB == nil || cmd.Connection.DuckDB.Path != "/synthetic/data.duckdb" {
			t.Fatal("valid ordinary DuckDB connection refused")
		}
	}
	for _, kind := range []string{"sqlite.create", "ssh.probe", "ssh.trust"} {
		if _, err := connect(kind, local); err == nil {
			t.Fatalf("DuckDB acquired %s", kind)
		}
	}
	for _, candidate := range []string{
		strings.Replace(local, `,"duckdb":{"path":"/synthetic/data.duckdb"}`, "", 1),
		strings.Replace(local, `"duckdb":{"path":"/synthetic/data.duckdb"}`, `"duckdb":null`, 1),
		strings.Replace(local, `"path":"/synthetic/data.duckdb"`, `"Path":"/synthetic/data.duckdb"`, 1),
		strings.Replace(local, `"path":"/synthetic/data.duckdb"`, `"path":null`, 1),
		strings.Replace(local, `"path":"/synthetic/data.duckdb"`, `"path":"/a","path":"/b"`, 1),
		strings.Replace(local, `"path":"/synthetic/data.duckdb"`, `"path":"/a","mode":"write"`, 1),
		strings.Replace(local, `/synthetic/data.duckdb`, `relative.duckdb`, 1),
		strings.Replace(local, `/synthetic/data.duckdb`, `:memory:`, 1),
		strings.Replace(local, `/synthetic/data.duckdb`, `file:///synthetic/data.duckdb`, 1),
		strings.Replace(local, `/synthetic/data.duckdb`, `/synthetic/\u0000data.duckdb`, 1),
		strings.Replace(local, `/synthetic/data.duckdb`, `/synthetic/\ud800data.duckdb`, 1),
		strings.Replace(local, `"host":""`, `"host":"server"`, 1),
		strings.Replace(local, `"port":0`, `"port":443`, 1),
		strings.Replace(local, `"database":""`, `"database":"other"`, 1),
		strings.Replace(local, `"user":""`, `"user":"owner"`, 1),
		strings.Replace(local, `"password":""`, `"password":"fixture"`, 1),
		strings.Replace(local, `"sslMode":"disable"`, `"sslMode":"require"`, 1),
		strings.Replace(local, `"engine":"duckdb"`, `"engine":"sqlite"`, 1),
		strings.TrimSuffix(local, "}") + `,"sessionPurpose":"structure"}`,
		strings.TrimSuffix(local, "}") + `,"sqlite":{"path":"/synthetic/data.sqlite"}}`,
	} {
		if _, err := connect("connect", candidate); err == nil {
			t.Fatal("invalid DuckDB connection admitted")
		}
	}
}

func TestDuckDBCreateRequiresExactLocalDestination(t *testing.T) {
	const settings = `"connection":{"engine":"duckdb","host":"","port":0,"database":"","user":"","password":"","sslMode":"disable","duckdb":{"path":"/synthetic/new.duckdb"}}`
	frame := func(fields string) []byte {
		return []byte(`{"type":"duckdb.create","requestId":"create",` + fields + `}`)
	}
	command, err := ParseCommand(frame(settings))
	if err != nil || command.Connection == nil || command.Connection.DuckDB == nil || command.Connection.DuckDB.Path != "/synthetic/new.duckdb" {
		t.Fatal("explicit creation did not retain the selected local path")
	}
	for _, bad := range []string{
		strings.Replace(settings, `"duckdb"`, `"sqlite"`, 1),
		strings.Replace(settings, `"/synthetic/new.duckdb"`, `"relative.duckdb"`, 1),
		strings.Replace(settings, `"user":""`, `"user":"remote"`, 1),
		settings + `,"sessionId":"owner"`,
		settings + `,"sql":"SELECT 1"`,
	} {
		if _, err := ParseCommand(frame(bad)); err == nil {
			t.Fatal("DuckDB creation accepted an unsupported connection or operation")
		}
	}
}

func TestDuckDBReviewedWritesRequiresExplicitLocalConnectionPolicy(t *testing.T) {
	const local = `{"engine":"duckdb","host":"","port":0,"database":"","user":"","password":"","sslMode":"disable","duckdb":{"path":"/synthetic/database.duckdb","reviewedWrites":true},"policy":{"environment":"development","readOnly":false}}`
	parse := func(kind, settings string) (Command, error) {
		return ParseCommand([]byte(`{"type":"` + kind + `","requestId":"r","connection":` + settings + `}`))
	}
	command, err := parse("connect", local)
	if err != nil || !command.Connection.DuckDB.ReviewedWrites || command.Connection.Policy.ReadOnly {
		t.Fatal("the explicit ordinary reviewed-write profile was refused")
	}
	for _, fixture := range []struct{ command, payload string }{
		{"duckdb.create", local},
		{"connect", strings.Replace(local, `"reviewedWrites":true`, `"reviewedWrites":null`, 1)},
		{"connect", strings.Replace(local, `"reviewedWrites":true`, `"reviewedWrites":false`, 1)},
		{"connect", strings.Replace(local, `"reviewedWrites":true`, `"ReviewedWrites":true`, 1)},
		{"connect", strings.Replace(local, `"readOnly":false`, `"readOnly":true`, 1)},
		{"connect", strings.TrimSuffix(local, `,"policy":{"environment":"development","readOnly":false}}`) + "}"},
		{"connect", strings.TrimSuffix(local, "}") + `,"duckdbFileIdentity":{"device":"1","inode":"2"}}`},
	} {
		if _, err := parse(fixture.command, fixture.payload); err == nil {
			t.Fatal("a malformed or differently scoped writable file profile was admitted")
		}
	}
}
