package protocol

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const VisualExplainCapability = "visualExplainV1"
const ExplainParametersCapability = "explainParametersV1"
const ExplainOptionsCapability = "explainOptionsV1"
const MaxExplainRawBytes = 4 * 1024 * 1024
const MaxExplainNodes = 10000
const MaxExplainDepth = 128
const MaxExplainResponseBytes = 8 * 1024 * 1024

// Context is transient execution ownership. Portable artifacts retain the source
// range separately and must never retain session handles or authorization.
type ExplainContext struct {
	DocumentID        string `json:"documentId"`
	TargetDocumentID  string `json:"targetDocumentId"`
	RangeLocation     int    `json:"rangeLocation"`
	RangeLength       int    `json:"rangeLength"`
	ProfileID         string `json:"profileId"`
	SessionID         string `json:"sessionId"`
	TransactionStatus string `json:"transactionStatus"`
}

func (c ExplainContext) Valid() bool {
	return ValidID(c.DocumentID) && ValidID(c.TargetDocumentID) && ValidID(c.ProfileID) && ValidID(c.SessionID) &&
		c.RangeLocation >= 0 && c.RangeLocation <= 16*1024*1024 && c.RangeLength > 0 && c.RangeLength <= 1024*1024 &&
		(c.TransactionStatus == "idle" || c.TransactionStatus == "transaction" || c.TransactionStatus == "failedTransaction" || c.TransactionStatus == "unsupported")
}

type ExplainRequest struct {
	DuckDBFormat      string              `json:"duckDBFormat,omitempty"`
	DuckDBWorkingCopy bool                `json:"duckDBWorkingCopy,omitempty"`
	WriteIntent       *ExplainWriteIntent `json:"writeIntent,omitempty"`
	SQL               string              `json:"sql"`
	Mode              string              `json:"mode"`
	Parameters        []QueryParameter    `json:"parameters,omitempty"`
	PlanKind          string              `json:"planKind,omitempty"`
	Context           *ExplainContext     `json:"context,omitempty"`
	Options           *ExplainOptions     `json:"options,omitempty"`
}

func (r ExplainRequest) Valid() bool {
	if r.DuckDBFormat != "" && (!validDuckDBRawExplainFormat(r.DuckDBFormat) || r.DuckDBWorkingCopy ||
		r.WriteIntent != nil || r.Options != nil || r.PlanKind != "" || r.Context == nil || r.Context.TransactionStatus != "idle" ||
		r.Context.DocumentID != r.Context.TargetDocumentID) {
		return false
	}
	if r.DuckDBWorkingCopy && (r.WriteIntent != nil || r.Parameters != nil && len(r.Parameters) == 0 ||
		r.Options != nil || r.PlanKind != "" || r.Context == nil || r.Context.TransactionStatus != "idle" ||
		r.Context.DocumentID != r.Context.TargetDocumentID) {
		return false
	}
	return (r.Mode == "plan" || r.Mode == "analyze") && len(r.SQL) > 0 && len(r.SQL) <= 1024*1024 && utf8.ValidString(r.SQL) && !strings.ContainsRune(r.SQL, 0) &&
		(r.WriteIntent == nil || r.WriteIntent.Valid() && r.Mode == "analyze" && r.Context != nil && r.Context.TransactionStatus == r.WriteIntent.ExpectedTransactionStatus) && (r.Options == nil || r.Options.Valid()) && QueryParametersValid(r.Parameters) && (r.PlanKind == "" || r.PlanKind == "custom" || r.PlanKind == "generic" && r.Mode == "plan") &&
		(r.Context == nil || r.Context.Valid() && r.Context.RangeLength == len(utf16.Encode([]rune(r.SQL))))
}
func parseExplain(raw json.RawMessage) (*ExplainRequest, bool) {
	fields, ok := changesObject(raw, "sql|mode|parameters|planKind|context|options|writeIntent|duckDBWorkingCopy|duckDBFormat", "sql", "mode")
	if !ok {
		return nil, false
	}
	var r ExplainRequest
	if !stringField(fields, "sql", &r.SQL) || !stringField(fields, "mode", &r.Mode) {
		return nil, false
	}
	if _, exists := fields["duckDBFormat"]; exists &&
		(!stringField(fields, "duckDBFormat", &r.DuckDBFormat) || !validDuckDBRawExplainFormat(r.DuckDBFormat)) {
		return nil, false
	}
	if marker, exists := fields["duckDBWorkingCopy"]; exists {
		if string(marker) != "true" {
			return nil, false
		}
		r.DuckDBWorkingCopy = true
	}
	if v, exists := fields["parameters"]; exists {
		r.Parameters, ok = parseQueryParameters(v)
		if !ok {
			return nil, false
		}
	}
	if _, exists := fields["planKind"]; exists && !stringField(fields, "planKind", &r.PlanKind) {
		return nil, false
	}
	if v, exists := fields["context"]; exists {
		if _, ok := changesObject(v, "documentId|targetDocumentId|rangeLocation|rangeLength|profileId|sessionId|transactionStatus", "documentId", "targetDocumentId", "rangeLocation", "rangeLength", "profileId", "sessionId", "transactionStatus"); !ok {
			return nil, false
		}
		var c ExplainContext
		if json.Unmarshal(v, &c) != nil || !c.Valid() {
			return nil, false
		}
		r.Context = &c
	}
	if raw, exists := fields["options"]; exists {
		r.Options, ok = parseExplainOptions(raw)
		if !ok {
			return nil, false
		}
	}
	if raw, exists := fields["writeIntent"]; exists {
		r.WriteIntent, ok = parseExplainWriteIntent(raw)
		if !ok {
			return nil, false
		}
	}
	return &r, r.Valid()
}

type ExplainSupport struct {
	DML                      *ExplainDMLSupport    `json:"dml,omitempty"`
	Notices                  []string              `json:"notices,omitempty"`
	Options                  *ExplainOptionSupport `json:"options,omitempty"`
	AnalyzeUnavailableReason string                `json:"analyzeUnavailableReason,omitempty"`
	DiagnosticModel          string                `json:"diagnosticModel,omitempty"`
	Engine                   string                `json:"engine"`
	ServerVersion            string                `json:"serverVersion"`
	Format                   string                `json:"format"`
	Modes                    []string              `json:"modes"`
	PlanKinds                []string              `json:"planKinds,omitempty"`
	UnavailableReason        string                `json:"unavailableReason,omitempty"`
}
type ExplainPreview struct {
	DuckDBWorkingCopy string            `json:"duckDBWorkingCopy,omitempty"`
	DML               *ExplainDMLTarget `json:"dml,omitempty"`
	Options           *ExplainOptions   `json:"options,omitempty"`
	Format            string            `json:"format,omitempty"`
	SQL               string            `json:"sql"`
	Mode              string            `json:"mode"`
	Support           ExplainSupport    `json:"support"`
}
type ExplainMetric struct {
	Value             *string `json:"value,omitempty"`
	Unit              string  `json:"unit"`
	Basis             string  `json:"basis"`
	UnavailableReason string  `json:"unavailableReason,omitempty"`
}
type ExplainNode struct {
	AdvancedMetrics *ExplainNodeMetrics      `json:"advancedMetrics,omitempty"`
	ID              string                   `json:"id"`
	Children        []string                 `json:"children"`
	Operation       string                   `json:"operation"`
	Details         map[string]string        `json:"details"`
	Execution       string                   `json:"execution"`
	Metrics         map[string]ExplainMetric `json:"metrics"`
}
type ExplainResult struct {
	DuckDBWorkingCopy string                   `json:"duckDBWorkingCopy,omitempty"`
	DML               *ExplainDMLResult        `json:"dml,omitempty"`
	AdvancedMetrics   *ExplainPlanMetrics      `json:"advancedMetrics,omitempty"`
	Options           *ExplainOptions          `json:"options,omitempty"`
	Format            string                   `json:"format,omitempty"`
	EngineDiagnostic  *EngineDiagnostic        `json:"engineDiagnostic,omitempty"`
	Support           ExplainSupport           `json:"support"`
	Mode              string                   `json:"mode"`
	Status            string                   `json:"status"`
	Raw               string                   `json:"raw"`
	Complete          bool                     `json:"complete"`
	Diagnostic        string                   `json:"diagnostic,omitempty"`
	Roots             []string                 `json:"roots"`
	Nodes             []ExplainNode            `json:"nodes"`
	Metrics           map[string]ExplainMetric `json:"metrics"`
}

var explainDecimal = regexp.MustCompile(`^(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

func ValidExplainDecimal(s string) bool { return len(s) <= 128 && explainDecimal.MatchString(s) }
func (m ExplainMetric) Valid() bool {
	if m.Unit != "cost" && m.Unit != "rows" && m.Unit != "ms" && m.Unit != "count" && m.Unit != "blocks" && m.Unit != "bytes" {
		return false
	}
	if m.Basis != "inclusive" && m.Basis != "perInvocation" && m.Basis != "total" && m.Basis != "inclusiveTotal" && m.Basis != "exclusivePerInvocation" {
		return false
	}
	if m.Value != nil {
		return m.UnavailableReason == "" && ValidExplainDecimal(*m.Value)
	}
	switch m.UnavailableReason {
	case "notCollected", "notReported", "unsupported", "notExecuted", "disabled", "inclusiveOnly", "parallel", "unknownScope", "partialInput":
		return true
	}
	return false
}
func (s ExplainSupport) Valid() bool {
	if s.DML != nil && (!s.DML.Valid(s.Engine) || len(s.Modes) == 0 || len(s.DML.Analyze) > 0 && !containsExplainString(s.Modes, "analyze")) {
		return false
	}
	if s.Engine == "duckdb" {
		return s.ServerVersion == "v2.0.0" && s.Format == "json" && len(s.Modes) == 2 &&
			s.Modes[0] == "plan" && s.Modes[1] == "analyze" && s.UnavailableReason == "" &&
			s.DiagnosticModel == "" && s.Options == nil && s.DML == nil && len(s.PlanKinds) == 0 &&
			s.AnalyzeUnavailableReason == "" && len(s.Notices) == 0
	}
	if s.Engine != "postgresql" && s.Engine != "mysql" && s.Engine != "mariadb" && s.Engine != "sqlite" && s.Engine != "mongodb" && s.Engine != "cassandra" || len(s.ServerVersion) > 256 || len(s.Modes) > 2 {
		return false
	}
	if s.Engine == "mariadb" && s.Format != "json" {
		return false
	}
	if s.Engine == "sqlite" && (s.Format != "queryPlan" || len(s.Modes) != 1 || s.Modes[0] != "plan") || s.Engine == "postgresql" && s.Format != "json" || s.Engine == "mysql" && s.Format != "tree" && s.Format != "json" {
		return false
	}
	if s.Engine == "mongodb" {
		if s.Format != "mongodbExplain" || s.DiagnosticModel != "mongodbExplain" {
			return false
		}
	} else if s.Engine == "cassandra" {
		if s.Format != "cassandraTrace" || s.DiagnosticModel != "cassandraTrace" || len(s.Modes) != 1 || s.Modes[0] != "analyze" {
			return false
		}
	} else if s.DiagnosticModel != "" {
		return false
	}
	if len(s.Notices) > 8 || len(s.Notices) != 0 && s.Engine != "postgresql" && s.Engine != "mysql" && s.Engine != "mariadb" {
		return false
	}
	for _, notice := range s.Notices {
		if notice == "" || len(notice) > 4096 {
			return false
		}
	}
	if s.Options != nil && !s.Options.Valid(s.Engine) || len(s.AnalyzeUnavailableReason) > 4096 || s.AnalyzeUnavailableReason != "" && (s.Engine != "mysql" && s.Engine != "mariadb" || containsExplainString(s.Modes, "analyze")) {
		return false
	}
	if len(s.PlanKinds) > 2 || s.Engine != "postgresql" && len(s.PlanKinds) != 0 {
		return false
	}
	kinds := map[string]bool{}
	for _, k := range s.PlanKinds {
		if (k != "custom" && k != "generic") || kinds[k] {
			return false
		}
		kinds[k] = true
	}
	seen := map[string]bool{}
	for _, m := range s.Modes {
		if (m != "plan" && m != "analyze") || seen[m] {
			return false
		}
		seen[m] = true
	}
	return len(s.Modes) > 0 && s.UnavailableReason == "" || len(s.Modes) == 0 && s.UnavailableReason != ""
}
func validDuckDBWorkingCopyStatement(statement string) bool {
	return statement == "insert" || statement == "update" || statement == "delete" ||
		statement == "insertCTE" || statement == "updateCTE" || statement == "deleteCTE"
}

func (r ExplainResult) Valid() bool {
	if r.Support.Engine == "duckdb" && validDuckDBRawExplainFormat(r.Format) &&
		(r.DuckDBWorkingCopy != "" || r.DML != nil || len(r.Metrics) != 0 || r.Status == "rawOnly" && (!r.Complete || r.Raw == "")) {
		return false
	}
	if r.DuckDBWorkingCopy != "" && (r.Support.Engine != "duckdb" || r.DML != nil ||
		!validDuckDBWorkingCopyStatement(r.DuckDBWorkingCopy) || r.Status != "tree") {
		return false
	}
	if r.DML != nil && (!r.DML.Valid(r.Support.Engine, r.Mode) || r.Support.DML == nil || r.Mode == "analyze" && (r.DML.Execution != "completed" || !containsExplainString(r.Support.DML.Analyze, explainDMLForm(r.DML.Target)))) {
		return false
	}
	if r.DML != nil && r.Mode == "plan" && !r.Support.DML.AllowsEstimated(explainDMLForm(r.DML.Target)) {
		return false
	}
	if r.AdvancedMetrics != nil && (r.Status != "tree" || !r.AdvancedMetrics.Valid(r.Support.Engine)) {
		return false
	}
	supported := false
	for _, mode := range r.Support.Modes {
		if mode == r.Mode {
			supported = true
		}
	}
	if !validExplainSelection(r.Support, r.Options, r.Mode, r.Format, r.Status) {
		return false
	}
	if !supported || !r.Support.Valid() || (r.Mode != "plan" && r.Mode != "analyze") || len(r.Raw) > MaxExplainRawBytes || !utf8.ValidString(r.Raw) || len(r.Nodes) > MaxExplainNodes || len(r.Metrics) > 16 || len(r.Diagnostic) > 4096 {
		return false
	}
	if r.Support.Engine == "cassandra" && r.Complete {
		return false
	}
	if r.Support.Engine == "mongodb" || r.Support.Engine == "cassandra" {
		if r.EngineDiagnostic == nil || !r.EngineDiagnostic.Valid(r.Support.Engine, r.Mode) || r.Status != "diagnostic" || len(r.Nodes) != 0 || len(r.Roots) != 0 || len(r.Metrics) != 0 || r.Diagnostic == "" {
			return false
		}
		return true
	} else if r.EngineDiagnostic != nil {
		return false
	}
	if r.Status != "tree" && r.Status != "rawOnly" && r.Status != "limited" {
		return false
	}
	if r.Status == "tree" && (!r.Complete || len(r.Nodes) == 0 || len(r.Roots) == 0 || r.Diagnostic != "") {
		return false
	}
	if r.Status != "tree" && (len(r.Nodes) != 0 || len(r.Roots) != 0 || r.Diagnostic == "") {
		return false
	}
	if r.Status == "limited" && r.Complete {
		return false
	}
	for _, m := range r.Metrics {
		if !m.Valid() {
			return false
		}
	}
	nodes := map[string]ExplainNode{}
	for _, n := range r.Nodes {
		if n.AdvancedMetrics != nil && (r.AdvancedMetrics == nil || !n.AdvancedMetrics.Valid(r.Support.Engine, n, r.Mode) || n.AdvancedMetrics.JIT != nil && !containsExplainString(r.Roots, n.ID)) {
			return false
		}
		if !ValidID(n.ID) || n.Operation == "" || len(n.Operation) > 65536 || len(n.Details) > 128 || len(n.Metrics) > 32 || len(n.Children) > MaxExplainNodes || nodes[n.ID].ID != "" {
			return false
		}
		if n.Execution != "estimated" && n.Execution != "executed" && n.Execution != "notExecuted" && n.Execution != "unknown" {
			return false
		}
		for k, v := range n.Details {
			if len(k) > 1024 || len(v) > 65536 {
				return false
			}
		}
		for _, m := range n.Metrics {
			if !m.Valid() {
				return false
			}
		}
		nodes[n.ID] = n
	}
	seen := map[string]bool{}
	var visit func(string, int) bool
	visit = func(id string, depth int) bool {
		n, ok := nodes[id]
		if !ok || seen[id] || depth > MaxExplainDepth {
			return false
		}
		seen[id] = true
		for _, child := range n.Children {
			if !visit(child, depth+1) {
				return false
			}
		}
		return true
	}
	for _, id := range r.Roots {
		if !visit(id, 1) {
			return false
		}
	}
	return len(seen) == len(nodes)
}
