package session

import (
	"slices"

	"dbeer/helper/internal/protocol"
)

// Derive the report from this connection's final capability list. It never
// grants a command, retains an authorization, or claims table eligibility.
func attachDuckDBSessionOperations(r *protocol.Response, policy protocol.ExecutionPolicy) {
	support := &protocol.OperationSupport{Version: 1, Engine: "duckdb", Scope: "session"}
	has := func(capability string) bool { return slices.Contains(r.Capabilities, capability) }
	readonly := policy.ReadOnly && has(protocol.DuckDBReadOnlyCapability) && has("serverReadOnly")
	managed := !policy.ReadOnly && has(protocol.DuckDBReviewedWriteCapability)
	report := func(operation string, offered bool, prerequisite, unavailable string) {
		item := protocol.OperationAvailability{Operation: operation, State: "available"}
		if !offered {
			item.State, item.Reason = "unavailable", unavailable
		} else if prerequisite != "" {
			item.State, item.Reason = "requiresMetadata", prerequisite
		}
		support.Operations = append(support.Operations, item)
	}
	const readOwner = "This operation requires an ordinary read-only DuckDB connection with matching helper support."
	const editOwner = "This operation requires a DuckDB profile with reviewed writes enabled."
	const dedicated = "Open a dedicated DuckDB structure editor and review the exact table changes there."
	report("execute", has("execute"), "", "SQL execution is unavailable on this connection.")
	report("cancel", has("cancel"), "", "Cancellation is unavailable on this connection.")
	report("catalog", has("catalog") && has(protocol.DuckDBCatalogCapability), "", "This connection has no DuckDB catalog reader.")
	report(protocol.QueryParametersCapability, readonly && has(protocol.QueryParametersCapability), "", readOwner)
	report("gridEditing", managed && has("gridEditing") && has(protocol.DuckDBReviewedRowsCapability),
		"Load a supported table with a stable key and review the current rows before applying changes.", editOwner)
	report(protocol.TableImportCapability, false, "", "Use a separately reviewed DuckDB transfer for supported imports.")
	report("structure.preview", false, "", dedicated)
	report("structure.apply", false, "", dedicated)
	report("structure.physical.preview", false, "", "DuckDB physical structure previews are unavailable.")
	report("structure.physical.apply", false, "", "DuckDB physical structure changes are unavailable.")
	report("session.monitor", has(protocol.DuckDBLocalMonitorCapability), "", "Local monitoring requires a verified native DuckDB instance.")
	for _, mode := range []string{"plan", "analyze"} {
		report("explain."+mode, readonly && has(protocol.DuckDBExplainCapability) && has(protocol.VisualExplainCapability) &&
			r.ExplainSupport != nil && r.ExplainSupport.Valid() && slices.Contains(r.ExplainSupport.Modes, mode), "", readOwner)
	}
	report("explain.selection", readonly && has(protocol.DuckDBExplainCapability) && has(protocol.VisualExplainCapability) &&
		r.ExplainSupport != nil && r.ExplainSupport.Valid(), "", readOwner)
	report(protocol.DuckDBRunToFileCapability, readonly && has(protocol.DuckDBRunToFileCapability), "", readOwner)
	report(protocol.DuckDBPhysicalBackupCapability, readonly && has(protocol.DuckDBPhysicalBackupCapability), "", readOwner)
	report(protocol.DuckDBLogicalBackupCapability, readonly && has(protocol.DuckDBLogicalBackupCapability),
		"Review the supported objects in the selected database before creating a logical backup.", readOwner)
	report(protocol.DuckDBCheckpointCapability, managed && has(protocol.DuckDBCheckpointCapability),
		"Review the current file and write-ahead log before checkpointing.", editOwner)
	report("tuning.inspect", readonly && has(protocol.DuckDBTuningInspectCapability),
		"Capture a supported JSON Estimate on this connection first.", readOwner)
	r.OperationSupport = support
	r.Capabilities = append(r.Capabilities, protocol.DuckDBOperationSupportCapability)
}
