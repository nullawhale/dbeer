package protocol

const DuckDBSchemaWatchCapability = "duckdbSchemaWatchV1"
const DuckDBReadOnlySchemaWatchCapability = "duckdbReadOnlySchemaWatchV1"
const DuckDBSchemaWatchPurpose = "schemaWatch"

func (c Command) ValidDuckDBSchemaWatchPoll() bool {
	return c.Type == "monitor.schema" && c.SchemaObservation != nil &&
		c.SchemaObservation.Action == "poll" && c.SchemaObservation.Valid()
}
