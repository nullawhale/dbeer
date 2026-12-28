package tableedit

import "reflect"

const DuckDBColumnRenameLimitation = "Rename the nullable BIGINT payload on a plain two-column table."
const DuckDBColumnRenameRisk = "Queries using the original column name must be updated. Apply verifies the original table and exact row values."

func ValidDuckDBColumnRenameDraft(d Draft) bool {
	if len(d.Columns) != 0 || len(d.Changes) != 1 || !d.Valid() ||
		!reflect.DeepEqual(d, Draft{Columns: d.Columns, Changes: d.Changes, AuthoringVersion: 2}) {
		return false
	}
	change := d.Changes[0]
	return change.RenameTo != nil && foldDuckDBIdentifier(change.Name) != foldDuckDBIdentifier(*change.RenameTo) &&
		change == (ColumnChange{Name: change.Name, RenameTo: change.RenameTo})
}

func validDuckDBColumnRenameBaseline(b Baseline) bool {
	if b.Target.Create || b.DuckDBARTIndexCreate || b.DuckDBARTIndexDrop || b.DuckDBARTIndexTableIdentity != "" ||
		b.DuckDBPayloadWiden || b.DuckDBPayloadWidenTableIdentity != "" || b.DuckDBColumnAppend || b.DuckDBColumnAppendTableIdentity != "" ||
		b.DuckDBColumnRenameTableIdentity != "" && b.DuckDBColumnRenameTableIdentity != b.NativeTargetID ||
		len(b.Columns) != 2 || len(b.Limitations) != 1 || b.Limitations[0] != DuckDBColumnRenameLimitation ||
		!validDuckDBCreateObservationShape(b) {
		return false
	}
	return len(b.Keys) == 1 && b.Keys[0].Kind == "primary" && len(b.Keys[0].Columns) == 1 && b.Columns[0].NativeType == "BIGINT" && b.Columns[1].NativeType == "BIGINT"
}

func duckDBColumnRenameObserved(before, after Baseline, plan Plan) bool {
	if !before.DuckDBColumnRename || !after.DuckDBColumnRename ||
		!validDuckDBColumnRenameBaseline(before) || !validDuckDBColumnRenameBaseline(after) ||
		before.NativeTargetID != after.NativeTargetID || before.DuckDBCatalog != after.DuckDBCatalog ||
		before.Fingerprint == after.Fingerprint || !reflect.DeepEqual(before.Keys, after.Keys) || len(plan.Conditions) != 1 {
		return false
	}
	operation := plan.Conditions[0].Operation
	if operation.Kind != "renameColumn" || operation.Change == nil ||
		!ValidDuckDBColumnRenameDraft(Draft{Changes: []ColumnChange{*operation.Change}, AuthoringVersion: 2}) {
		return false
	}
	for i, column := range before.Columns {
		if column.Nullable {
			if column.Name != operation.Change.Name {
				return false
			}
			column.Name = *operation.Change.RenameTo
		}
		if !reflect.DeepEqual(column, after.Columns[i]) {
			return false
		}
	}
	return true
}
