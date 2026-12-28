package tableedit

import (
	"encoding/json"
	"reflect"
	"strings"
	"unicode/utf8"
)

func ValidBaseline(b Baseline) bool {
	if b.DuckDBEnum != nil && (b.Engine != "duckdb" || b.Target.Create || b.DuckDBARTIndexCreate || b.DuckDBARTIndexDrop || b.DuckDBPayloadWiden || b.DuckDBColumnAppend || b.DuckDBColumnRename || b.DuckDBReconstruction || b.DuckDBTableActions) {
		return false
	}
	if b.DuckDBViews != nil && (b.Engine != "duckdb" || !b.DuckDBReconstruction || b.DuckDBTableActions || !validDuckDBViews(b)) {
		return false
	}
	if b.DuckDBARTContentDigest != "" && (b.Engine != "duckdb" || !b.DuckDBARTIndexCreate || len(b.Columns) < 3 || !IsDigest(b.DuckDBARTContentDigest)) {
		return false
	}
	if b.DuckDBComments != nil && (b.Engine != "duckdb" || !b.DuckDBReconstruction && !b.DuckDBTableActions) {
		return false
	}
	if !b.Advanced.Valid(b.Engine) || !b.Target.Valid() || b.Target.Reconcile || !IsDigest(b.Fingerprint) || b.Engine != "postgresql" && b.Engine != "mysql" && b.Engine != "mariadb" && b.Engine != "sqlite" && b.Engine != "duckdb" || len(b.Columns) > MaxColumns || len(b.Keys) > 256 || len(b.Indexes) > 256 || len(b.Limitations) > 64 {
		return false
	}
	if b.Engine == "duckdb" {
		if !validDuckDBStructureBaseline(b) {
			return false
		}
	} else if b.DuckDBCatalog != "" || b.DuckDBPayloadWiden || b.DuckDBPayloadWidenTableIdentity != "" ||
		b.DuckDBColumnAppend || b.DuckDBColumnAppendTableIdentity != "" || b.DuckDBColumnRename || b.DuckDBColumnRenameTableIdentity != "" ||
		b.DuckDBTableActions || b.DuckDBReconstruction || b.DuckDBReconstructionTableIdentity != "" {
		return false
	}
	raw, e := json.Marshal(b)
	if e != nil || len(raw) > 4<<20 {
		return false
	}
	private, e := json.Marshal([]any{b.Facts, b.Attributes, b.AdvancedEvidence})
	if e != nil || len(private) > 4<<20 {
		return false
	}
	for _, c := range b.Columns {
		if c.DuckDBGeneratedExpression != nil && b.Engine != "duckdb" || c.EditableType != nil && !c.EditableType.ValidForEngine(b.Engine) {
			return false
		}
		if !Identifier(c.Name) || len(c.NativeType) > 4096 || strings.ContainsRune(c.NativeType, 0) || c.DefaultExpression != nil && len(*c.DefaultExpression) > 65536 {
			return false
		}
	}
	for _, s := range b.Limitations {
		if len(s) > 4096 {
			return false
		}
	}
	for _, x := range b.Indexes {
		if !Identifier(x.Name) || len(x.Columns) > 32 {
			return false
		}
		for _, c := range x.Columns {
			if !Identifier(c) {
				return false
			}
		}
	}
	for _, k := range b.Keys {
		if !Identifier(k.Name) || len(k.Columns) > 32 || len(k.ReferenceColumns) > 32 {
			return false
		}
		for _, c := range append(append([]string(nil), k.Columns...), k.ReferenceColumns...) {
			if !Identifier(c) {
				return false
			}
		}
	}
	return true
}

func validDuckDBStructureBaseline(b Baseline) bool {
	if b.Target.Schema != "main" || !IsDigest(b.Scope) || b.DuckDBCatalog == "" || len(b.DuckDBCatalog) > 256 ||
		!utf8.ValidString(b.DuckDBCatalog) || strings.ContainsRune(b.DuckDBCatalog, 0) ||
		b.Advanced != nil || b.DependencyProof {
		return false
	}
	if b.DuckDBTableActions {
		return validDuckDBTableActionsBaseline(b)
	}
	if b.DuckDBReconstruction {
		return validDuckDBReconstructionBaseline(b)
	}
	if b.DuckDBReconstructionTableIdentity != "" {
		return false
	}
	if b.DuckDBColumnRename {
		return validDuckDBColumnRenameBaseline(b)
	}
	if b.DuckDBColumnRenameTableIdentity != "" {
		return false
	}
	if b.DuckDBColumnAppend {
		return validDuckDBColumnAppendBaseline(b)
	}
	if b.DuckDBColumnAppendTableIdentity != "" {
		return false
	}
	if b.DuckDBPayloadWiden {
		return validDuckDBPayloadWidenBaseline(b)
	}
	if b.DuckDBPayloadWidenTableIdentity != "" {
		return false
	}
	if b.Target.Create {
		return !b.DuckDBARTIndexCreate && !b.DuckDBARTIndexDrop && b.NativeTargetID == "" && len(b.Columns)+len(b.Keys)+len(b.Indexes) == 0
	}
	if b.DuckDBARTIndexCreate || b.DuckDBARTIndexDrop {
		return b.DuckDBARTIndexCreate != b.DuckDBARTIndexDrop && validDuckDBARTIndexBaseline(b)
	}
	return validDuckDBCreateObservationShape(b)
}

func validDuckDBARTIndexBaseline(b Baseline) bool {
	if len(b.Columns) > 2 {
		return validDuckDBTypedARTIndexBaseline(b)
	}
	if !IsDigest(b.NativeTargetID) || len(b.Columns) != 2 || len(b.Keys) != 1 || len(b.Indexes) > 1 ||
		b.Columns[0].Name == b.Columns[1].Name {
		return false
	}
	key := b.Keys[0]
	if key.Kind != "primary" || key.Name != "PRIMARY" || key.Supported || len(key.Columns) != 1 ||
		key.Reference != nil || len(key.ReferenceColumns) != 0 || key.OnDelete != "" || key.OnUpdate != "" {
		return false
	}
	value := ""
	foundPrimary := false
	for _, column := range b.Columns {
		if !reflect.DeepEqual(column, ObservedColumn{Name: column.Name, NativeType: "BIGINT"}) {
			return false
		}
		if column.Name == key.Columns[0] {
			foundPrimary = true
		} else {
			value = column.Name
		}
	}
	if !foundPrimary || value == "" {
		return false
	}
	if len(b.Indexes) == 0 {
		return true
	}
	index := b.Indexes[0]
	return Identifier(index.Name) && reflect.DeepEqual(index, Index{Name: index.Name, Columns: []string{value}, Unique: index.Unique})
}

func duckDBARTIndexObserved(base, fresh Baseline, plan Plan) bool {
	if (!base.DuckDBARTIndexCreate && !base.DuckDBARTIndexDrop) || base.NativeTargetID == "" ||
		base.NativeTargetID != fresh.NativeTargetID || base.DuckDBCatalog != fresh.DuckDBCatalog ||
		base.Fingerprint == fresh.Fingerprint || !reflect.DeepEqual(base.Columns, fresh.Columns) ||
		!reflect.DeepEqual(base.Keys, fresh.Keys) || !reflect.DeepEqual(base.Limitations, fresh.Limitations) ||
		len(plan.Conditions) != 1 || plan.Conditions[0].NativeTargetID != base.NativeTargetID {
		return false
	}
	op := plan.Conditions[0].Operation
	if op.Index == nil {
		return false
	}
	if len(base.Columns) > 2 {
		expected, err := DuckDBTypedARTIndexResult(base, *op.Index)
		return err == nil && reflect.DeepEqual(expected, fresh.Indexes) &&
			(base.DuckDBARTIndexDrop && fresh.DuckDBARTIndexDrop && op.Kind == "dropIndex" ||
				base.DuckDBARTIndexCreate && fresh.DuckDBARTIndexCreate && op.Kind == "addIndex")
	}
	if base.DuckDBARTIndexDrop {
		return fresh.DuckDBARTIndexDrop && len(base.Indexes) == 1 && len(fresh.Indexes) == 0 &&
			op.Kind == "dropIndex" && reflect.DeepEqual(*op.Index, IndexEdit{Action: "drop", Name: base.Indexes[0].Name})
	}
	return fresh.DuckDBARTIndexCreate && len(base.Indexes) == 0 && len(fresh.Indexes) == 1 &&
		op.Kind == "addIndex" && reflect.DeepEqual(*op.Index, IndexEdit{Action: "add", Name: fresh.Indexes[0].Name,
		Columns: fresh.Indexes[0].Columns, Unique: fresh.Indexes[0].Unique})
}
