package protocol

import (
	"strings"
	"testing"
)

func TestMariaDBInitialHashUsesDedicatedCountAndInspection(t *testing.T) {
	const preview = `{"type":"structure.physical.preview","requestId":"r","sessionId":"s","queryId":"q","structure":{"physical":{"draft":{"version":1,"target":{"schema":"sandbox","table":"sample","create":false},"intent":{"kind":"mariaDBHashCreate","count":3}}}}}`
	const inspect = `{"type":"structure.physical.inspect","requestId":"r","sessionId":"s","queryId":"q","structure":{"physical":{"target":{"schema":"sandbox","table":"sample","create":false},"mariaDBHashCreate":true}}}`
	for _, frame := range []string{preview, inspect} {
		if _, err := ParseCommand([]byte(frame)); err != nil {
			t.Fatal("the dedicated initial HASH frame was refused")
		}
	}
	for _, frame := range []string{
		strings.Replace(preview, `,"count":3`, "", 1),
		strings.Replace(preview, `"count":3`, `"count":1`, 1),
		strings.Replace(preview, `"count":3`, `"count":9`, 1),
		strings.Replace(preview, `"count":3`, `"count":3,"algorithm":"COPY","lock":"EXCLUSIVE"`, 1),
		strings.Replace(preview, `"count":3`, `"count":3,"columns":["id"]`, 1),
		strings.Replace(inspect, `"mariaDBHashCreate":true`, `"mariaDBHashCreate":false`, 1),
		strings.Replace(inspect, `"mariaDBHashCreate":true`, `"mariaDBHashCreate":null`, 1),
		strings.Replace(inspect, "structure.physical.inspect", "structure.physical.status", 1),
	} {
		if _, err := ParseCommand([]byte(frame)); err == nil {
			t.Fatal("an unfixed or unscoped initial HASH shape was accepted")
		}
	}
}
