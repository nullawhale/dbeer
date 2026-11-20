package protocol

import (
	"dbeer/helper/internal/tableedit"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestPhysicalSharedContract(t *testing.T) {
	raw, e := os.ReadFile("../../../protocol/fixtures/table-structure-physical-v1.json")
	if e != nil {
		t.Fatal(e)
	}
	var f struct {
		Valid   []json.RawMessage
		Invalid []string
	}
	if json.Unmarshal(raw, &f) != nil {
		t.Fatal("bad fixture")
	}
	for i, r := range f.Valid {
		if _, e := ParseCommand(r); e != nil {
			t.Errorf("valid %d rejected", i)
		}
	}
	for i, r := range f.Invalid {
		if _, e := ParseCommand([]byte(r)); e == nil {
			t.Errorf("invalid %d admitted", i)
		}
	}
}

func TestPhysicalEmptyStatusProductionMarshallerHasClosedEmptyEnvelope(t *testing.T) {
	raw, e := json.Marshal(Response{Type: "structure.physical.status.result", RequestID: "r", SessionID: "s", QueryID: "q", Connected: true, TransactionStatus: "idle", Structure: &tableedit.Reply{Physical: &tableedit.PhysicalReply{}}})
	if e != nil {
		t.Fatal(e)
	}
	var r map[string]json.RawMessage
	if json.Unmarshal(raw, &r) != nil {
		t.Fatal("cannot decode actual status frame")
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(r["structure"], &envelope) != nil || len(envelope) != 1 || string(envelope["physical"]) != "{}" {
		t.Fatal("empty status invented null collections or retained data")
	}
	for _, key := range []string{"requestId", "sessionId", "queryId"} {
		if len(r[key]) == 0 || string(r[key]) == "null" {
			t.Fatal("empty status lost correlation")
		}
	}
}

func TestMariaDBRangeTailWireRejectsAdditionalIntent(t *testing.T) {
	const prefix = `{"type":"structure.physical.preview","requestId":"r","sessionId":"s","queryId":"q","structure":{"physical":{"draft":{"version":1,"target":{"schema":"app","table":"physical_range","create":false},"intent":`
	const suffix = `}}}}`
	const base = `{"kind":"mariaDBRangeTailAppend","definitions":[{"name":"p_tail","bound":{"kind":"range","to":[{"kind":"integer","value":"-5"}]}}]}`
	if cmd, err := ParseCommand([]byte(prefix + base + suffix)); err != nil || cmd.Structure.Physical.Draft.Intent.Kind != tableedit.MariaDBRangeTailOperation {
		t.Fatal("valid MariaDB RANGE tail could not reach the native owner")
	}
	for _, change := range [][2]string{
		{`"definitions":`, `"algorithm":"INPLACE","definitions":`},
		{`"definitions":`, `"lock":"NONE","definitions":`},
		{`"to":`, `"from":[],"to":`},
		{`"to":`, `"from":[{"kind":"integer","value":"-10"}],"to":`},
		{`"value":"-5"`, `"value":"-05"`},
		{`"value":"-5"}`, `"value":"-5"},{"kind":"integer","value":"-3"}`},
		{`{"kind":"integer","value":"-5"}`, `{"kind":"max"}`},
	} {
		if _, err := ParseCommand([]byte(prefix + strings.Replace(base, change[0], change[1], 1) + suffix)); err == nil {
			t.Fatalf("unexpected MariaDB partition intent reached the wire: %q", change[1])
		}
	}
}
