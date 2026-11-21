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
func structureWireReply(retained tableedit.Reply, observedCreateEngine string, observeMariaDBSignedness, observeMariaDBVirtualExpression, observeMariaDBAutoIncrementRemoval bool) tableedit.Reply {
	project := func(b *tableedit.Baseline, createEngine string, includeVirtualExpression, removalOptIn bool) *tableedit.Baseline {
		if b != nil && b.Engine == "mariadb" && b.Advanced != nil && !b.AdmitsMariaDBRangeAppend() && !b.ObservedExplicitMariaDBCreate(createEngine) {
			return nil
		}
		if b == nil || slices.Contains(adapter.Capabilities(b.Engine), protocol.StructureDestructiveCapability) {
			return b
		}
		projected := *b
		if b.Columns != nil {
			projected.Columns = make([]tableedit.ObservedColumn, len(b.Columns))
			copy(projected.Columns, b.Columns)
		}
		signedness := observeMariaDBSignedness && b.Engine == "mariadb" && slices.Contains(adapter.Capabilities(b.Engine), protocol.StructureMariaDBSignednessCapability)
		virtualExpression := includeVirtualExpression && b.Engine == "mariadb" && slices.Contains(adapter.Capabilities(b.Engine), protocol.StructureMariaDBVirtualExpressionCapability)
		autoIncrementRemoval := removalOptIn && b.Engine == "mariadb" && !b.Target.Create &&
			slices.Contains(adapter.Capabilities(b.Engine), protocol.StructureMariaDBAutoIncrementRemovalCapability)
		for i := range projected.Columns {
			if autoIncrementRemoval {
				projected.Columns[i].MariaDBAutoIncrementRemovalDefinition = projected.Columns[i].AutoIncrementRemovalCandidate
			} else {
				projected.Columns[i].MariaDBAutoIncrementRemovalDefinition = ""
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
	retained.Baseline = project(retained.Baseline, observedCreateEngine, observeMariaDBVirtualExpression, observeMariaDBAutoIncrementRemoval)
	if retained.Outcome != nil {
		outcome := *retained.Outcome
		outcome.Observed = project(outcome.Observed, outcome.MariaDBCreateEngine, false, false)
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
