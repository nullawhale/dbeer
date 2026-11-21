package protocol

import (
	"strings"
	"testing"
)

func TestTimestampHistoryCreateUsesOneScopedAuthoringIntent(t *testing.T) {
	const valid = `{"type":"structure.preview","requestId":"r","sessionId":"s","queryId":"q","structure":{"baselineId":"b","draft":{"columns":[{"name":"id","type":{"kind":"integer"},"nullable":false,"default":{"kind":"none"}}],"keys":[{"action":"add","kind":"primary","name":"PRIMARY","columns":["id"]}],"authoringVersion":3,"mariaDBTimestampHistory":true}}}`
	command, err := ParseCommand([]byte(valid))
	if err != nil || command.Structure == nil || command.Structure.Draft == nil ||
		!command.Structure.Draft.MariaDBTimestampHistoryCreate() || command.Structure.Draft.ValidateForEngine("mysql") == nil {
		t.Fatal("the exact MariaDB-only timestamp CREATE intent was not retained")
	}
	for _, replacement := range [][2]string{
		{`"authoringVersion":3`, `"authoringVersion":2`},
		{`"mariaDBTimestampHistory":true`, `"mariaDBTimestampHistory":false`},
		{`"mariaDBTimestampHistory":true`, `"mariaDBTimestampHistory":null`},
		{`"mariaDBTimestampHistory":true`, `"mariaDBTimestampHistory":true,"mariaDBTimestampHistory":true`},
		{`"mariaDBTimestampHistory":true`, `"mariaDBTimestampHistory":true,"mariaDBCreateEngine":"Aria"`},
		{`"nullable":false`, `"nullable":true`},
		{`"kind":"integer"`, `"kind":"text"`},
		{`"name":"id"`, `"name":"row_end"`},
		{`"columns":["id"]`, `"columns":["id","amount"]`},
	} {
		if _, err := ParseCommand([]byte(strings.Replace(valid, replacement[0], replacement[1], 1))); err == nil {
			t.Errorf("unreviewed timestamp CREATE shape admitted: %s", replacement[1])
		}
	}
}
