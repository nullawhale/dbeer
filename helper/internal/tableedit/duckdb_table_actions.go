package tableedit

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
)

const DuckDBTableActionsLimit = "Review one table rename or removal. DuckDB checks the original file, table definition and every row before applying the change."
const DuckDBTableRenameRisk = "The original name will no longer resolve. Update any external queries that use it."
const DuckDBTableDropRisk = "This permanently removes the table, its constraints and all of its rows. DuckDB will refuse the removal if it finds dependencies."
const DuckDBTableDropIndexesRisk = "All listed ART indexes belong to this table and will also be removed."

func DuckDBTableRowSummary(count uint64) string {
	if count == 1 {
		return "Reviewed 1 row."
	}
	return "Reviewed " + strconv.FormatUint(count, 10) + " rows."
}

func (r Request) ValidDuckDBTableActions(command string) bool {
	return r.validDuckDBStructure(command, false) && (command != "structure.preview" || ValidDuckDBTableActionDraft(*r.Draft))
}

func ValidDuckDBTableActionDraft(d Draft) bool {
	if !d.Valid() || len(d.Columns) != 0 || !d.AllowDestructive {
		return false
	}
	if d.DropTable {
		return reflect.DeepEqual(d, Draft{Columns: d.Columns, AuthoringVersion: 4, DropTable: true, AllowDestructive: true})
	}
	return d.RenameTable != nil && reflect.DeepEqual(d, Draft{Columns: d.Columns, AuthoringVersion: 2, RenameTable: d.RenameTable, AllowDestructive: true})
}

// Reuse the complete bounded reconstruction metadata format, with a different
// operation marker. Never admit a reconstruction draft on this owner.
func validDuckDBTableActionsBaseline(b Baseline) bool {
	if !b.DuckDBTableActions || b.DuckDBReconstruction || len(b.Limitations) != 2 || b.Limitations[0] != DuckDBTableActionsLimit ||
		slices.ContainsFunc(b.Keys, func(key Key) bool { return key.Kind == "foreign" }) {
		return false
	}
	fields := strings.Fields(b.Limitations[1])
	if len(fields) != 3 {
		return false
	}
	count, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil || count > 1000 || b.Limitations[1] != DuckDBTableRowSummary(count) {
		return false
	}
	b.Limitations = []string{DuckDBKeylessReconstructionLimitation}
	if duckDBPrimaryCount(b.Keys) == 1 {
		b.Limitations = []string{DuckDBReconstructionLimitation}
	}
	return validDuckDBReconstructionBaseline(b)
}

func DuckDBTableActionAllowed(base Baseline, d Draft) bool {
	return base.DuckDBTableActions && ValidBaseline(base) && ValidDuckDBTableActionDraft(d) &&
		(d.DropTable || len(base.Indexes) == 0 && foldDuckDBIdentifier(base.Target.Table) != foldDuckDBIdentifier(*d.RenameTable))
}

func DuckDBTableRenameObserved(base, fresh Baseline, target Target) bool {
	return base.DuckDBTableActions && fresh.DuckDBTableActions && ValidBaseline(fresh) &&
		fresh.Target == target && target.Schema == base.Target.Schema && foldDuckDBIdentifier(target.Table) != foldDuckDBIdentifier(base.Target.Table) &&
		base.Scope == fresh.Scope && base.NativeTargetID == fresh.NativeTargetID && base.DuckDBCatalog == fresh.DuckDBCatalog &&
		base.Fingerprint != fresh.Fingerprint && slices.Equal(base.Limitations, fresh.Limitations) &&
		reflect.DeepEqual(base.Columns, fresh.Columns) && reflect.DeepEqual(base.Keys, fresh.Keys) &&
		reflect.DeepEqual(base.DuckDBComments, fresh.DuckDBComments) && len(base.Indexes)+len(fresh.Indexes) == 0
}

func (s *Store) recordDuckDBTableAction(base Baseline, plan Plan, executions []Execution) (Reply, error) {
	if s.outcome.State == "applied" && len(executions) == 1 && len(plan.Conditions) == 1 && plan.Destructive &&
		plan.Conditions[0].NativeTargetID == base.NativeTargetID {
		execution, operation := executions[0], plan.Conditions[0].Operation
		if plan.DroppedTarget && operation.Kind == "dropTable" && plan.ResultTarget == nil {
			s.outcome.DroppedTarget = true
			if execution.Message == "" && execution.Observation == nil {
				return Reply{Outcome: s.outcome}, nil
			}
		} else if plan.ResultTarget != nil && operation.Kind == "renameTable" && operation.Name != nil &&
			*operation.Name == plan.ResultTarget.Table && execution.Message == "" && execution.Observation != nil &&
			DuckDBTableRenameObserved(base, *execution.Observation, *plan.ResultTarget) {
			fresh := *execution.Observation
			fresh.ID = Token()
			s.outcome.Observed = &fresh
			return Reply{Outcome: s.outcome}, nil
		}
	}
	s.outcome.RefreshError = "Inspect the current DuckDB table names separately to reconcile this retained result."
	return Reply{Outcome: s.outcome}, nil
}
