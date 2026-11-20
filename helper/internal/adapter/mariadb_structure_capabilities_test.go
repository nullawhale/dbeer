package adapter

import (
	"dbeer/helper/internal/protocol"
	"slices"
	"testing"
)

func TestMariaDBStructureCapabilitiesRetainUnfinishedWorkflowGates(t *testing.T) {
	caps := Capabilities("mariadb")
	for _, cap := range []string{"resultSourceV1", "tableStructureEditorV1", protocol.StructureAuthoringCapability, protocol.StructureIndexAuthoringCapability, protocol.StructureMariaDBVirtualColumnsCapability, protocol.StructureMariaDBAutoIncrementCreateCapability, protocol.StructurePhysicalCapability} {
		if !slices.Contains(caps, cap) {
			t.Fatalf("MariaDB lacks %s", cap)
		}
	}
	for _, cap := range []string{protocol.StructureReconstructionCapability, protocol.StructureDestructiveCapability, protocol.StructureMigrationsCapability, protocol.StructureAdvancedKindsCapability} {
		if slices.Contains(caps, cap) {
			t.Fatalf("MariaDB advertises unfinished %s", cap)
		}
	}
}
