package session

import (
	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	"slices"
)

// Versioned summary fields describe controls that the helper actually exposes.
// Project only a response copy: the Store retains its complete native facts,
// original fingerprint, preservation conditions and execution acknowledgement.
func structureWireReply(retained tableedit.Reply, request tableedit.Request) tableedit.Reply {
	project := func(b *tableedit.Baseline, createEngine string, includeCandidates, nativeStorageAppend, timestampHistory, timestampHistoryAppend bool) *tableedit.Baseline {
		if b == nil {
			return nil
		}
		if b.Engine == "duckdb" && b.DuckDBColumnAppend {
			projected := *b
			projected.DuckDBColumnAppendTableIdentity = b.NativeTargetID
			return &projected
		}
		if b.Engine == "duckdb" && b.DuckDBColumnRename {
			projected := *b
			projected.DuckDBColumnRenameTableIdentity = b.NativeTargetID
			return &projected
		}
		if b.Engine == "duckdb" && (b.DuckDBReconstruction || b.DuckDBTableActions) {
			projected := *b
			projected.DuckDBReconstructionTableIdentity = b.NativeTargetID
			return &projected
		}
		if b.Engine == "duckdb" && b.DuckDBPayloadWiden {
			projected := *b
			projected.DuckDBPayloadWidenTableIdentity = b.NativeTargetID
			return &projected
		}
		if b.Engine == "duckdb" && (b.DuckDBARTIndexCreate || b.DuckDBARTIndexDrop) {
			projected := *b
			projected.DuckDBARTIndexTableIdentity = b.NativeTargetID
			if !request.ObserveDuckDBARTContent {
				projected.DuckDBARTContentDigest = ""
			}
			return &projected
		}
		capabilities := adapter.Capabilities(b.Engine)
		timestampHistory = timestampHistory && b.ObservedMariaDBTimestampHistory() &&
			slices.Contains(capabilities, protocol.StructureMariaDBTimestampHistoryCapability)
		timestampHistoryAppend = timestampHistoryAppend && b.ObservedMariaDBTimestampHistory() &&
			b.MariaDBTimestampHistoryAppendID != "" && slices.Contains(capabilities, protocol.StructureMariaDBTimestampHistoryAppendCapability)
		if b.Engine == "mariadb" && b.Advanced != nil && !b.AdmitsMariaDBRangeAppend() && !b.ObservedExplicitMariaDBCreate(createEngine) &&
			!(nativeStorageAppend && b.MariaDBNativeStorageAppendReady) && !timestampHistory && !timestampHistoryAppend {
			return nil
		}
		if slices.Contains(capabilities, protocol.StructureDestructiveCapability) {
			return b
		}
		projected := *b
		projected.MariaDBTimestampHistoryAppendAvailable = timestampHistoryAppend
		projected.MariaDBTimestampHistory = timestampHistory || timestampHistoryAppend
		projected.MariaDBMixedRebuildAvailable = includeCandidates && request.ObserveMariaDBMixedRebuild &&
			b.Engine == "mariadb" && !b.Target.Create && b.Advanced == nil && b.CandidateMariaDBMixedRebuild &&
			slices.Contains(capabilities, protocol.StructureMariaDBMixedRebuildCapability)
		projected.MariaDBNumericRebuildAvailable = includeCandidates && request.ObserveMariaDBNumericRebuild && b.Engine == "mariadb" && !b.Target.Create &&
			b.CandidateMariaDBNumericRebuild && slices.Contains(capabilities, protocol.StructureMariaDBNumericRebuildCapability)
		if b.Columns != nil {
			projected.Columns = make([]tableedit.ObservedColumn, len(b.Columns))
			copy(projected.Columns, b.Columns)
		}
		signedness := request.ObserveMariaDBSignedness && b.Engine == "mariadb" && slices.Contains(capabilities, protocol.StructureMariaDBSignednessCapability)
		virtualExpression := includeCandidates && request.ObserveMariaDBVirtualExpression && b.Engine == "mariadb" && slices.Contains(capabilities, protocol.StructureMariaDBVirtualExpressionCapability)
		autoIncrementRemoval := includeCandidates && request.ObserveMariaDBAutoIncrementRemoval && b.Engine == "mariadb" && !b.Target.Create &&
			slices.Contains(capabilities, protocol.StructureMariaDBAutoIncrementRemovalCapability)
		autoIncrementEnable := includeCandidates && request.ObserveMariaDBAutoIncrementEnable && b.Engine == "mariadb" && !b.Target.Create &&
			slices.Contains(capabilities, protocol.StructureMariaDBAutoIncrementEnableCapability)
		collation := includeCandidates && request.ObserveMariaDBCollation && b.Engine == "mariadb" && slices.Contains(capabilities, protocol.StructureMariaDBCollationCapability)
		narrowing := includeCandidates && request.ObserveMariaDBIntegerNarrowing && b.Engine == "mariadb" && !b.Target.Create && b.Advanced == nil &&
			slices.Contains(capabilities, protocol.StructureMariaDBIntegerNarrowingCapability)
		charset := includeCandidates && request.ObserveMariaDBCharset && b.Engine == "mariadb" && !b.Target.Create && b.Advanced == nil &&
			slices.Contains(capabilities, protocol.StructureMariaDBCharsetCapability)
		varcharWiden := includeCandidates && request.ObserveMariaDBVarcharWiden && b.Engine == "mariadb" &&
			!b.Target.Create && b.Advanced == nil && slices.Contains(capabilities, protocol.StructureMariaDBVarcharWidenCapability)
		varcharNarrowing := includeCandidates && request.ObserveMariaDBVarcharNarrowing && b.Engine == "mariadb" &&
			!b.Target.Create && b.Advanced == nil && slices.Contains(capabilities, protocol.StructureMariaDBVarcharNarrowingCapability)
		decimalNarrowing := includeCandidates && request.ObserveMariaDBDecimalNarrowing && b.Engine == "mariadb" &&
			!b.Target.Create && b.Advanced == nil && slices.Contains(capabilities, protocol.StructureMariaDBDecimalNarrowingCapability)
		for i := range projected.Columns {
			projected.Columns[i].MariaDBDecimalNarrowingAvailable = decimalNarrowing && projected.Columns[i].CandidateMariaDBDecimalNarrowing
			projected.Columns[i].MariaDBVarcharNarrowingAvailable = varcharNarrowing && projected.Columns[i].CandidateMariaDBVarcharNarrowing
			projected.Columns[i].MariaDBVarcharWidenCollation = ""
			if varcharWiden {
				projected.Columns[i].MariaDBVarcharWidenCollation = projected.Columns[i].CandidateMariaDBVarcharWidenCollation
			}
			projected.Columns[i].MariaDBCharset = ""
			if charset {
				projected.Columns[i].MariaDBCharset = projected.Columns[i].CandidateMariaDBCharset
			}
			projected.Columns[i].MariaDBIntegerNarrowingDefinition = ""
			if narrowing {
				projected.Columns[i].MariaDBIntegerNarrowingDefinition = projected.Columns[i].CandidateMariaDBIntegerNarrowing
			}
			projected.Columns[i].MariaDBAutoIncrementEnableDefinition = ""
			if autoIncrementEnable {
				projected.Columns[i].MariaDBAutoIncrementEnableDefinition = projected.Columns[i].AutoIncrementEnableCandidate
			}
			if autoIncrementRemoval {
				projected.Columns[i].MariaDBAutoIncrementRemovalDefinition = projected.Columns[i].AutoIncrementRemovalCandidate
			} else {
				projected.Columns[i].MariaDBAutoIncrementRemovalDefinition = ""
			}
			if collation {
				projected.Columns[i].MariaDBCollation = projected.Columns[i].CandidateMariaDBCollation
			} else {
				projected.Columns[i].MariaDBCollation = ""
			}
			if virtualExpression {
				projected.Columns[i].MariaDBVirtualExpression = projected.Columns[i].CandidateMariaDBVirtualExpression
			} else {
				projected.Columns[i].MariaDBVirtualExpression = nil
			}
			if !signedness || !projected.Columns[i].CanChangeSignedness {
				projected.Columns[i].Unsigned = nil
			}
			projected.Columns[i].Charset = nil
			projected.Columns[i].Collation = nil
		}
		return &projected
	}
	retained.Baseline = project(retained.Baseline, request.MariaDBCreateEngine, true, request.ObserveMariaDBNativeStorageAppend, request.ReconcileMariaDBTimestampHistory, request.ObserveMariaDBTimestampHistoryAppend)
	if retained.Outcome != nil {
		outcome := *retained.Outcome
		nativeStorageAppend := outcome.Observed != nil && outcome.Observed.MariaDBNativeStorageAppendReady &&
			outcome.Observed.ObservedExplicitMariaDBCreate(outcome.MariaDBNativeStorageAppend)
		outcome.Observed = project(outcome.Observed, outcome.MariaDBCreateEngine, false, nativeStorageAppend, outcome.MariaDBTimestampHistory && outcome.State == "applied", outcome.MariaDBTimestampHistoryAppend && outcome.State == "applied")
		if outcome.MariaDBNativeStorageAppend != "" && !nativeStorageAppend {
			outcome.Observed = nil
		}
		if outcome.MariaDBTimestampHistory && (outcome.Observed == nil || !outcome.Observed.MariaDBTimestampHistory) {
			outcome.Observed = nil
		}
		if outcome.MariaDBCreateEngine != "" && (outcome.Observed == nil || !outcome.Observed.ObservedExplicitMariaDBCreate(outcome.MariaDBCreateEngine)) {
			outcome.Observed = nil
		}
		if retained.Outcome.Observed != nil && outcome.Observed == nil && outcome.RefreshError == "" {
			outcome.RefreshError = "Advanced MariaDB observation is unavailable in this partial workflow. The retained execution acknowledgement is unchanged; reconcile explicitly."
		}
		retained.Outcome = &outcome
	}
	return retained
}
