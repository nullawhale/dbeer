package adapter

import (
	"context"
	"dbeer/helper/internal/protocol"
)

// SchemaObserver accepts fixed metadata observation requests on an idle,
// readonly monitor connection. Preview actions only return reviewed SQL text.
type SchemaObserver interface {
	ObserveSchema(context.Context, protocol.Command) protocol.Response
}

// A DuckDB schema observer attaches read-only catalog transactions to an
// already-open managed database instance and never owns a write route.
type DuckDBSchemaObserver interface {
	SchemaObserver
	SupportsDuckDBSchemaWatch() bool
}
