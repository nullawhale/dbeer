package protocol

import (
	"strings"
	"testing"
)

func TestMariaDBRangeInteriorDropUsesDedicatedIntentAndInspection(t *testing.T) {
	const preview = `{"type":"structure.physical.preview","requestId":"r","sessionId":"s","queryId":"q","structure":{"physical":{"draft":{"version":1,"target":{"schema":"sandbox","table":"sample","create":false},"intent":{"kind":"mariaDBRangeInteriorDrop","partitions":["p_mid"]}}}}}`
	const inspect = `{"type":"structure.physical.inspect","requestId":"r","sessionId":"s","queryId":"q","structure":{"physical":{"target":{"schema":"sandbox","table":"sample","create":false},"mariaDBRangeInteriorDrop":true}}}`
	for _, frame := range []string{preview, inspect} {
		if _, err := ParseCommand([]byte(frame)); err != nil {
			t.Fatalf("the scoped interior DROP fixture is invalid: %v", err)
		}
	}
	for _, frame := range []string{
		strings.Replace(preview, "\"partitions\":[\"p_mid\"]", "\"partitions\":[\"p_mid\",\"p_next\"]", 1),
		strings.Replace(preview, "\"kind\":\"mariaDBRangeInteriorDrop\"", "\"kind\":\"mariaDBRangeInteriorDrop\",\"algorithm\":\"INPLACE\",\"lock\":\"EXCLUSIVE\"", 1),
		strings.Replace(preview, "\"partitions\":[\"p_mid\"]", "\"partitions\":[\"p_mid\"],\"child\":{\"schema\":\"sandbox\",\"table\":\"alternate\",\"create\":false}", 1),
		strings.Replace(inspect, "\"mariaDBRangeInteriorDrop\":true", "\"mariaDBRangeInteriorDrop\":false", 1),
		strings.Replace(inspect, "\"mariaDBRangeInteriorDrop\":true", "\"mariaDBRangeInteriorDrop\":null", 1),
		strings.Replace(inspect, "structure.physical.inspect", "structure.physical.status", 1),
	} {
		if _, err := ParseCommand([]byte(frame)); err == nil {
			t.Fatal("an unscoped interior DROP wire shape was accepted")
		}
	}
}
