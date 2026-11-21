package adapter

import (
	"dbeer/helper/internal/protocol"
	"slices"
	"testing"
)

func TestMariaDBStructureCapabilitiesRetainUnfinishedWorkflowGates(t *testing.T) {
	caps := Capabilities("mariadb")
	for _, cap := range []string{"resultSourceV1", "tableStructureEditorV1", protocol.StructureAuthoringCapability, protocol.StructureIndexAuthoringCapability, protocol.StructureMariaDBGeneratedColumnsCapability, protocol.StructureMariaDBAutoIncrementCreateCapability, protocol.StructureMariaDBAutoIncrementRemovalCapability, protocol.StructureMariaDBAutoIncrementEnableCapability, protocol.StructureMariaDBCollationCapability, protocol.StructureMariaDBNativeStorageAppendCapability, protocol.StructureMariaDBIntegerNarrowingCapability, protocol.StructureMariaDBCharsetCapability, protocol.StructureMariaDBDropColumnCapability, protocol.StructureMariaDBDropTableCapability, protocol.StructureMariaDBVirtualExpressionCapability, protocol.StructureMariaDBTimestampHistoryCapability, protocol.StructureMariaDBTimestampHistoryAppendCapability, protocol.StructureMariaDBStoredAppendCapability, protocol.StructureMariaDBFiniteRangeRemoveCapability, protocol.StructureMariaDBOrdinaryMigrationCapability, protocol.StructureMariaDBMigrationCreateCapability, protocol.StructureMariaDBSignednessCapability, protocol.StructureMariaDBExplicitCreateEngineCapability, protocol.StructureMariaDBNumericReorderCapability, protocol.StructureMariaDBNumericRebuildCapability, protocol.StructureMariaDBRequiredBackfillCapability, protocol.StructureMariaDBRangeAppendCapability, protocol.StructureMariaDBRangeTailCapability, protocol.StructureMariaDBRangeTailDropCapability, protocol.StructureMariaDBRangeTruncateCapability, protocol.StructureMariaDBRangeInteriorDropCapability, protocol.StructureMariaDBMixedRebuildCapability, protocol.StructureMariaDBMixedReorderCapability, protocol.StructureMariaDBHashCreateCapability, protocol.StructureMariaDBKeyCreateCapability, protocol.StructureMariaDBKeyResizeCapability, protocol.StructureMariaDBListCapability, protocol.StructureMariaDBHashResizeCapability, protocol.StructureMariaDBRangeExchangeCapability, protocol.StructureMariaDBVarcharWidenCapability, protocol.StructureMariaDBVarcharNarrowingCapability, protocol.StructureMariaDBDecimalNarrowingCapability, protocol.StructureMariaDBFiniteRangeCreateCapability, protocol.StructureMariaDBRangeTailSplitCapability, protocol.StructureMariaDBStorageConversionCapability, protocol.StructureMariaDBSupportingIndexMigrationCapability, protocol.StructureMigrationsCapability, protocol.StructurePhysicalCapability} {
		if !slices.Contains(caps, cap) {
			t.Fatalf("MariaDB lacks %s", cap)
		}
	}
	for _, cap := range []string{protocol.StructureReconstructionCapability, protocol.StructureDestructiveCapability, protocol.StructureAdvancedKindsCapability} {
		if slices.Contains(caps, cap) {
			t.Fatalf("MariaDB advertises unfinished %s", cap)
		}
	}
}
