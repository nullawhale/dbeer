package protocol

import (
	"bytes"
	"dbeer/helper/internal/tableedit"
	"encoding/json"
)

const StructureMigrationsCapability = tableedit.MigrationCapability
const DuckDBStructureInspectionCapability = "duckdbStructureInspectionV1"
const DuckDBStructureInspectionViewsCapability = "duckdbStructureInspectionViewsV1"
const StructureMariaDBSupportingIndexMigrationCapability = "tableStructureMariaDBSupportingIndexMigrationV1"

const StructureMariaDBOrdinaryMigrationCapability = "tableStructureMariaDBOrdinaryMigrationV1"

const StructureMariaDBMigrationCreateCapability = "tableStructureMariaDBMigrationCreateV1"

func parseMigrationStructure(raw json.RawMessage, command string) (tableedit.Request, bool) {
	var r tableedit.Request
	if !JSONUnicodeValid(raw) || !structureNoNull(raw) {
		return r, false
	}
	outer, ok := changesObject(raw, "migration", "migration")
	if !ok {
		return r, false
	}
	fields, ok := changesObject(outer["migration"], "draft|apply|duckDBInspection")
	if !ok {
		return r, false
	}
	switch command {
	case "structure.migration.preview":
		if len(fields) != 1 {
			return r, false
		}
		draft, ok := changesObject(fields["draft"], "version|objects|repairs", "version", "objects", "repairs")
		if !ok {
			return r, false
		}
		var objects, repairs []json.RawMessage
		if !migrationArray(draft["objects"], &objects) || !migrationArray(draft["repairs"], &repairs) {
			return r, false
		}
		for _, raw := range objects {
			o, ok := changesObject(raw, "id|target|draft|after|duckDBAppendColumns", "id", "target", "draft", "after")
			if !ok || !migrationTargetShape(o["target"]) || !structureDraftShape(o["draft"]) {
				return r, false
			}
			if columns, present := o["duckDBAppendColumns"]; present {
				wrapped := append([]byte(`{"columns":`), columns...)
				if !structureDraftShape(append(wrapped, '}')) {
					return r, false
				}
			}
		}
		for _, raw := range repairs {
			o, ok := changesObject(raw, "id|target|key|action|replacement", "id", "target", "key", "action")
			if !ok || !migrationTargetShape(o["target"]) {
				return r, false
			}
			if v, present := o["replacement"]; present {
				wrapped := append([]byte(`{"columns":[],"keys":[`), v...)
				wrapped = append(wrapped, []byte(`]}`)...)
				if !structureDraftShape(wrapped) {
					return r, false
				}
			}
		}
	case "structure.migration.apply", "structure.migration.export":
		if len(fields) != 1 {
			return r, false
		}
		if _, ok := changesObject(fields["apply"], "planId|digest|executionId", "planId", "digest", "executionId"); !ok {
			return r, false
		}
	case "structure.migration.reconcile":
		if len(fields) > 0 {
			inspection, valid := changesObject(fields["duckDBInspection"], "planId|executionId|device|inode|tables|includeMetadata|includeViews|sequence|duckDBEnum", "planId", "executionId", "device", "inode", "tables")
			if flag, present := inspection["includeViews"]; present && string(flag) != "true" {
				return r, false
			}
			if raw, present := inspection["duckDBEnum"]; present && !duckDBEnumShape(raw) {
				return r, false
			}
			if sequence, present := inspection["sequence"]; present {
				if _, ok := changesObject(sequence, "name|column", "name", "column"); !ok {
					return r, false
				}
			}
			if flag, present := inspection["includeMetadata"]; len(fields) != 1 || !valid || present && string(flag) != "true" {
				return r, false
			}
		}
	case "structure.migration.status", "structure.migration.close":
		if len(fields) != 0 {
			return r, false
		}
	default:
		return r, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&r) != nil || !r.Valid(command) {
		return r, false
	}
	return r, true
}
func migrationTargetShape(raw json.RawMessage) bool {
	_, ok := changesObject(raw, "schema|table|create", "schema", "table", "create")
	return ok
}
func migrationArray(raw json.RawMessage, out *[]json.RawMessage) bool {
	return len(raw) > 0 && bytes.TrimSpace(raw)[0] == '[' && json.Unmarshal(raw, out) == nil
}
