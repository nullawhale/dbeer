package session

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/queryparams"
	"dbeer/helper/internal/safety"
)

type operationGrant struct {
	token       string
	operations  []protocol.OperationRequest
	next        int
	preparedSQL []string
}

func (owner *owner) invalidateGrant() {
	owner.authMu.Lock()
	owner.grant = nil
	owner.approvedExplainSQL = ""
	owner.authMu.Unlock()
}

func assessOperation(engine string, operation protocol.OperationRequest) protocol.AssessedOperation {
	result := protocol.AssessedOperation{Kind: "read", Statements: []protocol.StatementAssessment{}}
	if operation.Type == "tuning.setting" {
		result.Kind = "write"
		result.TuningSetting = adapter.PostgresTuningSettingPreview(*operation.TuningSetting)
		return result
	}
	if operation.Type == "tuning.validate" {
		if operation.TuningValidation != nil && operation.TuningValidation.MariaDBOptimizer != nil {
			result.Kind = "write"
		}
		return result
	}
	if operation.Type == "structure.validate" {
		return result
	}
	if operation.Type == protocol.DuckDBCheckpointApply || operation.Type == "structure.apply" || operation.Type == "structure.physical.apply" || operation.Type == "structure.migration.apply" || operation.Type == "import.apply" {
		result.Kind = "write"
		return result
	}
	if operation.Type == "changes.apply" {
		result.Kind = "write"
		for _, change := range operation.Changes.Changes {
			if change.Kind == "delete" {
				result.Kind = "destructive"
			}
		}
		return result
	}
	sql := operation.SQL
	if operation.Type == "execute" && len(operation.Parameters) > 0 {
		bound, err := queryparams.Bind(engine, sql, operation.Parameters)
		if err != nil {
			result.Kind = "unknown"
			return result
		}
		sql = bound.AssessmentSQL
	}
	if operation.Type == "explain.run" && operation.Explain != nil {
		bound, err := queryparams.Bind(engine, operation.Explain.SQL, operation.Explain.Parameters)
		if err != nil {
			result.Kind = "unknown"
			return result
		}
		sql = bound.AssessmentSQL
		if operation.Explain.DuckDBWorkingCopy {
			statement, _, ok := safety.DuckDBWorkingCopyDML(sql)
			if engine != "duckdb" || !ok || operation.Explain.Parameters != nil && len(bound.Parameters) == 0 {
				result.Kind = "unknown"
				return result
			}
			result.Statements = append(result.Statements, protocol.StatementAssessment{
				Start: statement.Start, End: statement.End, Kind: string(statement.Kind), Reason: statement.Reason,
			})
			return result
		}
	}
	statements := safety.Classify(engine, sql)
	if operation.Type == "explain.run" && operation.Explain != nil && operation.Explain.Mode == "plan" {
		statements = safety.ClassifyEstimatedExplain(engine, sql)
	}
	if len(statements) == 0 {
		result.Kind = "unknown"
	}
	for _, statement := range statements {
		kind := string(statement.Kind)
		result.Statements = append(result.Statements, protocol.StatementAssessment{Start: statement.Start, End: statement.End, Kind: kind, Reason: statement.Reason})
		if kind == "unknown" || result.Kind != "unknown" && (kind == "destructive" || kind == "write" && result.Kind == "read") {
			result.Kind = kind
		}
	}
	return result
}

func policyDecision(policy protocol.ExecutionPolicy, operation protocol.AssessedOperation) string {
	if policy.ReadOnly && operation.Kind != "read" {
		return "deny"
	}
	if operation.Kind == "destructive" || operation.Kind == "unknown" || policy.Environment == "production" && operation.Kind == "write" {
		return "confirm"
	}
	return "allow"
}

func (owner *owner) assess(command protocol.Command, engine string, policy protocol.ExecutionPolicy, sessions ...adapter.Session) protocol.Response {
	owner.authMu.Lock()
	defer owner.authMu.Unlock()
	owner.grant = nil
	owner.approvedExplainSQL = ""
	if owner.monitorOnly {
		return protocol.ErrorResponse(command, "policy", "This session is reserved for readonly monitoring.")
	}
	if engine == "duckdb" {
		if len(command.Operations) != 1 {
			return protocol.ErrorResponse(command, "capability", "DuckDB can assess one read query, Explain request or reviewed grid update.")
		}
		operation := command.Operations[0]
		if operation.Export != nil && (operation.Type != "execute" || operation.Parameters != nil ||
			len(sessions) == 0 || !policy.ReadOnly || !duckDBExportSupported(sessions[0], *operation.Export)) {
			return protocol.ErrorResponse(command, "capability", "DuckDB Run to File requires its ordinary read-only owner and a new destination.")
		}
		if hasDuckDBParameterIntent(command) && (len(sessions) == 0 || !policy.ReadOnly || !duckDBParameterOwnerSupports(sessions[0], command)) {
			return rejectedCommand(command, "capability", "Typed DuckDB values require their original ordinary read-only owner.")
		}
		switch operation.Type {
		case "execute":
		case "explain.run":
			if len(sessions) == 0 || !policy.ReadOnly {
				return protocol.ErrorResponse(command, "capability", "DuckDB Explain requires its original idle read-only owner.")
			}
			if _, ok := duckDBExplainSupport(sessions[0]); !ok {
				return protocol.ErrorResponse(command, "capability", "DuckDB Explain is unavailable for this owner.")
			}
		case "tuning.validate":
			if !policy.ReadOnly || len(sessions) == 0 || operation.TuningValidation == nil || operation.TuningValidation.DuckDBTrial == nil {
				return protocol.ErrorResponse(command, "capability", "DuckDB tuning trials require the original read-only Estimate owner.")
			}
		case "structure.migration.apply":
			if policy.ReadOnly || !owner.structureOnly || len(sessions) == 0 ||
				duckDBStructureCapability(sessions[0]) != protocol.DuckDBAtomicCreateMigrationCapability {
				return protocol.ErrorResponse(command, "capability", "DuckDB atomic CREATE migration requires its dedicated managed owner.")
			}
		case "structure.apply":
			if policy.ReadOnly || !owner.structureOnly || len(sessions) == 0 {
				return protocol.ErrorResponse(command, "capability", "DuckDB reviewed structure requires its dedicated managed owner.")
			}
			if duckDBStructureCapability(sessions[0]) == "" {
				return protocol.ErrorResponse(command, "capability", "The dedicated native DuckDB structure operation is unavailable.")
			}
		case protocol.DuckDBCheckpointApply:
			if policy.ReadOnly || !matchesDuckDBCheckpoint(engine, operation.DuckDBCheckpointReview, sessions) {
				return protocol.ErrorResponse(command, "conflict", "Preview this checkpoint again on the original managed DuckDB owner.")
			}
		case "changes.apply":
			if policy.ReadOnly || len(sessions) == 0 {
				return protocol.ErrorResponse(command, "capability", "DuckDB reviewed updates require a managed owner.")
			}
			changes, ok := sessions[0].(adapter.DuckDBReviewedChangesSession)
			if !ok || !changes.SupportsReviewedChanges() {
				return protocol.ErrorResponse(command, "capability", "Native DuckDB reviewed updates are unavailable.")
			}
		default:
			return protocol.ErrorResponse(command, "capability", "DuckDB can assess one read query, Explain request or reviewed grid update.")
		}
	}
	preparedSQL := []string{}
	assessment := &protocol.OperationAssessment{Decision: "allow", Policy: policy, Operations: []protocol.AssessedOperation{}}
	if len(sessions) > 0 {
		if files, ok := sessions[0].(interface{ SQLiteFiles() []string }); ok {
			assessment.SQLiteFiles = files.SQLiteFiles()
		}
	}
	for _, operation := range command.Operations {
		if operation.Type == protocol.DuckDBCheckpointApply && engine != "duckdb" {
			return protocol.ErrorResponse(command, "capability", "This checkpoint requires an ordinary managed DuckDB owner.")
		}
		if engine != "duckdb" && operation.Export != nil && operation.Export.Format == "parquet" {
			return protocol.ErrorResponse(command, "capability", "This Parquet export requires an ordinary read-only DuckDB owner.")
		}
		if operation.Type == "command.execute" {
			if len(sessions) == 0 {
				return rejectedCommand(command, "capability", "Native commands are unavailable for this adapter.")
			}
			if _, ok := sessions[0].(adapter.NativeCommandSession); !ok {
				return rejectedCommand(command, "capability", "Native commands are unavailable for this adapter.")
			}
		}
		if operation.Type == "execute" {
			if _, err := queryparams.Bind(engine, operation.SQL, operation.Parameters); err != nil {
				return protocol.ErrorResponse(command, "validation", err.Error())
			}
		}
		if operation.Explain != nil && operation.Explain.DuckDBWorkingCopy && engine != "duckdb" {
			return rejectedCommand(command, "capability", "Working-copy Explain requires an ordinary read-only DuckDB owner.")
		}
		if !operation.Valid() {
			return protocol.ErrorResponse(command, "protocol", "Invalid operation assessment.")
		}
		if owner.importOnly && operation.Type != "import.apply" || !owner.importOnly && operation.Type == "import.apply" {
			return protocol.ErrorResponse(command, "policy", "Open a dedicated import session to review table imports.")
		}
		if owner.structureOnly && operation.Type != "structure.apply" && operation.Type != "structure.physical.apply" && operation.Type != "structure.migration.apply" && operation.Type != "structure.validate" {
			return protocol.ErrorResponse(command, "policy", "This session is reserved for the table structure editor.")
		}
		if operation.Type == "structure.physical.apply" {
			if !owner.structureOnly {
				return protocol.ErrorResponse(command, "policy", "Open a dedicated structure session before reviewing physical DDL.")
			}
			if _, err := owner.physicalDDL.Resolve(*operation.Structure); err != nil {
				return protocol.ErrorResponse(command, "conflict", err.Error())
			}
		} else if operation.Type == "structure.migration.apply" {
			if !owner.structureOnly {
				return protocol.ErrorResponse(command, "policy", "Open a dedicated structure session before reviewing a migration.")
			}
			if _, err := owner.migration.Resolve(*operation.Structure); err != nil {
				return protocol.ErrorResponse(command, "conflict", err.Error())
			}
		} else if operation.Type == "structure.apply" || operation.Type == "structure.validate" {
			if !owner.structureOnly {
				return protocol.ErrorResponse(command, "policy", "Open a dedicated structure session before reviewing DDL.")
			}
			if plan, err := owner.structure.Resolve(*operation.Structure); err != nil {
				return protocol.ErrorResponse(command, "conflict", err.Error())
			} else if engine == "duckdb" && operation.Type == "structure.validate" && len(plan.ValidationChecks) == 0 {
				return rejectedCommand(command, "validation", "Review a DuckDB reconstruction with data checks before requesting validation.")
			}
		}
		if operation.Type == "tuning.validate" || operation.Type == "tuning.setting" {
			if len(sessions) == 0 || !owner.tuningOperationValid(operation, sessions[0]) {
				return rejectedCommand(command, "validation", "Tuning requires the supported current owner, exact context and a supported readonly query or transaction-local setting.")
			}
		}
		item := owner.assessRetainedOperation(engine, operation, policy, sessions...)
		if operation.Type == "explain.run" {
			if len(sessions) == 0 {
				return protocol.ErrorResponse(command, "capability", "Visual Explain is unavailable.")
			}
			explain, ok := sessions[0].(adapter.ExplainSession)
			if !ok {
				return protocol.ErrorResponse(command, "capability", "Visual Explain is unavailable.")
			}
			if binding := operation.Explain.Context; binding != nil && (binding.SessionID != owner.id || binding.TransactionStatus != sessions[0].TransactionStatus() || !diagnosticContextEngine(engine, binding.TransactionStatus, sessions[0])) {
				return protocol.ErrorResponse(command, "conflict", "The Explain session context changed. Review it again.")
			}
			prepared, err := explain.PrepareExplain(*operation.Explain)
			if err != nil {
				return protocol.ErrorResponse(command, "validation", err.Error())
			}
			item.Explain = &prepared.Preview
		}
		sql := ""
		if item.Explain != nil {
			sql = item.Explain.SQL
		}
		preparedSQL = append(preparedSQL, sql)
		assessment.Operations = append(assessment.Operations, item)
		decision := policyDecision(policy, item)
		if engine == "duckdb" && operation.Type == "execute" &&
			(item.Kind != "read" || (operation.Parameters != nil || operation.Export != nil) && len(item.Statements) != 1) {
			decision = "deny"
		}
		if (operation.Type == protocol.DuckDBCheckpointApply || operation.Type == "tuning.validate" || operation.Type == "tuning.setting" || operation.Type == "explain.run" && (operation.Explain.Mode == "analyze" || item.Kind != "read") || operation.Type == "structure.validate") && decision == "allow" {
			decision = "confirm"
		}
		if decision == "deny" || decision == "confirm" && assessment.Decision == "allow" {
			assessment.Decision = decision
		}
	}
	if len(assessment.Operations) == 0 || len(assessment.Operations) > 1024 {
		return protocol.ErrorResponse(command, "protocol", "Invalid operation assessment.")
	}
	if assessment.Decision != "deny" {
		var random [32]byte
		if _, err := rand.Read(random[:]); err != nil {
			return protocol.ErrorResponse(command, "policy", "Cannot prepare execution authorization.")
		}
		assessment.Authorization = hex.EncodeToString(random[:])
		encoded, _ := json.Marshal(command.Operations)
		var retained []protocol.OperationRequest
		_ = json.Unmarshal(encoded, &retained)
		owner.grant = &operationGrant{token: assessment.Authorization, operations: retained, preparedSQL: preparedSQL}
	}
	return protocol.Response{Type: "operation.assessment", RequestID: command.RequestID, SessionID: owner.id, QueryID: command.QueryID, Assessment: assessment}
}

func (owner *owner) authorize(command protocol.Command, engine string, policy protocol.ExecutionPolicy, sessions ...adapter.Session) bool {
	if owner.monitorOnly {
		return command.Type == "monitor.snapshot" || command.Type == "monitor.schema"
	}
	if command.Type != protocol.DuckDBCheckpointApply && command.Type != "tuning.validate" && command.Type != "tuning.setting" && command.Type != "execute" && command.Type != "command.execute" && command.Type != "explain.run" && command.Type != "changes.apply" && command.Type != "structure.apply" && command.Type != "structure.physical.apply" && command.Type != "structure.migration.apply" && command.Type != "structure.validate" && command.Type != "import.apply" {
		return true
	}
	if owner.structureOnly && command.Type != "structure.apply" && command.Type != "structure.physical.apply" && command.Type != "structure.migration.apply" && command.Type != "structure.validate" || command.Type != "structure.apply" && command.Type != "structure.physical.apply" && command.Type != "structure.migration.apply" && command.Type != "structure.validate" && command.Structure != nil {
		owner.invalidateGrant()
		return false
	}
	if owner.importOnly && command.Type != "import.apply" || !owner.importOnly && command.Type == "import.apply" {
		owner.invalidateGrant()
		return false
	}
	if command.Type == "explain.run" && command.Explain != nil && command.Explain.Context != nil {
		binding := command.Explain.Context
		if len(sessions) == 0 || binding.SessionID != owner.id || binding.TransactionStatus != sessions[0].TransactionStatus() || !diagnosticContextEngine(engine, binding.TransactionStatus, sessions[0]) {
			owner.invalidateGrant()
			return false
		}
	}
	operation := protocol.OperationRequest{TuningValidation: command.TuningValidation, TuningSetting: command.TuningSetting, NativeCommand: command.NativeCommand, TableImport: command.TableImport, Type: command.Type, SQL: command.SQL, Parameters: command.Parameters, Export: command.Export, Changes: command.Changes, Explain: command.Explain}
	if command.Type == protocol.DuckDBCheckpointApply {
		if !command.ValidDuckDBCheckpoint() || command.SessionID != owner.id || !matchesDuckDBCheckpoint(engine, command.DuckDBCheckpointReview, sessions) {
			owner.invalidateGrant()
			return false
		}
		operation.DuckDBCheckpointReview = command.DuckDBCheckpointReview
	}
	if command.Type == "command.execute" {
		if command.SessionID != owner.id {
			owner.invalidateGrant()
			return false
		}
		operation.QueryID = command.QueryID
	}
	if command.Type == "structure.physical.apply" {
		if !owner.structureOnly || command.Structure == nil || !command.Structure.Valid(command.Type) {
			owner.invalidateGrant()
			return false
		}
		operation.Structure = command.Structure.Physical.Apply
		if _, err := owner.physicalDDL.Resolve(*operation.Structure); err != nil {
			owner.invalidateGrant()
			return false
		}
	} else if command.Type == "structure.migration.apply" {
		if !owner.structureOnly || command.Structure == nil || !command.Structure.Valid(command.Type) {
			owner.invalidateGrant()
			return false
		}
		operation.Structure = command.Structure.Migration.Apply
		if _, err := owner.migration.Resolve(*operation.Structure); err != nil {
			owner.invalidateGrant()
			return false
		}
	} else if command.Type == "structure.apply" || command.Type == "structure.validate" {
		if !owner.structureOnly || command.Structure == nil || !command.Structure.Valid(command.Type) {
			owner.invalidateGrant()
			return false
		}
		operation.Structure = command.Structure.Apply
		if command.Type == "structure.validate" {
			operation.Structure = command.Structure.Validation
		}
		if _, err := owner.structure.Resolve(*operation.Structure); err != nil {
			owner.invalidateGrant()
			return false
		}
	}
	if operation.Type == "execute" {
		if _, err := queryparams.Bind(engine, operation.SQL, operation.Parameters); err != nil {
			owner.invalidateGrant()
			return false
		}
	}
	if (operation.Type == "tuning.validate" || operation.Type == "tuning.setting") && (len(sessions) == 0 || !owner.tuningOperationValid(operation, sessions[0])) {
		owner.invalidateGrant()
		return false
	}
	if !operation.Valid() || operation.Explain != nil && operation.Explain.DuckDBWorkingCopy && (engine != "duckdb" || !policy.ReadOnly) {
		owner.invalidateGrant()
		return false
	}
	owner.authMu.Lock()
	defer owner.authMu.Unlock()
	assessed := owner.assessRetainedOperation(engine, operation, policy, sessions...)
	if policyDecision(policy, assessed) == "deny" || engine == "duckdb" && command.Type == "execute" &&
		(assessed.Kind != "read" || command.Parameters != nil && len(assessed.Statements) != 1) {
		owner.grant = nil
		return false
	}
	if command.Authorization == "" {
		if command.Type == "tuning.validate" || command.Type == "tuning.setting" || command.Type == "structure.apply" || command.Type == "structure.physical.apply" || command.Type == "structure.migration.apply" || command.Type == "structure.validate" || engine == "duckdb" && (command.Type == "changes.apply" || command.Export != nil || command.Parameters != nil) {
			owner.grant = nil
			return false
		}
		owner.grant = nil
		return command.Type != "command.execute" && command.Type != "explain.run" && policyDecision(policy, assessed) == "allow"
	}
	grant := owner.grant
	if grant == nil || grant.token != command.Authorization || grant.next >= len(grant.operations) {
		owner.grant = nil
		return false
	}
	expected, _ := json.Marshal(grant.operations[grant.next])
	actual, _ := json.Marshal(operation)
	if !bytes.Equal(expected, actual) {
		owner.grant = nil
		return false
	}
	if command.Type == "explain.run" {
		if grant.next >= len(grant.preparedSQL) || grant.preparedSQL[grant.next] == "" {
			owner.grant = nil
			return false
		}
		owner.approvedExplainSQL = grant.preparedSQL[grant.next]
	}
	grant.next++
	if grant.next == len(grant.operations) {
		owner.grant = nil
	}
	return true
}

func (owner *owner) takeApprovedExplainSQL() string {
	owner.authMu.Lock()
	defer owner.authMu.Unlock()
	sql := owner.approvedExplainSQL
	owner.approvedExplainSQL = ""
	return sql
}

func (owner *owner) assessRetainedOperation(engine string, operation protocol.OperationRequest, policy protocol.ExecutionPolicy, sessions ...adapter.Session) protocol.AssessedOperation {
	result := assessOperation(engine, operation)
	if operation.Type == "structure.physical.apply" {
		result.Kind = "destructive"
		return result
	}
	if operation.Type == "command.execute" {
		result.Kind, result.Statements = "unknown", []protocol.StatementAssessment{}
		if operation.NativeCommand != nil && len(sessions) > 0 {
			if native, ok := sessions[0].(adapter.NativeCommandSession); ok {
				switch kind := native.ClassifyNativeCommand(*operation.NativeCommand); kind {
				case "read", "write", "destructive":
					result.Kind = kind
				}
			}
		}
		return result
	}
	if policy.ReadOnly && len(sessions) > 0 {
		if readonly, ok := sessions[0].(adapter.ReadOnlyOperationSession); ok && readonly.IsReadOnlyOperation(operation) {
			result.Kind = "read"
			for i := range result.Statements {
				result.Statements[i].Kind = "read"
				result.Statements[i].Reason = "adapter_readonly_session_operation"
			}
		}
	}
	if operation.Type == "structure.migration.apply" && operation.Structure != nil {
		if plan, err := owner.migration.Resolve(*operation.Structure); err == nil && plan.Destructive {
			result.Kind = "destructive"
		}
	}
	if operation.Type == "structure.apply" && operation.Structure != nil {
		if plan, err := owner.structure.Resolve(*operation.Structure); err == nil && plan.Destructive {
			result.Kind = "destructive"
		}
	}
	return result
}

func diagnosticContextEngine(engine, status string, physical adapter.Session) bool {
	if status != "unsupported" {
		return true
	}
	if engine != "mongodb" && engine != "cassandra" {
		return false
	}
	explain, ok := physical.(adapter.ExplainSession)
	if !ok {
		return false
	}
	support := explain.ExplainSupport()
	return support.Valid() && support.Engine == engine && support.DiagnosticModel != ""
}
