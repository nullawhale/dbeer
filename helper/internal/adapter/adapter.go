// Package adapter defines the private database boundary. One worker exclusively
// owns each physical session; Execute must finish cancellation recovery before
// returning and Close must release the transport within a bounded interval.
package adapter

import (
	"context"
	"errors"

	"dbeer/helper/internal/protocol"
)

type Session interface {
	Execute(context.Context, protocol.Command) protocol.Response
	Close()
	TransactionStatus() string
}

type OpenFunc func(context.Context, protocol.Connection) (Session, error)

// DuckDBCatalogSession exposes the selected-file read-only catalog without
// granting catalog batch, metadata capture or editing capabilities.
type DuckDBCatalogSession interface {
	Catalog(context.Context, protocol.Command) protocol.Response
}

type DuckDBBrowseFilterSession interface {
	SupportsDuckDBBrowseFilters() bool
}

// DuckDBReviewedChangesSession admits the current narrow native grid editor.
type DuckDBReviewedChangesSession interface {
	SupportsReviewedChanges() bool
	ReviewedChanges(context.Context, protocol.Command) protocol.Response
}

// ResultSink receives every row once, before display truncation. Calls are
// sequential; returning an error stops sink delivery but the adapter still
// drains server completion so the SQL outcome remains authoritative.
type ResultSink interface {
	Begin(resultIndex int, columns []protocol.Column) error
	Row(resultIndex int, values []*string) error
	End(resultIndex int, summary protocol.ResultSet) error
}

// ResultFlushSink delivers pending rows and waits for client credit before
// the adapter asks the database for another native chunk.
type ResultFlushSink interface {
	Flush(resultIndex int) error
}

// NativeResultSink receives the same captured row immediately before Row.
// Existing display-only sinks remain valid; durable and streaming sinks retain it.
type NativeResultSink interface {
	NativeRow(resultIndex int, values []protocol.NativeValue) error
}

func DeliverNativeRow(sink ResultSink, index int, values []protocol.NativeValue) error {
	if typed, ok := sink.(NativeResultSink); ok {
		return typed.NativeRow(index, values)
	}
	return nil
}

// DuckDBBackupSession publishes a physical file copy using its original
// serialized native readonly owner. It reports ambiguous publication separately.
type DuckDBBackupSession interface {
	BackupDuckDBFile(context.Context, string) (publicationUnknown bool, err error)
}

// DuckDBLogicalBackupSession verifies a private native restore before publishing its generated directory.
type DuckDBLogicalBackupSession interface {
	BackupDuckDBLogical(context.Context, string) (publicationUnknown bool, err error)
}

var ErrDuckDBLogicalScope = errors.New("This DuckDB catalog is outside the reviewed logical backup scope. A physical DuckDB backup preserves its objects and metadata.")

type StreamingSession interface {
	ExecuteWithSink(context.Context, protocol.Command, ResultSink) protocol.Response
}

// SessionMonitor reads a fixed, bounded observation through a dedicated readonly
// physical session. User SQL is never accepted on this adapter boundary.
type SessionMonitor interface {
	MonitorSnapshot(context.Context, protocol.Command) protocol.Response
}

// ReadOnlySession changes the physical session's default transaction access
// mode. The owner must serialize this with Execute, and must not change policy
// while a transaction is open. SQL assessment is still required: database
// read-only modes have exceptions and may be overridden by user SQL.
type ReadOnlySession interface {
	SetReadOnly(context.Context, bool) error
}

// ReadOnlyOperationSession recognizes session-local operations whose adapter
// enforces readonly access to every target, including additional files.
type ReadOnlyOperationSession interface {
	IsReadOnlyOperation(protocol.OperationRequest) bool
}

// ConnectionError contains only a safe diagnostic and validated SQLSTATE. Raw
// driver errors and connection settings never cross the adapter boundary.
type ConnectionError struct {
	Category string
	Message  string
	SQLState string
}

func (err *ConnectionError) Error() string { return err.Message }

func Capabilities(engine string) []string {
	common := []string{"execute", "cancel", "catalog", "quoteIdentifiers", "executionPolicy", "operationAssessment", protocol.NativeResultValuesCapability, protocol.BrowseFilterTreeCapability}
	switch engine {
	case "mariadb":
		return []string{"execute", "cancel", "catalog", "quoteIdentifiers", "executionPolicy", "operationAssessment", protocol.NativeResultValuesCapability, "transactions", "serverReadOnly", protocol.QueryParametersCapability, protocol.SessionMonitorCapability, "gridEditing", "resultSourceV1", protocol.TableImportCapability, protocol.CatalogColumnTypesCapability, "tableStructureEditorV1", protocol.StructureAuthoringCapability, protocol.StructureIndexAuthoringCapability, protocol.StructureMariaDBGeneratedColumnsCapability, protocol.StructureMariaDBAutoIncrementCreateCapability, protocol.StructureMariaDBAutoIncrementRemovalCapability, protocol.StructureMariaDBAutoIncrementEnableCapability, protocol.StructureMariaDBCollationCapability, protocol.StructureMariaDBNativeStorageAppendCapability, protocol.StructureMariaDBIntegerNarrowingCapability, protocol.StructureMariaDBCharsetCapability, protocol.StructureMariaDBDropColumnCapability, protocol.StructureMariaDBDropTableCapability, protocol.StructureMariaDBVirtualExpressionCapability, protocol.StructureMariaDBTimestampHistoryCapability, protocol.StructureMariaDBTimestampHistoryAppendCapability, protocol.StructureMariaDBStoredAppendCapability, protocol.StructureMariaDBFiniteRangeRemoveCapability, protocol.StructureMariaDBOrdinaryMigrationCapability, protocol.StructureMariaDBMigrationCreateCapability, protocol.StructureMariaDBSignednessCapability, protocol.StructureMariaDBExplicitCreateEngineCapability, protocol.StructureMariaDBNumericReorderCapability, protocol.StructureMariaDBNumericRebuildCapability, protocol.StructureMariaDBRequiredBackfillCapability, protocol.StructureMariaDBRangeAppendCapability, protocol.StructureMariaDBRangeTailCapability, protocol.StructureMariaDBRangeTailDropCapability, protocol.StructureMariaDBRangeTruncateCapability, protocol.StructureMariaDBRangeInteriorDropCapability, protocol.StructureMariaDBMixedRebuildCapability, protocol.StructureMariaDBMixedReorderCapability, protocol.StructureMariaDBHashCreateCapability, protocol.StructureMariaDBKeyCreateCapability, protocol.StructureMariaDBKeyResizeCapability, protocol.StructureMariaDBListCapability, protocol.StructureMariaDBHashResizeCapability, protocol.StructureMariaDBRangeExchangeCapability, protocol.StructureMariaDBVarcharWidenCapability, protocol.StructureMariaDBVarcharNarrowingCapability, protocol.StructureMariaDBDecimalNarrowingCapability, protocol.StructureMariaDBFiniteRangeCreateCapability, protocol.StructureMariaDBRangeTailSplitCapability, protocol.StructureMariaDBStorageConversionCapability, protocol.StructureMariaDBSupportingIndexMigrationCapability, protocol.StructureMigrationsCapability, protocol.StructurePhysicalCapability, protocol.BrowseFilterTreeCapability, protocol.NativeCellFilterCapability}
	case "sqlite":
		return append(common, "transactions", "gridEditing", "serverReadOnly", "tableStructureEditorV1", protocol.StructureAuthoringCapability, protocol.StructureDestructiveCapability, protocol.StructureReconstructionCapability, protocol.StructureMigrationsCapability, protocol.QueryParametersCapability, protocol.TableImportCapability, protocol.SQLiteCellFilterCapability, protocol.NativeCellFilterCapability, protocol.CatalogColumnTypesCapability, protocol.SQLiteRelationshipBrowseCapability, protocol.IncomingRelationsCapability)
	case "duckdb":
		return []string{"execute", "cancel", "quoteIdentifiers", "executionPolicy", "operationAssessment", protocol.NativeResultValuesCapability, "serverReadOnly", protocol.DuckDBReadOnlyCapability}
	case "mongodb":
		return append(common, "localReadOnly", "cursorPagination", "documentModelV1", "canonicalExtendedJSONV1")
	case "cassandra":
		return append(common, "localReadOnly", "cursorPagination", "gridEditing")
	case "", "postgresql", "mysql":
		return append(common, "transactions", "gridEditing", "serverReadOnly", "resultSourceV1", "tableStructureEditorV1", protocol.StructureAuthoringCapability, protocol.StructureIndexAuthoringCapability, protocol.StructureDestructiveCapability, protocol.StructureReconstructionCapability, protocol.StructureMigrationsCapability, protocol.StructurePhysicalCapability, protocol.StructureAdvancedKindsCapability, protocol.QueryParametersCapability, protocol.TableImportCapability, protocol.SessionMonitorCapability, protocol.NativeCellFilterCapability, protocol.CatalogColumnTypesCapability, protocol.IncomingRelationsCapability)
	default:
		return nil
	}
}
