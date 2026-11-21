package protocol

import (
	"strings"
	"testing"
)

func TestStoredAppendUsesOneScopedAuthoringIntent(t *testing.T) {
	const request = `{"type":"structure.preview","requestId":"r","sessionId":"s","queryId":"q","structure":{"baselineId":"b","draft":{"columns":[{"name":"computed","type":{"kind":"bigint"},"nullable":true,"default":{"kind":"none"},"generated":{"storage":"stored","expression":"1 + 2"}}],"authoringVersion":2,"mariaDBStoredAppend":true}}}`
	cmd, err := ParseCommand([]byte(request))
	if err != nil || cmd.Structure == nil || cmd.Structure.Draft == nil ||
		!cmd.Structure.Draft.MariaDBStoredAppend || cmd.Structure.Draft.ValidateForEngine("mariadb") != nil ||
		cmd.Structure.Draft.ValidateForEngine("mysql") == nil {
		t.Fatal("the MariaDB STORED append intent was not retained and isolated")
	}
	for _, change := range [][2]string{
		{`"authoringVersion":2`, `"authoringVersion":3`},
		{`"mariaDBStoredAppend":true`, `"mariaDBStoredAppend":false`},
		{`"mariaDBStoredAppend":true`, `"mariaDBStoredAppend":null`},
		{`"mariaDBStoredAppend":true`, `"mariaDBStoredAppend":true,"mariaDBStoredAppend":true`},
		{`"mariaDBStoredAppend":true`, `"mariaDBStoredAppend":true,"mariaDBCreateEngine":"Aria"`},
		{`"nullable":true`, `"nullable":false`},
		{`"storage":"stored"`, `"storage":"virtual"`},
		{`"kind":"bigint"`, `"kind":"text"`},
	} {
		if _, err := ParseCommand([]byte(strings.Replace(request, change[0], change[1], 1))); err == nil {
			t.Errorf("unreviewed STORED append intent admitted: %s", change[1])
		}
	}
}
