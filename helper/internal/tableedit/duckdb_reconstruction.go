package tableedit

import (
	"reflect"
	"slices"
	"strings"

	"dbeer/helper/internal/duckscalar"
)

const DuckDBReconstructionLimitation = "Rebuild a plain table with up to 16 supported scalar columns and an ordered primary key. The proof is limited to 1,000 rows and 8 MiB."
const DuckDBKeylessReconstructionLimitation = "Rebuild a plain table without a primary key. Verify every row including duplicates within 1,000 rows, 16 columns and 8 MiB."
const DuckDBReconstructionRisk = "This rewrites the table in one transaction, changes its native identity, and requires extra disk space. Reload open grids after committing."

const DuckDBNumericConversionRisk = "Changing numeric type can round values permanently. An overflow cancels the entire rebuild."

func duckDBNumericType(native string) bool {
	return native == "INTEGER" || native == "BIGINT" || duckscalar.ValueKind(native) == "integer" || strings.HasPrefix(native, "DECIMAL(")
}

func DuckDBReconstructionRisks(d Draft) []string {
	risks := []string{DuckDBReconstructionRisk}
	if slices.ContainsFunc(d.Changes, func(c ColumnChange) bool { return c.Type != nil }) {
		risks = append(risks, DuckDBNumericConversionRisk)
	}
	if slices.ContainsFunc(d.Changes, func(c ColumnChange) bool { return c.Drop }) {
		risks = append(risks, DuckDBDropColumnRisk)
	}
	if slices.ContainsFunc(d.Changes, func(c ColumnChange) bool { return c.Nullable != nil && !*c.Nullable }) {
		risks = append(risks, DuckDBRequireColumnRisk)
	}
	if key := DuckDBReconstructionKey(d); key != nil && key.Action != "add" {
		risks = append(risks, DuckDBKeyRemovalRisk)
	}
	return risks
}

func ValidDuckDBReconstructionDraft(d Draft) bool {
	if DuckDBReconstructionKey(d) != nil || DuckDBReconstructionBackfill(d) != nil || DuckDBReconstructionEdits(d) != nil {
		return true
	}
	return len(d.Columns) == 0 && (d.ColumnOrder == nil || len(d.ColumnOrder) >= 2 && len(d.ColumnOrder) <= DuckDBCreateMaxColumns) &&
		reflect.DeepEqual(d, Draft{Columns: d.Columns, AuthoringVersion: 5, Reconstruct: true, AllowDestructive: true, ColumnOrder: d.ColumnOrder}) && d.Valid()
}

func DuckDBReconstructionStage(id string) string {
	if len(id) != 48 {
		return ""
	}
	for _, ch := range id {
		if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f') {
			return ""
		}
	}
	return "__dbeer_rebuild_" + id
}

func DuckDBReconstructionOrder(base Baseline, draft Draft) ([]string, error) {
	if !base.DuckDBReconstruction || !ValidBaseline(base) || !ValidDuckDBReconstructionDraft(draft) {
		return nil, ErrUnsupported
	}
	key := DuckDBReconstructionKey(draft)
	if DuckDBReconstructionKeys(base, key) == nil ||
		len(base.Keys) > duckDBPrimaryCount(base.Keys) && key == nil && draft.ColumnOrder == nil && len(draft.Columns)+len(draft.Changes) == 0 {
		return nil, ErrUnsupported
	}
	if fill := DuckDBReconstructionBackfill(draft); fill != nil {
		if len(base.Columns) == DuckDBCreateMaxColumns {
			return nil, ErrUnsupported
		}
		if fill.Source != "" && !slices.ContainsFunc(base.Columns, func(column ObservedColumn) bool {
			return column.Name == fill.Source && column.NativeType == DuckDBScalarNativeType(fill.Column.Type)
		}) {
			return nil, ErrUnsupported
		}
		name := foldDuckDBIdentifier(fill.Column.Name)
		order := make([]string, len(base.Columns), len(base.Columns)+1)
		for i, column := range base.Columns {
			if foldDuckDBIdentifier(column.Name) == name {
				return nil, ErrUnsupported
			}
			order[i] = column.Name
		}
		// The typed backfill has already round-tripped through the DuckDB
		// renderer. Its quoted identifiers may include literal backslashes.
		return append(order, fill.Column.Name), nil
	}
	if edits := DuckDBReconstructionEdits(draft); edits != nil {
		projection, err := edits.Project(base)
		if err != nil {
			return nil, err
		}
		order := make([]string, len(projection.Columns))
		for i, c := range projection.Columns {
			order[i] = c.Name
		}
		return order, nil
	}
	if key != nil {
		order := make([]string, len(base.Columns))
		for i, column := range base.Columns {
			order[i] = column.Name
		}
		return order, nil
	}
	order, err := ReconstructionOrder(base, draft)
	if err != nil {
		return nil, err
	}
	if draft.ColumnOrder != nil && slices.EqualFunc(base.Columns, order, func(column ObservedColumn, name string) bool {
		return column.Name == name
	}) {
		return nil, ErrUnsupported
	}
	return order, nil
}

func DuckDBReconstructionColumns(base Baseline, draft Draft) ([]ObservedColumn, error) {
	if edits := DuckDBReconstructionEdits(draft); edits != nil {
		projection, err := edits.Project(base)
		if err != nil {
			return nil, err
		}
		if !preservedDuckDBViews(base, projection.Columns, projection) {
			return nil, ErrUnsupported
		}
		return projection.Columns, nil
	}
	order, err := DuckDBReconstructionOrder(base, draft)
	if err != nil {
		return nil, err
	}
	fill := DuckDBReconstructionBackfill(draft)
	if fill != nil {
		order = order[:len(order)-1]
	}
	columns, ok := orderedDuckDBReconstructionColumns(base, order)
	if !ok {
		return nil, ErrUnsupported
	}
	if fill != nil {
		columns = append(columns, ObservedColumn{Name: fill.Column.Name, NativeType: DuckDBScalarNativeType(fill.Column.Type)})
	}
	if !preservedDuckDBViews(base, columns, nil) {
		return nil, ErrUnsupported
	}
	return columns, nil
}

func orderedDuckDBReconstructionColumns(base Baseline, order []string) ([]ObservedColumn, bool) {
	if len(order) != len(base.Columns) {
		return nil, false
	}
	remaining := make(map[string]ObservedColumn, len(base.Columns))
	for _, column := range base.Columns {
		remaining[column.Name] = column
	}
	columns := make([]ObservedColumn, 0, len(order))
	for _, name := range order {
		column, found := remaining[name]
		if !found {
			return nil, false
		}
		delete(remaining, name)
		columns = append(columns, column)
	}
	return columns, true
}

func validDuckDBReconstructionBaseline(b Baseline) bool {
	if b.Engine != "duckdb" || !validDuckDBViews(b) || b.Target.Create || b.DuckDBARTIndexCreate || b.DuckDBARTIndexDrop || b.DuckDBARTIndexTableIdentity != "" ||
		b.DuckDBPayloadWiden || b.DuckDBPayloadWidenTableIdentity != "" || b.DuckDBColumnAppend || b.DuckDBColumnAppendTableIdentity != "" ||
		b.DuckDBColumnRename || b.DuckDBColumnRenameTableIdentity != "" || !IsDigest(b.NativeTargetID) ||
		b.DuckDBReconstructionTableIdentity != "" && b.DuckDBReconstructionTableIdentity != b.NativeTargetID ||
		len(b.Columns) == 0 || len(b.Columns) > DuckDBCreateMaxColumns || !validDuckDBReconstructionIndexes(b.Indexes, b.Columns) || !validDuckDBComments(b.DuckDBComments, len(b.Columns)) ||
		b.Keys == nil {
		return false
	}
	limitation := DuckDBKeylessReconstructionLimitation
	if duckDBPrimaryCount(b.Keys) == 1 {
		limitation = DuckDBReconstructionLimitation
	}
	return slices.Equal(b.Limitations, []string{limitation}) && validDuckDBCreatedDefinition(b.Target, b.Columns, b.Keys)
}

func validDuckDBReconstructionPreview(base Baseline, draft Draft, prepared Prepared) bool {
	order, err := DuckDBReconstructionOrder(base, draft)
	proof := prepared.Reconstruction
	stage := DuckDBReconstructionStage(base.ID)
	key := DuckDBReconstructionKey(draft)
	conditionsValid := key == nil && len(prepared.Conditions) == 0
	if key != nil && len(prepared.Conditions) == 1 {
		condition := prepared.Conditions[0]
		conditionsValid = IsDigest(condition.NativeTargetID) && (key.Kind == "foreign" && key.Action != "drop" || condition.NativeTargetID == base.NativeTargetID) &&
			reflect.DeepEqual(condition, Condition{NativeTargetID: condition.NativeTargetID,
				Operation: Operation{Kind: DuckDBReconstructionKeyOperation(*key), Key: key}})
	}
	return conditionsValid && err == nil && stage != "" && proof != nil && IsDigest(proof.AdvancedDataProof) &&
		reflect.DeepEqual(*proof, Reconstruction{Method: "duckdbReconstruction", TemporaryTable: stage,
			ColumnOrder: order, AdvancedDataProof: proof.AdvancedDataProof, DuckDBBackfill: DuckDBReconstructionBackfill(draft),
			DuckDBEdits: DuckDBReconstructionEdits(draft)}) &&
		len(prepared.SQL) == 1 && slices.Equal(prepared.Risks, DuckDBReconstructionRisks(draft)) &&
		len(prepared.References)+len(prepared.ValidationChecks)+len(prepared.Consequences)+len(prepared.IndexGuards)+len(prepared.Types) == 0 &&
		prepared.ResultTarget == nil && !prepared.DroppedTarget && prepared.AdvancedProof == nil
}

func duckDBReconstructionObserved(before, after Baseline, plan Plan) bool {
	if !before.DuckDBReconstruction || !after.DuckDBReconstruction ||
		!validDuckDBReconstructionBaseline(before) || !validDuckDBReconstructionBaseline(after) ||
		before.NativeTargetID == after.NativeTargetID || before.Fingerprint == after.Fingerprint ||
		before.DuckDBCatalog != after.DuckDBCatalog ||
		plan.Reconstruction == nil || plan.Reconstruction.Method != "duckdbReconstruction" || !plan.Destructive {
		return false
	}
	if !duckDBReconstructionMetadataMatches(before, after, plan.Reconstruction.DuckDBEdits) {
		return false
	}
	if edits := plan.Reconstruction.DuckDBEdits; edits != nil {
		projection, err := edits.Project(before)
		return err == nil && plan.Reconstruction.DuckDBBackfill == nil && len(plan.Conditions) == 0 && reflect.DeepEqual(projection.Keys, after.Keys) &&
			reflect.DeepEqual(projection.Columns, after.Columns) && slices.EqualFunc(projection.Columns, plan.Reconstruction.ColumnOrder,
			func(column ObservedColumn, name string) bool { return column.Name == name })
	}
	if fill := plan.Reconstruction.DuckDBBackfill; fill != nil {
		draft := fill.Draft()
		columns, err := DuckDBReconstructionColumns(before, draft)
		return err == nil && len(plan.Conditions) == 0 && reflect.DeepEqual(before.Keys, after.Keys) &&
			reflect.DeepEqual(columns, after.Columns) && slices.EqualFunc(columns, plan.Reconstruction.ColumnOrder,
			func(column ObservedColumn, name string) bool { return column.Name == name })
	}
	columns, ok := orderedDuckDBReconstructionColumns(before, plan.Reconstruction.ColumnOrder)
	var key *KeyEdit
	if len(plan.Conditions) == 1 {
		key = plan.Conditions[0].Operation.Key
		if key == nil || plan.Conditions[0].Operation.Kind != DuckDBReconstructionKeyOperation(*key) {
			return false
		}
	} else if len(plan.Conditions) != 0 {
		return false
	}
	return ok && reflect.DeepEqual(columns, after.Columns) && reflect.DeepEqual(DuckDBReconstructionKeys(before, key), after.Keys)
}
