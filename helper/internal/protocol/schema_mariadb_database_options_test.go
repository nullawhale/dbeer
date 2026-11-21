package protocol

import (
	"dbeer/helper/internal/schemacompare"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestMariaDBDatabaseOptionsSharedContract(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/schema-mariadb-database-options-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Commands   []json.RawMessage
		Difference schemacompare.Difference
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != Version || fixture.Capability != SchemaMariaDBDatabaseOptionsCapability || len(fixture.Commands) != 2 {
		t.Fatal("database-options fixture invalid")
	}
	for _, raw := range fixture.Commands {
		command, err := ParseCommand(raw)
		if err != nil || command.SchemaComparison == nil || !command.SchemaComparison.MariaDBDatabaseOptions {
			t.Fatal("MariaDB opted-in schema command rejected")
		}
		for _, mutation := range []string{
			strings.ReplaceAll(string(raw), `"mariadb"`, `"mysql"`),
			strings.ReplaceAll(string(raw), `"mariaDBDatabaseOptions": true`, `"mariaDBDatabaseOptions": false`),
			strings.ReplaceAll(string(raw), `"mariaDBDatabaseOptions": true`, `"mariaDBDatabaseOptions": null`),
		} {
			if _, err := ParseCommand([]byte(mutation)); err == nil {
				t.Fatal("foreign engine or non-opted field admitted")
			}
		}
	}
	if _, err := ParseCommand([]byte(`{"type":"schema.status","requestId":"status","schemaComparison":{"jobId":"fixture","mariaDBDatabaseOptions":true}}`)); err == nil {
		t.Fatal("an existing job cannot change its metadata scope")
	}
	if fixture.Difference.Property != "databaseOptions.comment" || fixture.Difference.Planning != "manual" ||
		fixture.Difference.SourcePreview == nil || fixture.Difference.SourcePreview.Text != `""` {
		t.Fatal("database-options report lost known empty comment or manual scope")
	}
}
