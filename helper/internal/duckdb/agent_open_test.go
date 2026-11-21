//go:build cgo && darwin && arm64

package duckdb

import (
	"os"
	"strconv"
	"testing"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBAgentOpenRequiresFreshAttestedNativeFile(t *testing.T) {
	path := createFixture(t, "approved")
	_, approved, err := inspectFile(path)
	if err != nil {
		t.Fatal(err)
	}
	settings := connection(path)
	settings.Policy = &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: true}
	settings.DuckDBFileIdentity = &protocol.DuckDBAgentFileIdentity{
		Device: strconv.FormatUint(uint64(uint32(approved.device)), 10),
		Inode:  strconv.FormatUint(approved.inode, 10),
	}
	ordinary := open(t, path)
	if ordinary.AgentFileIdentityVerified() {
		t.Fatal("ordinary owner reported an agent witness")
	}
	if session, err := Open(t.Context(), settings); err == nil {
		session.Close()
		t.Fatal("an existing unverified native instance acquired an agent witness")
	}
	ordinary.Close()
	verified, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	defer verified.Close()
	if !verified.(*Session).AgentFileIdentityVerified() {
		t.Fatal("the verified selected file did not produce its native owner witness")
	}
	if mustRead(t, verified.(*Session), "SELECT label FROM sample").RowCount != 1 {
		t.Fatal("the verified native owner could not read its own file")
	}
	replacement := createFixture(t, "not approved")
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if r := query(t.Context(), verified.(*Session), "SELECT label FROM sample"); r.Connected || r.Type != "error" || !r.SQLNotExecuted {
		t.Fatal("the agent could still query a replaced selected path")
	}
	if session, err := Open(t.Context(), settings); err == nil {
		session.Close()
		t.Fatal("the replacement acquired the original native file witness")
	}
}
