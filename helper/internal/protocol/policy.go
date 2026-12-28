package protocol

import (
	"bytes"
	"dbeer/helper/internal/tableedit"
	"encoding/json"
)

func parseOperations(raw json.RawMessage) ([]OperationRequest, bool) {
	var raws []json.RawMessage
	if json.Unmarshal(raw, &raws) != nil || len(raws) == 0 || len(raws) > 1024 {
		return nil, false
	}
	operations := make([]OperationRequest, 0, len(raws))
	for _, item := range raws {
		fields, ok := changesObject(item, "type|sql|parameters|export|changes|explain|structure|tableImport|nativeCommand|queryId|tuningValidation|tuningSetting|duckdbCheckpointReview", "type")
		if !ok {
			return nil, false
		}
		var operation OperationRequest
		if !stringField(fields, "type", &operation.Type) {
			return nil, false
		}
		if _, present := fields["structure"]; present && operation.Type != "structure.apply" && operation.Type != "structure.migration.apply" && operation.Type != "structure.physical.apply" && operation.Type != "structure.validate" {
			return nil, false
		}
		if _, present := fields["explain"]; present && operation.Type != "explain.run" {
			return nil, false
		}
		if _, present := fields["tableImport"]; present && operation.Type != "import.apply" {
			return nil, false
		}
		if raw, present := fields["parameters"]; present {
			if operation.Type != "execute" {
				return nil, false
			}
			var ok bool
			operation.Parameters, ok = parseQueryParameters(raw)
			if !ok {
				return nil, false
			}
		}
		if operation.Type != "command.execute" && (fields["nativeCommand"] != nil || fields["queryId"] != nil) {
			return nil, false
		}
		if fields["tuningValidation"] != nil && operation.Type != "tuning.validate" || fields["tuningSetting"] != nil && operation.Type != "tuning.setting" {
			return nil, false
		}
		if _, present := fields["duckdbCheckpointReview"]; present && operation.Type != DuckDBCheckpointApply {
			return nil, false
		}
		switch operation.Type {
		case DuckDBCheckpointApply:
			if len(raws) != 1 || len(fields) != 2 || !stringField(fields, "duckdbCheckpointReview", &operation.DuckDBCheckpointReview) {
				return nil, false
			}
		case "tuning.validate", "tuning.setting":
			if len(fields) != 2 {
				return nil, false
			}
			key := "tuningValidation"
			if operation.Type == "tuning.setting" {
				key = "tuningSetting"
			}
			value, ok := parseTuning(fields[key], operation.Type)
			if !ok {
				return nil, false
			}
			switch v := value.(type) {
			case *TuningValidationRequest:
				operation.TuningValidation = v
			case *TuningSettingRequest:
				operation.TuningSetting = v
			}
		case "command.execute":
			if len(fields) != 3 || !stringField(fields, "queryId", &operation.QueryID) {
				return nil, false
			}
			var native NativeCommand
			if json.Unmarshal(fields["nativeCommand"], &native) != nil {
				return nil, false
			}
			operation.NativeCommand = &native
		case "import.apply":
			if len(fields) != 2 {
				return nil, false
			}
			request, ok := parseTableImport(fields["tableImport"], operation.Type)
			if !ok {
				return nil, false
			}
			operation.TableImport = request
		case "structure.apply", "structure.physical.apply", "structure.migration.apply", "structure.validate":
			if len(fields) != 2 {
				return nil, false
			}
			if _, ok := changesObject(fields["structure"], "planId|digest|executionId", "planId", "digest", "executionId"); !ok {
				return nil, false
			}
			var request tableedit.Apply
			decoder := json.NewDecoder(bytes.NewReader(fields["structure"]))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&request) != nil || !request.Valid() {
				return nil, false
			}
			operation.Structure = &request
		case "execute":
			if _, exists := fields["changes"]; exists || fields["explain"] != nil || !stringField(fields, "sql", &operation.SQL) {
				return nil, false
			}
			if raw, exists := fields["export"]; exists {
				request, ok := parseExportRequest(raw)
				if !ok {
					return nil, false
				}
				operation.Export = request
			}
		case "explain.run":
			if len(fields) != 2 {
				return nil, false
			}
			request, ok := parseExplain(fields["explain"])
			if !ok {
				return nil, false
			}
			operation.Explain = request
		case "changes.apply":
			if fields["explain"] != nil {
				return nil, false
			}
			if _, exists := fields["sql"]; exists {
				return nil, false
			}
			if _, exists := fields["export"]; exists {
				return nil, false
			}
			request, ok := parseChanges(fields["changes"])
			if !ok {
				return nil, false
			}
			operation.Changes = &request
		default:
			return nil, false
		}
		if !operation.Valid() {
			return nil, false
		}
		operations = append(operations, operation)
	}
	return operations, true
}

// Session policy is immutable: changes require closing and reopening the session.
type ExecutionPolicy struct {
	Environment string `json:"environment"`
	ReadOnly    bool   `json:"readOnly"`
}

func (policy ExecutionPolicy) Valid() bool {
	switch policy.Environment {
	case "unspecified", "development", "staging", "production":
		return true
	}
	return false
}

type OperationRequest struct {
	DuckDBCheckpointReview string                   `json:"duckdbCheckpointReview,omitempty"`
	TuningValidation       *TuningValidationRequest `json:"tuningValidation,omitempty"`
	TuningSetting          *TuningSettingRequest    `json:"tuningSetting,omitempty"`
	NativeCommand          *NativeCommand           `json:"nativeCommand,omitempty"`
	QueryID                string                   `json:"queryId,omitempty"`
	TableImport            *TableImportRequest      `json:"tableImport,omitempty"`
	Type                   string                   `json:"type"`
	Parameters             []QueryParameter         `json:"parameters,omitempty"`
	SQL                    string                   `json:"sql,omitempty"`
	Export                 *ExportRequest           `json:"export,omitempty"`
	Changes                *ChangesRequest          `json:"changes,omitempty"`
	Explain                *ExplainRequest          `json:"explain,omitempty"`
	Structure              *tableedit.Apply         `json:"structure,omitempty"`
}

func (operation OperationRequest) Valid() bool {
	if operation.Type == DuckDBCheckpointApply || operation.DuckDBCheckpointReview != "" {
		return operation.Type == DuckDBCheckpointApply && transferDigest(operation.DuckDBCheckpointReview) && operation.SQL == "" && operation.Parameters == nil &&
			operation.Changes == nil && operation.Structure == nil && operation.TableImport == nil && operation.Export == nil && operation.Explain == nil &&
			operation.NativeCommand == nil && operation.QueryID == "" && operation.TuningSetting == nil && operation.TuningValidation == nil
	}
	if operation.Type == "tuning.validate" || operation.Type == "tuning.setting" {
		return operation.NativeCommand == nil && operation.QueryID == "" && operation.TableImport == nil && operation.Parameters == nil && operation.Explain == nil && operation.Structure == nil && operation.SQL == "" && operation.Export == nil && operation.Changes == nil && (operation.Type == "tuning.validate" && operation.TuningValidation != nil && operation.TuningValidation.Valid() && operation.TuningSetting == nil || operation.Type == "tuning.setting" && operation.TuningSetting != nil && operation.TuningSetting.Valid() && operation.TuningValidation == nil)
	}
	if operation.TuningValidation != nil || operation.TuningSetting != nil {
		return false
	}
	if operation.Type == "command.execute" {
		return operation.NativeCommand != nil && operation.NativeCommand.Valid() && ValidID(operation.QueryID) && operation.SQL == "" && operation.Parameters == nil && operation.TableImport == nil && operation.Explain == nil && operation.Structure == nil && operation.Export == nil && operation.Changes == nil
	}
	if operation.NativeCommand != nil || operation.QueryID != "" {
		return false
	}
	if operation.Type == "import.apply" {
		return operation.TableImport != nil && operation.TableImport.Valid(operation.Type) && operation.Parameters == nil && operation.Explain == nil && operation.Structure == nil && operation.SQL == "" && operation.Export == nil && operation.Changes == nil
	}
	if operation.TableImport != nil {
		return false
	}
	if operation.Type != "execute" && operation.Parameters != nil || !QueryParametersValid(operation.Parameters) {
		return false
	}
	switch operation.Type {
	case "explain.run":
		return operation.Explain != nil && operation.Explain.Valid() && operation.Structure == nil && operation.SQL == "" && operation.Export == nil && operation.Changes == nil
	case "structure.apply", "structure.physical.apply", "structure.migration.apply", "structure.validate":
		return operation.Structure != nil && operation.Structure.Valid() && operation.Explain == nil && operation.SQL == "" && operation.Export == nil && operation.Changes == nil
	case "execute":
		return operation.Explain == nil && operation.Structure == nil && operation.SQL != "" && operation.Changes == nil && (operation.Export == nil || operation.Export.Valid())
	case "changes.apply":
		return operation.Explain == nil && operation.Structure == nil && operation.SQL == "" && operation.Export == nil && operation.Changes != nil && operation.Changes.Valid()
	}
	return false
}

type StatementAssessment struct {
	Start  int    `json:"start"`
	End    int    `json:"end"`
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

type AssessedOperation struct {
	TuningSetting *TuningSettingPreview `json:"tuningSetting,omitempty"`
	Explain       *ExplainPreview       `json:"explain,omitempty"`
	Kind          string                `json:"kind"`
	Statements    []StatementAssessment `json:"statements"`
}

type OperationAssessment struct {
	SQLiteFiles   []string            `json:"sqliteFiles,omitempty"`
	Decision      string              `json:"decision"`
	Policy        ExecutionPolicy     `json:"policy"`
	Operations    []AssessedOperation `json:"operations"`
	Authorization string              `json:"authorization,omitempty"`
}
