package protocol

import (
	"bytes"
	"dbeer/helper/internal/tableedit"
	"encoding/json"
	"strings"
)

const DuckDBReconstructionViewsCapability = "duckdbReconstructionViewsV1"
const DuckDBReconstructionChecksCapability = "duckdbReconstructionChecksV1"

const StructureAdvancedKindsCapability = tableedit.AdvancedKindsCapability

const StructureAuthoringCapability = tableedit.AuthoringCapability
const StructureIndexAuthoringCapability = tableedit.IndexAuthoringCapability
const StructureDestructiveCapability = tableedit.DestructiveCapability
const StructureReconstructionCapability = tableedit.ReconstructionCapability
const StructureMariaDBCollationCapability = "tableStructureMariaDBCollationV1"
const StructureMariaDBStoredAppendCapability = "tableStructureMariaDBStoredAppendV1"
const StructureMariaDBTimestampHistoryAppendCapability = "tableStructureMariaDBTimestampHistoryAppendV1"
const StructureMariaDBTimestampHistoryCapability = "tableStructureMariaDBTimestampHistoryCreateV1"
const StructureMariaDBVirtualExpressionCapability = "tableStructureMariaDBVirtualExpressionV1"
const StructureMariaDBGeneratedColumnsCapability = "tableStructureMariaDBGeneratedColumnsV1"
const StructureMariaDBAutoIncrementCreateCapability = "tableStructureMariaDBAutoIncrementCreateV1"
const StructureMariaDBAutoIncrementEnableCapability = "tableStructureMariaDBAutoIncrementEnableV1"
const StructureMariaDBAutoIncrementRemovalCapability = "tableStructureMariaDBAutoIncrementRemovalV1"
const StructureMariaDBRequiredBackfillCapability = "tableStructureMariaDBRequiredBackfillV1"
const StructureMariaDBNumericReorderCapability = "tableStructureMariaDBNumericReorderV1"
const StructureMariaDBMixedRebuildCapability = "tableStructureMariaDBMixedRebuildV1"
const StructureMariaDBMixedReorderCapability = "tableStructureMariaDBMixedReorderV1"

const StructureMariaDBNumericRebuildCapability = "tableStructureMariaDBNumericRebuildV1"
const StructureMariaDBDropColumnCapability = "tableStructureMariaDBDropColumnV1"
const StructureMariaDBDropTableCapability = "tableStructureMariaDBDropTableV1"
const StructureMariaDBSignednessCapability = "tableStructureMariaDBSignednessV1"
const StructureMariaDBExplicitCreateEngineCapability = "tableStructureMariaDBExplicitCreateEngineV1"
const StructureMariaDBRangeAppendCapability = "tableStructureMariaDBRangeAppendV1"
const StructureMariaDBIntegerNarrowingCapability = "tableStructureMariaDBIntegerNarrowingV1"
const StructureMariaDBDecimalNarrowingCapability = "tableStructureMariaDBDecimalNarrowingV1"
const StructureMariaDBVarcharNarrowingCapability = "tableStructureMariaDBVarcharNarrowingV1"
const StructureMariaDBVarcharWidenCapability = "tableStructureMariaDBVarcharWidenV1"

const StructureMariaDBCharsetCapability = "tableStructureMariaDBCharsetConversionV1"
const StructureMariaDBNativeStorageAppendCapability = "tableStructureMariaDBNativeStorageAppendV1"

func parseStructure(raw json.RawMessage, command string) (tableedit.Request, bool) {
	var r tableedit.Request
	if strings.HasPrefix(command, "structure.physical.") {
		return parsePhysicalStructure(raw, command)
	}
	if strings.HasPrefix(command, "structure.migration.") {
		return parseMigrationStructure(raw, command)
	}
	if !JSONUnicodeValid(raw) || !structureNoNull(raw) {
		return r, false
	}
	fields, ok := changesObject(raw, "target|baselineId|draft|duckDBReconstructionChecks|apply|validation|observeDuckDBViews|observeDuckDBARTContent|observeMariaDBSignedness|observeMariaDBVirtualExpression|observeMariaDBAutoIncrementRemoval|observeMariaDBAutoIncrementEnable|observeMariaDBCollation|observeMariaDBNumericRebuild|observeMariaDBMixedRebuild|mariaDBCreateEngine|observeMariaDBNativeStorageAppend|observeMariaDBIntegerNarrowing|observeMariaDBCharset|observeMariaDBVarcharWiden|observeMariaDBVarcharNarrowing|observeMariaDBDecimalNarrowing|reconcileMariaDBTimestampHistory|observeMariaDBTimestampHistoryAppend")
	if !ok {
		return r, false
	}
	for _, key := range []string{"observeMariaDBSignedness", "observeMariaDBVirtualExpression", "observeMariaDBAutoIncrementRemoval"} {
		if marker, present := fields[key]; present {
			if string(marker) != "true" {
				return r, false
			}
			delete(fields, key)
		}
	}
	for _, name := range []string{"observeDuckDBViews", "observeDuckDBARTContent", "observeMariaDBVirtualExpression", "observeMariaDBCollation", "observeMariaDBNativeStorageAppend", "observeMariaDBNumericRebuild", "observeMariaDBMixedRebuild", "observeMariaDBIntegerNarrowing", "observeMariaDBCharset", "observeMariaDBVarcharWiden", "observeMariaDBVarcharNarrowing", "observeMariaDBDecimalNarrowing", "observeMariaDBAutoIncrementEnable", "observeMariaDBTimestampHistoryAppend"} {
		if marker, present := fields[name]; present {
			if string(marker) != "true" || command != "structure.load" {
				return r, false
			}
			delete(fields, name)
		}
	}
	if marker, present := fields["reconcileMariaDBTimestampHistory"]; present {
		if string(marker) != "true" || command != "structure.load" {
			return r, false
		}
		delete(fields, "reconcileMariaDBTimestampHistory")
	}
	switch command {
	case "structure.load":
		count := 1
		if raw, present := fields["mariaDBCreateEngine"]; present {
			var engine string
			if json.Unmarshal(raw, &engine) != nil || !tableedit.MariaDBExplicitCreateEngine(engine) {
				return r, false
			}
			count++
		}
		if _, ok := changesObject(fields["target"], "schema|table|create|reconcile", "schema", "table", "create"); !ok || len(fields) != count {
			return r, false
		}
	case "structure.preview":
		expected := 2
		if checks, exists := fields["duckDBReconstructionChecks"]; exists {
			if string(checks) != "true" {
				return r, false
			}
			expected++
		}
		if len(fields) != expected || !structureDraftShape(fields["draft"]) {
			return r, false
		}
	case "structure.apply", "structure.validate":
		field := "apply"
		if command == "structure.validate" {
			field = "validation"
		}
		if _, ok := changesObject(fields[field], "planId|digest|executionId", "planId", "digest", "executionId"); !ok || len(fields) != 1 {
			return r, false
		}
	case "structure.status", "structure.close":
		if len(fields) != 0 {
			return r, false
		}
	default:
		return r, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&r) != nil || !r.Valid(command) {
		return r, false
	}
	return r, true
}

func structureTypeShape(raw json.RawMessage) bool {
	f, ok := changesObject(raw, "kind|length|precision|scale|reference", "kind")
	if !ok {
		return false
	}
	if v, present := f["reference"]; present {
		_, ok = changesObject(v, "schema|name", "schema", "name")
	}
	return ok
}
func structureAuthoredShape(fields map[string]json.RawMessage) bool {
	for _, key := range []string{"default", "type", "generated", "identity"} {
		v, present := fields[key]
		if !present {
			continue
		}
		if key == "type" {
			if !structureTypeShape(v) {
				return false
			}
			continue
		}
		allowed, required := "kind|value", "kind"
		if key == "generated" {
			allowed, required = "storage|expression", "storage"
		}
		if key == "identity" {
			allowed = "kind|start|increment|minimum|maximum|cache|cycle"
		}
		if _, ok := changesObject(v, allowed, required); !ok {
			return false
		}
	}
	return true
}
func duckDBEnumShape(raw json.RawMessage) bool {
	f, ok := changesObject(raw, "name|column|labels", "name", "column", "labels")
	var labels []*string
	if !ok || json.Unmarshal(f["labels"], &labels) != nil || len(labels) < 1 || len(labels) > 32 {
		return false
	}
	for _, label := range labels {
		if label == nil {
			return false
		}
	}
	return true
}

func structureDraftShape(raw json.RawMessage) bool {
	f, ok := changesObject(raw, "columns|changes|indexes|keys|allowDestructive|renameTable|authoringVersion|dropTable|backfills|columnOrder|reconstruct|mariaDBCreateEngine|mariaDBTimestampHistory|mariaDBStoredAppend|mariaDBVarcharWiden|mariaDBVarcharNarrowing|mariaDBDecimalNarrowing|mariaDBMixedRebuild|mariaDBTimestampHistoryAppend|duckDBSequence|duckDBEnum", "columns")
	if !ok {
		return false
	}
	value := 0
	if version, present := f["authoringVersion"]; present {
		if json.Unmarshal(version, &value) != nil || value != 2 && value != 3 && value != 4 && value != 5 {
			return false
		}
	}
	if raw, present := f["duckDBEnum"]; present && (value != 2 || f["duckDBSequence"] != nil || !duckDBEnumShape(raw)) {
		return false
	}
	if raw, present := f["duckDBSequence"]; present {
		if _, valid := changesObject(raw, "name|column", "name", "column"); value != 2 || !valid {
			return false
		}
	}
	if raw, present := f["mariaDBCreateEngine"]; present {
		var engine string
		if value != 2 || json.Unmarshal(raw, &engine) != nil || !tableedit.MariaDBExplicitCreateEngine(engine) {
			return false
		}
	}
	if raw, present := f["mariaDBMixedRebuild"]; present {
		if value != 5 || !bytes.Equal(bytes.TrimSpace(raw), []byte("true")) {
			return false
		}
	}
	for _, name := range []string{"mariaDBVarcharNarrowing", "mariaDBDecimalNarrowing"} {
		if raw, present := f[name]; present && (value != 4 || !bytes.Equal(bytes.TrimSpace(raw), []byte("true"))) {
			return false
		}
	}
	if raw, present := f["mariaDBTimestampHistoryAppend"]; present {
		if value != 2 || !bytes.Equal(bytes.TrimSpace(raw), []byte("true")) {
			return false
		}
	}
	if raw, present := f["mariaDBVarcharWiden"]; present {
		if value != 2 || !bytes.Equal(bytes.TrimSpace(raw), []byte("true")) {
			return false
		}
	}
	if raw, present := f["mariaDBStoredAppend"]; present {
		if value != 2 || !bytes.Equal(bytes.TrimSpace(raw), []byte("true")) {
			return false
		}
	}
	if raw, present := f["mariaDBTimestampHistory"]; present {
		if value != 3 || !bytes.Equal(bytes.TrimSpace(raw), []byte("true")) {
			return false
		}
	}
	if _, present := f["dropTable"]; present && value < 4 {
		return false
	}
	for _, key := range []string{"backfills", "columnOrder", "reconstruct"} {
		if _, present := f[key]; present && value != 5 {
			return false
		}
	}
	if raw, present := f["backfills"]; present {
		var items []json.RawMessage
		if len(raw) == 0 || bytes.TrimSpace(raw)[0] != '[' || json.Unmarshal(raw, &items) != nil {
			return false
		}
		for _, item := range items {
			if _, ok := changesObject(item, "column|expression", "column", "expression"); !ok {
				return false
			}
		}
	}
	for _, key := range []string{"columns", "changes", "indexes", "keys"} {
		raw, present := f[key]
		if !present {
			continue
		}
		var items []json.RawMessage
		if len(raw) == 0 || bytes.TrimSpace(raw)[0] != '[' || json.Unmarshal(raw, &items) != nil {
			return false
		}
		for _, item := range items {
			allowed := "name|type|nullable|default|generated|identity"
			required := []string{"name", "type", "nullable", "default"}
			switch key {
			case "changes":
				allowed = "name|renameTo|nullable|default|type|generated|identity|drop|usingExpression|unsigned|charset|collation"
				required = []string{"name"}
			case "indexes":
				allowed = "action|name|columns|unique|definition"
				required = []string{"action", "name"}
			case "keys":
				allowed = "action|name|kind|columns|reference|referenceColumns|onUpdate|onDelete"
				required = []string{"action", "name", "kind"}
			}
			fields, ok := changesObject(item, allowed, required...)
			if !ok {
				return false
			}
			if key == "changes" && value < 4 {
				for _, field := range []string{"drop", "usingExpression", "unsigned", "charset", "collation"} {
					if _, present := fields[field]; present {
						return false
					}
				}
			}
			if key == "columns" || key == "changes" {
				if v, present := fields["collation"]; present {
					if _, ok := changesObject(v, "schema|name", "schema", "name"); !ok {
						return false
					}
				}
				if !structureAuthoredShape(fields) {
					return false
				}
			}
			if key == "indexes" {
				if v, present := fields["definition"]; present && !structureIndexDefinitionShape(v) {
					return false
				}
			}
			if key == "keys" {
				if v, present := fields["reference"]; present {
					if _, ok := changesObject(v, "schema|table|create", "schema", "table", "create"); !ok {
						return false
					}
				}
			}
		}
	}
	return true
}

func structureNoNull(raw json.RawMessage) bool {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	var valid func(any) bool
	valid = func(v any) bool {
		switch x := v.(type) {
		case nil:
			return false
		case map[string]any:
			for _, v := range x {
				if !valid(v) {
					return false
				}
			}
		case []any:
			for _, v := range x {
				if !valid(v) {
					return false
				}
			}
		}
		return true
	}
	return valid(value)
}

func structureIndexDefinitionShape(raw json.RawMessage) bool {
	f, ok := changesObject(raw, "method|terms|includes|predicate|nullsDistinct|visible|options", "method", "terms")
	if !ok || !structureIndexOptionsShape(f["options"]) {
		return false
	}
	var terms []json.RawMessage
	if len(f["terms"]) == 0 || bytes.TrimSpace(f["terms"])[0] != '[' || json.Unmarshal(f["terms"], &terms) != nil {
		return false
	}
	for _, term := range terms {
		t, ok := changesObject(term, "column|expression|descending|nullsFirst|prefixLength|collation|opclass|options")
		if !ok || !structureIndexOptionsShape(t["options"]) {
			return false
		}
		for _, key := range []string{"collation", "opclass"} {
			if v, present := t[key]; present {
				if _, ok := changesObject(v, "schema|name", "schema", "name"); !ok {
					return false
				}
			}
		}
	}
	return true
}
func structureIndexOptionsShape(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	var options []json.RawMessage
	if bytes.TrimSpace(raw)[0] != '[' || json.Unmarshal(raw, &options) != nil {
		return false
	}
	for _, option := range options {
		if _, ok := changesObject(option, "name|value", "name", "value"); !ok {
			return false
		}
	}
	return true
}
