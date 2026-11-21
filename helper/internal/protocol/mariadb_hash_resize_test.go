package protocol

import (
	"strings"
	"testing"
)

func TestMariaDBHashResizeUsesDedicatedCountAndInspection(t *testing.T) {
	const preview = `{"type":"structure.physical.preview","requestId":"r","sessionId":"s","queryId":"q","structure":{"physical":{"draft":{"version":1,"target":{"schema":"sandbox","table":"sample","create":false},"intent":{"kind":"mariaDBHashResize","count":4}}}}}`
	const inspect = `{"type":"structure.physical.inspect","requestId":"r","sessionId":"s","queryId":"q","structure":{"physical":{"target":{"schema":"sandbox","table":"sample","create":false},"mariaDBHashResize":true}}}`
	for _, frame := range []string{preview, inspect} {
		if _, err := ParseCommand([]byte(frame)); err != nil {
			t.Fatalf("the scoped HASH frame is invalid: %v", err)
		}
	}
	for _, frame := range []string{
		strings.Replace(preview, `,"count":4`, "", 1),
		strings.Replace(preview, `"count":4`, `"count":1`, 1),
		strings.Replace(preview, `"count":4`, `"count":9`, 1),
		strings.Replace(preview, `"count":4`, `"count":4.5`, 1),
		strings.Replace(preview, `"count":4`, `"count":4,"algorithm":"INPLACE","lock":"EXCLUSIVE"`, 1),
		strings.Replace(preview, `"count":4`, `"count":4,"partitions":["p0"]`, 1),
		strings.Replace(inspect, `"mariaDBHashResize":true`, `"mariaDBHashResize":false`, 1),
		strings.Replace(inspect, `"mariaDBHashResize":true`, `"mariaDBHashResize":null`, 1),
		strings.Replace(inspect, "structure.physical.inspect", "structure.physical.status", 1),
	} {
		if _, err := ParseCommand([]byte(frame)); err == nil {
			t.Fatal("an unscoped HASH resize wire shape was accepted")
		}
	}
}
