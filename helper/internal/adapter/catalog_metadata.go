package adapter

import (
	"context"
	"dbeer/helper/internal/protocol"
)

// CatalogMetadataReader streams metadata before display truncation. The
// returned consistency describes one completed collection observation.
type CatalogMetadataReader interface {
	ReadCatalogMetadata(context.Context, protocol.Command, ResultSink) (protocol.Response, string)
}

// Continuations also recheck the originally opened DuckDB file. They read a
// retained snapshot without otherwise calling ReadCatalogMetadata again.
type DuckDBCatalogMetadataReader interface {
	CatalogMetadataReader
	SupportsDuckDBCatalogMetadata() bool
	DuckDBCatalogMetadataFileCurrent() bool
}
