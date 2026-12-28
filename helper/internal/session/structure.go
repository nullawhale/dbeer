package session

import (
	"context"
	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	"encoding/json"
	"slices"
	"strings"
)

func isStructure(t string) bool { return strings.HasPrefix(t, "structure.") }
func (owner *owner) runStructure(ctx context.Context, physical adapter.Session, c protocol.Command) protocol.Response {
	if strings.HasPrefix(c.Type, "structure.physical.") {
		return owner.runPhysical(ctx, physical, c)
	}
	if owner.physicalDDL.NeedsReconciliation() && c.Type != "structure.status" {
		return rejectedCommand(c, "policy", "Reconcile retained physical execution before another structure operation.")
	}
	if strings.HasPrefix(c.Type, "structure.migration.") {
		return owner.runMigration(ctx, physical, c)
	}
	reject := func(category, message string) protocol.Response {
		r := rejectedCommand(c, category, message)
		r.Connected = physical.TransactionStatus() != "unknown"
		r.TransactionStatus = physical.TransactionStatus()
		return r
	}
	a, ok := physical.(tableedit.Adapter)
	if !ok {
		return reject("unsupported", "This database does not support structure editing.")
	}
	r := protocol.Response{Type: c.Type + ".result", Connected: true, TransactionStatus: physical.TransactionStatus()}
	if c.Structure == nil || !c.Structure.Valid(c.Type) {
		return reject("protocol", "Invalid structure request.")
	}
	if c.Structure.ObserveDuckDBViews && duckDBStructureCapability(physical) != protocol.DuckDBReconstructionCapability {
		return reject("unsupported", "View preservation requires a dedicated DuckDB reconstruction session.")
	}
	if c.Structure.ObserveDuckDBARTContent && duckDBStructureCapability(physical) != protocol.DuckDBARTIndexCreateCapability {
		return reject("unsupported", "A content comparison requires a dedicated DuckDB ART creation owner.")
	}
	if c.Structure.ObserveMariaDBTimestampHistoryAppend {
		if _, mariaDB := physical.(tableedit.MariaDBScopedPhysicalInspector); !mariaDB {
			return reject("unsupported", "Timestamp history append is a MariaDB structure operation.")
		}
	}
	if !owner.structureOnly {
		return reject("policy", "Open a separate idle session for structure editing.")
	}
	// Status reads retained execution evidence without touching the database.
	// It remains available if the original DDL connection has an unknown state.
	if c.Type != "structure.status" && physical.TransactionStatus() != "idle" {
		return reject("policy", "Open a separate idle session for structure editing.")
	}
	var result tableedit.Reply
	var err error
	switch c.Type {
	case "structure.load":
		if owner.migration.NeedsReconciliation() {
			return reject("policy", "Reconcile retained migration execution before loading another structure draft.")
		}
		owner.migration.Close()
		owner.invalidateGrant()
		result, err = owner.structure.Load(ctx, a, *c.Structure.Target)
		if err == nil && result.Baseline != nil && len(result.Baseline.DuckDBViews) > 0 && !c.Structure.ObserveDuckDBViews {
			owner.structure.Close()
			return reject("unsupported", "Review the existing view projections before reconstructing this table.")
		}
		owner.mariaDBNativeStorageAppendLoaded = err == nil && c.Structure.ObserveMariaDBNativeStorageAppend &&
			result.Baseline != nil && result.Baseline.Engine == "mariadb" && result.Baseline.MariaDBNativeStorageAppendReady
		owner.mariaDBTimestampHistoryAppendLoaded = err == nil && c.Structure.ObserveMariaDBTimestampHistoryAppend &&
			result.Baseline != nil && result.Baseline.ObservedMariaDBTimestampHistory() && result.Baseline.MariaDBTimestampHistoryAppendID != ""
		owner.mariaDBMixedRebuildLoaded = err == nil && c.Structure.ObserveMariaDBMixedRebuild &&
			result.Baseline != nil && result.Baseline.Engine == "mariadb" && result.Baseline.CandidateMariaDBMixedRebuild
		owner.mariaDBVarcharNarrowingLoaded = err == nil && c.Structure.ObserveMariaDBVarcharNarrowing &&
			result.Baseline != nil && result.Baseline.Engine == "mariadb" &&
			slices.ContainsFunc(result.Baseline.Columns, func(column tableedit.ObservedColumn) bool { return column.CandidateMariaDBVarcharNarrowing })
		owner.mariaDBDecimalNarrowingLoaded = err == nil && c.Structure.ObserveMariaDBDecimalNarrowing &&
			result.Baseline != nil && result.Baseline.Engine == "mariadb" &&
			slices.ContainsFunc(result.Baseline.Columns, func(column tableedit.ObservedColumn) bool { return column.CandidateMariaDBDecimalNarrowing })
		owner.mariaDBVarcharWidenLoaded = err == nil && c.Structure.ObserveMariaDBVarcharWiden &&
			result.Baseline != nil && result.Baseline.Engine == "mariadb" &&
			slices.ContainsFunc(result.Baseline.Columns, func(column tableedit.ObservedColumn) bool {
				return column.CandidateMariaDBVarcharWidenCollation != ""
			})
		owner.mariaDBCharsetLoaded = err == nil && c.Structure.ObserveMariaDBCharset &&
			result.Baseline != nil && result.Baseline.Engine == "mariadb" &&
			slices.ContainsFunc(result.Baseline.Columns, func(column tableedit.ObservedColumn) bool { return column.CandidateMariaDBCharset != "" })
		owner.mariaDBIntegerNarrowingLoaded = err == nil && c.Structure.ObserveMariaDBIntegerNarrowing &&
			result.Baseline != nil && result.Baseline.Engine == "mariadb" &&
			slices.ContainsFunc(result.Baseline.Columns, func(column tableedit.ObservedColumn) bool {
				return column.CandidateMariaDBIntegerNarrowing != ""
			})
		owner.mariaDBAutoIncrementEnableLoaded = err == nil && c.Structure.ObserveMariaDBAutoIncrementEnable &&
			result.Baseline != nil && result.Baseline.Engine == "mariadb" &&
			slices.ContainsFunc(result.Baseline.Columns, func(column tableedit.ObservedColumn) bool { return column.AutoIncrementEnableCandidate != "" })
	case "structure.preview":
		if owner.migration.NeedsReconciliation() {
			return reject("policy", "Reconcile retained migration execution before preparing another structure draft.")
		}
		owner.migration.Close()
		owner.invalidateGrant()
		if c.Structure.Draft.MariaDBTimestampHistoryAppend && !owner.mariaDBTimestampHistoryAppendLoaded {
			return reject("unsupported", "Load an eligible timestamp history table with effective KEEP on this dedicated owner before reviewing append.")
		}
		if c.Structure.Draft.MariaDBMixedRebuild && !owner.mariaDBMixedRebuildLoaded {
			return reject("unsupported", "Load the table with the scoped MariaDB mixed rebuild observation before reviewing FORCE.")
		}
		if c.Structure.Draft.MariaDBDecimalNarrowing && !owner.mariaDBDecimalNarrowingLoaded {
			return reject("unsupported", "Load the eligible MariaDB DECIMAL table with explicit narrowing observation before reviewing the change.")
		}
		if c.Structure.Draft.MariaDBVarcharNarrowing && !owner.mariaDBVarcharNarrowingLoaded {
			return reject("unsupported", "Load an eligible column with the scoped MariaDB VARCHAR narrowing observation before reviewing COPY.")
		}
		if c.Structure.Draft.MariaDBVarcharWiden && !owner.mariaDBVarcharWidenLoaded {
			return reject("unsupported", "Load an eligible column with the scoped MariaDB VARCHAR observation before reviewing the locked widening.")
		}
		if c.Structure.DuckDBReconstructionChecks {
			result, err = owner.structure.CheckedDuckDBPreview(ctx, a, c.Structure.BaselineID, *c.Structure.Draft)
		} else {
			result, err = owner.structure.PreviewContext(ctx, a, c.Structure.BaselineID, *c.Structure.Draft)
		}
		if err == nil && result.Plan.IsMariaDBAutoIncrementEnable() && !owner.mariaDBAutoIncrementEnableLoaded {
			owner.structure.Close()
			return reject("unsupported", "Load the table with the scoped MariaDB AUTO_INCREMENT enable observation before reviewing COPY.")
		}
		if err == nil && result.Plan.IsMariaDBNativeStorageAppend() && !owner.mariaDBNativeStorageAppendLoaded {
			owner.structure.Close()
			return reject("unsupported", "Load the table with the scoped MariaDB storage append option before reviewing COPY.")
		}
		if err == nil && result.Plan.IsMariaDBCharsetConversion() && !owner.mariaDBCharsetLoaded {
			owner.structure.Close()
			return reject("unsupported", "Load an eligible column with the scoped MariaDB charset observation before reviewing COPY.")
		}
		if err == nil && result.Plan.IsMariaDBIntegerNarrowing() && !owner.mariaDBIntegerNarrowingLoaded {
			owner.structure.Close()
			return reject("unsupported", "Load the table with the scoped MariaDB integer narrowing option before reviewing COPY.")
		}
	case "structure.validate":
		result, err = owner.structure.Validate(ctx, a, *c.Structure.Validation)
	case "structure.apply":
		result, err = owner.structure.Apply(ctx, a, *c.Structure.Apply)
		if err == nil {
			owner.mariaDBTimestampHistoryAppendLoaded = false
		}
	case "structure.status":
		result = owner.structure.Status()
	case "structure.close":
		owner.invalidateGrant()
		owner.structure.Close()
		owner.mariaDBNativeStorageAppendLoaded = false
		owner.mariaDBTimestampHistoryAppendLoaded = false
		owner.mariaDBMixedRebuildLoaded = false
		owner.mariaDBVarcharWidenLoaded = false
		owner.mariaDBVarcharNarrowingLoaded = false
		owner.mariaDBDecimalNarrowingLoaded = false
		owner.mariaDBCharsetLoaded = false
		owner.mariaDBIntegerNarrowingLoaded = false
		owner.mariaDBAutoIncrementEnableLoaded = false
	default:
		return reject("protocol", "Unknown structure operation.")
	}
	if err != nil {
		r = rejectedCommand(c, "validation", err.Error())
		r.Connected = physical.TransactionStatus() != "unknown"
	}
	r.TransactionStatus = physical.TransactionStatus()
	r.Connected = r.TransactionStatus != "unknown"
	if err == nil {
		storage := c.Structure.MariaDBCreateEngine
		if storage != "" && (result.Baseline == nil || result.Baseline.Engine != "mariadb" ||
			!result.Baseline.Target.Create && !result.Baseline.ObservedExplicitMariaDBCreate(storage)) {
			owner.structure.Close()
			return reject("unsupported", "The existing table does not match the selected MariaDB storage kind.")
		}
		reconcileHistory := c.Structure.ReconcileMariaDBTimestampHistory && result.Baseline != nil &&
			result.Baseline.ObservedMariaDBTimestampHistory()
		if c.Structure.ReconcileMariaDBTimestampHistory && !reconcileHistory {
			owner.structure.Close()
			return reject("unsupported", "The current table has no verified implicit timestamp system period in this scope.")
		}
		if result.Baseline != nil && result.Baseline.Engine == "mariadb" && result.Baseline.Advanced != nil && !result.Baseline.AdmitsMariaDBRangeAppend() &&
			!result.Baseline.ObservedExplicitMariaDBCreate(storage) && !owner.mariaDBNativeStorageAppendLoaded && !reconcileHistory && !owner.mariaDBTimestampHistoryAppendLoaded {
			owner.structure.Close()
			if c.Structure.ObserveMariaDBTimestampHistoryAppend && result.Baseline.ObservedMariaDBTimestampHistory() {
				return reject("unsupported", "History append requires this dedicated owner to already have system_versioning_alter_history=KEEP and complete lock and native metadata access.")
			}
			return reject("unsupported", "This MariaDB storage, partition or history table requires a separately reviewed native SQL workflow; advanced structure authoring is deferred.")
		}
		request := *c.Structure
		request.ObserveMariaDBNativeStorageAppend = c.Type == "structure.load" && owner.mariaDBNativeStorageAppendLoaded
		request.ObserveMariaDBAutoIncrementEnable = c.Type == "structure.load" && owner.mariaDBAutoIncrementEnableLoaded
		request.ObserveMariaDBTimestampHistoryAppend = c.Type == "structure.load" && owner.mariaDBTimestampHistoryAppendLoaded
		request.ObserveMariaDBMixedRebuild = c.Type == "structure.load" && owner.mariaDBMixedRebuildLoaded
		request.ObserveMariaDBDecimalNarrowing = c.Type == "structure.load" && owner.mariaDBDecimalNarrowingLoaded
		request.ObserveMariaDBVarcharNarrowing = c.Type == "structure.load" && owner.mariaDBVarcharNarrowingLoaded
		request.ObserveMariaDBVarcharWiden = c.Type == "structure.load" && owner.mariaDBVarcharWidenLoaded
		request.ObserveMariaDBCharset = c.Type == "structure.load" && owner.mariaDBCharsetLoaded
		wireReply := structureWireReply(result, request)
		r.Structure = &wireReply
	}
	encoded, encodeErr := json.Marshal(r)
	if encodeErr != nil || len(encoded) > 8<<20 {
		if r.Structure != nil && r.Structure.Outcome != nil {
			r.Structure.Outcome.Observed = nil
			r.Structure.Outcome.RefreshError = "Observation exceeded the response size limit. Execution acknowledgement is retained; reconcile explicitly."
		} else {
			return reject("limit", "Structure metadata exceeds the response size limit.")
		}
	}
	return r
}
