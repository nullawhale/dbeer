package protocol

import (
	"strings"
	"testing"
)

func TestMariaDBKeyPartitionUsesDedicatedCountAndInspection(t *testing.T) {
	const draft = `{"type":"structure.physical.preview","requestId":"r","sessionId":"s","queryId":"q","structure":{"physical":{"draft":{"version":1,"target":{"schema":"sandbox","table":"sample","create":false},"intent":{"kind":"mariaDBKeyCreate","count":3}}}}}`
	const inspect = `{"type":"structure.physical.inspect","requestId":"r","sessionId":"s","queryId":"q","structure":{"physical":{"target":{"schema":"sandbox","table":"sample","create":false},"mariaDBKeyCreate":true}}}`
	for _, op := range []string{"mariaDBKeyCreate", "mariaDBKeyResize"} {
		preview, optIn := strings.ReplaceAll(draft, "mariaDBKeyCreate", op), strings.ReplaceAll(inspect, "mariaDBKeyCreate", op)
		for _, frame := range []string{preview, optIn} {
			if _, err := ParseCommand([]byte(frame)); err != nil {
				t.Fatal("a dedicated KEY frame was rejected")
			}
		}
		for _, frame := range []string{
			strings.Replace(preview, `,"count":3`, "", 1),
			strings.Replace(preview, `"count":3`, `"count":1`, 1),
			strings.Replace(preview, `"count":3`, `"count":9`, 1),
			strings.Replace(preview, `"count":3`, `"count":3,"algorithm":"COPY","lock":"EXCLUSIVE"`, 1),
			strings.Replace(preview, `"count":3`, `"count":3,"columns":["id"]`, 1),
			strings.Replace(optIn, ":true", ":false", 1),
			strings.Replace(optIn, ":true", ":null", 1),
			strings.Replace(optIn, "structure.physical.inspect", "structure.physical.status", 1),
		} {
			if _, err := ParseCommand([]byte(frame)); err == nil {
				t.Fatal("an unfixed or unscoped KEY input was accepted")
			}
		}
	}
}
