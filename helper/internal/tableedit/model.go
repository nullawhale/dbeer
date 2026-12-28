// Package tableedit owns immutable table-edit plans. Dialect SQL belongs to adapters.
package tableedit

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"dbeer/helper/internal/duckscalar"
)

const Capability = "tableStructureEditorV1"
const AuthoringCapability = "tableStructureAuthoringV2"
const IndexAuthoringCapability = "tableStructureIndexAuthoringV1"
const DestructiveCapability = "tableStructureDestructiveV1"
const ReconstructionCapability = "tableStructureReconstructionV1"
const MaxColumns = 128
const MaxSQLBytes = 1024 * 1024

var ErrInvalid = errors.New("The table structure draft is invalid or unsupported.")
var ErrStale = errors.New("The table structure changed. Reconcile and prepare a new preview.")
var ErrUnsupported = errors.New("This table or server does not support structure editing.")

type Target struct {
	Reconcile bool   `json:"reconcile,omitempty"`
	Schema    string `json:"schema"`
	Table     string `json:"table"`
	Create    bool   `json:"create"`
}

func Identifier(s string) bool {
	return s != "" && len(s) <= 63 && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}
func (t Target) Valid() bool { return Identifier(t.Schema) && Identifier(t.Table) }

type DataType struct {
	Kind      string         `json:"kind"`
	Length    int            `json:"length,omitempty"`
	Precision int            `json:"precision,omitempty"`
	Scale     int            `json:"scale,omitempty"`
	Reference *TypeReference `json:"reference,omitempty"`
}

func (t DataType) Valid() bool {
	if t.Kind == "reference" {
		return t.Reference != nil && t.Reference.Valid() && t.Length == 0 && t.Precision == 0 && t.Scale == 0
	}
	if t.Reference != nil {
		return false
	}
	if duckscalar.NativeType(t.Kind) != "" {
		return t.Length == 0 && t.Precision == 0 && t.Scale == 0
	}
	switch t.Kind {
	case "integer", "bigint", "boolean", "text", "real", "blob", "any", "sqliteNumeric":
		return t.Length == 0 && t.Precision == 0 && t.Scale == 0
	case "varchar":
		return t.Length > 0 && t.Length <= 16383 && t.Precision == 0 && t.Scale == 0
	case "numeric":
		return t.Length == 0 && t.Precision > 0 && t.Precision <= 65 && t.Scale >= 0 && t.Scale <= t.Precision && t.Scale <= 38
	}
	return false
}

// MariaDB and DuckDB apply their own native DECIMAL limits to the portable shape.
func (t DataType) ValidForEngine(engine string) bool {
	return (engine == "duckdb" || duckscalar.NativeType(t.Kind) == "") && t.Valid() && (engine == "mariadb" || engine == "duckdb" || t.Kind != "numeric" || t.Scale <= 30)
}
func (d Draft) ValidateForEngine(engine string) error {
	if (d.DuckDBSequence != nil || d.DuckDBEnum != nil) && engine != "duckdb" {
		return ErrUnsupported
	}
	if (d.MariaDBCreateEngine != "" || d.MariaDBTimestampHistory || d.MariaDBTimestampHistoryAppend || d.MariaDBStoredAppend || d.MariaDBVarcharWiden || d.MariaDBVarcharNarrowing || d.MariaDBDecimalNarrowing || d.MariaDBMixedRebuild) && engine != "mariadb" {
		return ErrUnsupported
	}
	if err := d.Validate(); err != nil {
		return err
	}
	for _, c := range d.Columns {
		if !c.Type.ValidForEngine(engine) {
			return ErrUnsupported
		}
	}
	for _, c := range d.Changes {
		if c.Type != nil && !c.Type.ValidForEngine(engine) {
			return ErrUnsupported
		}
	}
	return nil
}

// Explicit kinds distinguish no DEFAULT, SQL NULL and the text "NULL".
type Default struct {
	Kind  string  `json:"kind"`
	Value *string `json:"value,omitempty"`
}

func (d Default) Valid() bool {
	switch d.Kind {
	case "none", "null":
		return d.Value == nil
	case "text", "numeric", "boolean", "expression":
		return d.Value != nil && len(*d.Value) <= 4096 && utf8.ValidString(*d.Value) && !strings.ContainsRune(*d.Value, 0)
	}
	return false
}

type Column struct {
	PrimaryKeyName string      `json:"-"`
	Resolved       *TypeGuard  `json:"-"`
	Name           string      `json:"name"`
	Type           DataType    `json:"type"`
	Nullable       bool        `json:"nullable"`
	Default        Default     `json:"default"`
	Generated      *Generation `json:"generated,omitempty"`
	Identity       *Identity   `json:"identity,omitempty"`
}

func (c Column) Valid() bool {
	return Identifier(c.Name) && c.Type.Valid() && c.Default.Valid() && !(c.Default.Kind == "null" && !c.Nullable) && columnAuthoredValid(c)
}

type Draft struct {
	DuckDBEnum                    *DuckDBEnum     `json:"duckDBEnum,omitempty"`
	DuckDBSequence                *DuckDBSequence `json:"duckDBSequence,omitempty"`
	MariaDBTimestampHistoryAppend bool            `json:"mariaDBTimestampHistoryAppend,omitempty"`

	MariaDBDecimalNarrowing bool           `json:"mariaDBDecimalNarrowing,omitempty"`
	MariaDBVarcharNarrowing bool           `json:"mariaDBVarcharNarrowing,omitempty"`
	MariaDBMixedRebuild     bool           `json:"mariaDBMixedRebuild,omitempty"`
	MariaDBVarcharWiden     bool           `json:"mariaDBVarcharWiden,omitempty"`
	MariaDBStoredAppend     bool           `json:"mariaDBStoredAppend,omitempty"`
	MariaDBTimestampHistory bool           `json:"mariaDBTimestampHistory,omitempty"`
	MariaDBCreateEngine     string         `json:"mariaDBCreateEngine,omitempty"`
	Backfills               []Backfill     `json:"backfills,omitempty"`
	ColumnOrder             []string       `json:"columnOrder,omitempty"`
	Reconstruct             bool           `json:"reconstruct,omitempty"`
	DropTable               bool           `json:"dropTable,omitempty"`
	AuthoringVersion        int            `json:"authoringVersion,omitempty"`
	RenameTable             *string        `json:"renameTable,omitempty"`
	Columns                 []Column       `json:"columns"`
	Changes                 []ColumnChange `json:"changes,omitempty"`
	Indexes                 []IndexEdit    `json:"indexes,omitempty"`
	Keys                    []KeyEdit      `json:"keys,omitempty"`
	AllowDestructive        bool           `json:"allowDestructive,omitempty"`
}

func (d Draft) Valid() bool { return d.Validate() == nil }

type ObservedColumn struct {
	DuckDBGeneratedExpression *string `json:"duckDBGeneratedExpression,omitempty"`

	CandidateMariaDBDecimalNarrowing bool `json:"-"`
	MariaDBDecimalNarrowingAvailable bool `json:"mariaDBDecimalNarrowingAvailable,omitempty"`
	CandidateMariaDBVarcharNarrowing bool `json:"-"`
	MariaDBVarcharNarrowingAvailable bool `json:"mariaDBVarcharNarrowingAvailable,omitempty"`

	CandidateMariaDBVarcharWidenCollation string `json:"-"`
	MariaDBVarcharWidenCollation          string `json:"mariaDBVarcharWidenCollation,omitempty"`

	CandidateMariaDBCharset string `json:"-"`
	MariaDBCharset          string `json:"mariaDBCharset,omitempty"`

	CandidateMariaDBIntegerNarrowing  string `json:"-"`
	MariaDBIntegerNarrowingDefinition string `json:"mariaDBIntegerNarrowingDefinition,omitempty"`

	AutoIncrementEnableCandidate          string         `json:"-"`
	MariaDBAutoIncrementEnableDefinition  string         `json:"mariaDBAutoIncrementEnableDefinition,omitempty"`
	CandidateMariaDBCollation             string         `json:"-"`
	MariaDBCollation                      string         `json:"mariaDBCollation,omitempty"`
	AutoIncrementRemovalCandidate         string         `json:"-"`
	MariaDBAutoIncrementRemovalDefinition string         `json:"mariaDBAutoIncrementRemovalDefinition,omitempty"`
	CandidateMariaDBVirtualExpression     *string        `json:"-"`
	MariaDBVirtualExpression              *string        `json:"mariaDBVirtualExpression,omitempty"`
	CanChangeSignedness                   bool           `json:"-"`
	Unsigned                              *bool          `json:"unsigned,omitempty"`
	Charset                               *string        `json:"charset,omitempty"`
	Collation                             *TypeReference `json:"collation,omitempty"`
	EditableType                          *DataType      `json:"editableType,omitempty"`
	CanModify                             bool           `json:"canModify"`
	Name                                  string         `json:"name"`
	NativeType                            string         `json:"nativeType"`
	Nullable                              bool           `json:"nullable"`
	DefaultExpression                     *string        `json:"defaultExpression,omitempty"`
}
type Baseline struct {
	DuckDBViews                       []DuckDBReconstructionView `json:"duckDBViews,omitempty"`
	DuckDBEnum                        *DuckDBEnum                `json:"duckDBEnum,omitempty"`
	DuckDBComments                    *DuckDBComments            `json:"duckDBComments,omitempty"`
	DuckDBARTIndexDrop                bool                       `json:"-"`
	DuckDBPayloadWiden                bool                       `json:"-"`
	DuckDBColumnAppend                bool                       `json:"-"`
	DuckDBColumnAppendTableIdentity   string                     `json:"duckDBColumnAppendTableIdentity,omitempty"`
	DuckDBColumnRename                bool                       `json:"-"`
	DuckDBColumnRenameTableIdentity   string                     `json:"duckDBColumnRenameTableIdentity,omitempty"`
	DuckDBTableActions                bool                       `json:"-"`
	DuckDBReconstruction              bool                       `json:"-"`
	DuckDBReconstructionTableIdentity string                     `json:"duckDBReconstructionTableIdentity,omitempty"`
	DuckDBPayloadWidenTableIdentity   string                     `json:"duckDBPayloadWidenTableIdentity,omitempty"`
	DuckDBARTIndexCreate              bool                       `json:"-"`
	DuckDBARTContentDigest            string                     `json:"duckDBARTContentDigest,omitempty"`
	DuckDBARTIndexTableIdentity       string                     `json:"duckDBARTIndexTableIdentity,omitempty"`
	DuckDBCatalog                     string                     `json:"duckDBCatalog,omitempty"`
	CandidateMariaDBMixedRebuild      bool                       `json:"-"`
	MariaDBMixedRebuildAvailable      bool                       `json:"mariaDBMixedRebuildAvailable,omitempty"`

	MariaDBTimestampHistoryObserved bool `json:"-"`
	MariaDBTimestampHistory         bool `json:"mariaDBTimestampHistory,omitempty"`
	CandidateMariaDBNumericRebuild  bool `json:"-"`
	MariaDBNumericRebuildAvailable  bool `json:"mariaDBNumericRebuildAvailable,omitempty"`
	MariaDBNativeStorageAppendReady bool `json:"-"`

	MariaDBTimestampHistoryAppendID        string `json:"-"`
	MariaDBTimestampHistoryAppendAvailable bool   `json:"mariaDBTimestampHistoryAppendAvailable,omitempty"`

	NativeTargetID   string                    `json:"-"`
	Advanced         *AdvancedKindSupport      `json:"advanced,omitempty"`
	AdvancedEvidence *AdvancedEvidence         `json:"-"`
	NativeDefinition string                    `json:"-"`
	Identity         string                    `json:"-"`
	Scope            string                    `json:"-"`
	Guard            string                    `json:"-"`
	Attributes       map[string]map[string]any `json:"-"`
	Facts            *Facts                    `json:"-"`
	Keys             []Key                     `json:"keys"`
	Indexes          []Index                   `json:"indexes"`
	DependencyProof  bool                      `json:"dependencyProof"`
	ID               string                    `json:"id"`
	Target           Target                    `json:"target"`
	Engine           string                    `json:"engine"`
	Fingerprint      string                    `json:"fingerprint"`
	Columns          []ObservedColumn          `json:"columns"`
	Limitations      []string                  `json:"limitations"`
}
type Plan struct {
	MariaDBCreateEngine string            `json:"-"`
	AdvancedProof       *AdvancedEvidence `json:"-"`
	Reconstruction      *Reconstruction   `json:"-"`
	DroppedTarget       bool              `json:"droppedTarget,omitempty"`
	Consequences        []Consequence     `json:"consequences,omitempty"`
	ValidationChecks    []ValidationCheck `json:"validationChecks,omitempty"`
	IndexGuards         []IndexGuard      `json:"-"`
	ResultTarget        *Target           `json:"resultTarget,omitempty"`
	Types               []TypeGuard       `json:"-"`
	RenamedColumns      map[string]string `json:"-"`
	Conditions          []Condition       `json:"-"`
	References          []Baseline        `json:"-"`
	Destructive         bool              `json:"destructive"`
	ID                  string            `json:"id"`
	BaselineID          string            `json:"baselineId"`
	Digest              string            `json:"digest"`
	Target              Target            `json:"target"`
	SQL                 []string          `json:"sql"`
	Risks               []string          `json:"risks"`
	Created             time.Time         `json:"-"`
}
type Apply struct {
	PlanID      string `json:"planId"`
	Digest      string `json:"digest"`
	ExecutionID string `json:"executionId"`
}

func ID(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
func (a Apply) Valid() bool {
	return ID(a.PlanID) && len(a.Digest) == 64 && ID(a.ExecutionID) && IsDigest(a.Digest)
}
func IsDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

type Request struct {
	DuckDBReconstructionChecks           bool `json:"duckDBReconstructionChecks,omitempty"`
	ObserveDuckDBViews                   bool `json:"observeDuckDBViews,omitempty"`
	ObserveDuckDBARTContent              bool `json:"observeDuckDBARTContent,omitempty"`
	ObserveMariaDBTimestampHistoryAppend bool `json:"observeMariaDBTimestampHistoryAppend,omitempty"`

	ObserveMariaDBMixedRebuild bool `json:"observeMariaDBMixedRebuild,omitempty"`

	ObserveMariaDBDecimalNarrowing bool `json:"observeMariaDBDecimalNarrowing,omitempty"`
	ObserveMariaDBVarcharNarrowing bool `json:"observeMariaDBVarcharNarrowing,omitempty"`

	ObserveMariaDBVarcharWiden bool `json:"observeMariaDBVarcharWiden,omitempty"`

	ObserveMariaDBCharset bool `json:"observeMariaDBCharset,omitempty"`

	ObserveMariaDBIntegerNarrowing bool `json:"observeMariaDBIntegerNarrowing,omitempty"`

	ObserveMariaDBAutoIncrementEnable bool `json:"observeMariaDBAutoIncrementEnable,omitempty"`

	ReconcileMariaDBTimestampHistory  bool `json:"reconcileMariaDBTimestampHistory,omitempty"`
	ObserveMariaDBNativeStorageAppend bool `json:"observeMariaDBNativeStorageAppend,omitempty"`

	ObserveMariaDBCollation            bool              `json:"observeMariaDBCollation,omitempty"`
	ObserveMariaDBNumericRebuild       bool              `json:"observeMariaDBNumericRebuild,omitempty"`
	ObserveMariaDBAutoIncrementRemoval bool              `json:"observeMariaDBAutoIncrementRemoval,omitempty"`
	ObserveMariaDBVirtualExpression    bool              `json:"observeMariaDBVirtualExpression,omitempty"`
	ObserveMariaDBSignedness           bool              `json:"observeMariaDBSignedness,omitempty"`
	MariaDBCreateEngine                string            `json:"mariaDBCreateEngine,omitempty"`
	Physical                           *PhysicalRequest  `json:"physical,omitempty"`
	Migration                          *MigrationRequest `json:"migration,omitempty"`
	Validation                         *Apply            `json:"validation,omitempty"`
	Target                             *Target           `json:"target,omitempty"`
	BaselineID                         string            `json:"baselineId,omitempty"`
	Draft                              *Draft            `json:"draft,omitempty"`
	Apply                              *Apply            `json:"apply,omitempty"`
}

func (r Request) ValidDuckDBCreate(command string) bool {
	return r.validDuckDBStructure(command, true) &&
		(command != "structure.preview" || ValidDuckDBCreateDraft(*r.Draft))
}

func (r Request) ValidDuckDBARTIndex(command string) bool {
	if r.ObserveDuckDBARTContent {
		if command != "structure.load" {
			return false
		}
		r.ObserveDuckDBARTContent = false
	}
	return r.validDuckDBStructure(command, false)
}

func (r Request) ValidDuckDBPayloadWiden(command string) bool {
	return r.validDuckDBStructure(command, false) &&
		(command != "structure.preview" || ValidDuckDBPayloadWidenDraft(*r.Draft))
}

func (r Request) ValidDuckDBColumnAppend(command string) bool {
	return r.validDuckDBStructure(command, false) &&
		(command != "structure.preview" || ValidDuckDBColumnAppendDraft(*r.Draft))
}

func (r Request) ValidDuckDBColumnRename(command string) bool {
	return r.validDuckDBStructure(command, false) &&
		(command != "structure.preview" || ValidDuckDBColumnRenameDraft(*r.Draft))
}

func (r Request) ValidDuckDBReconstruction(command string) bool {
	if r.ObserveDuckDBViews {
		if command != "structure.load" {
			return false
		}
		r.ObserveDuckDBViews = false
	}
	if command == "structure.validate" {
		return r.Valid(command) && r == (Request{Validation: r.Validation})
	}
	if r.DuckDBReconstructionChecks {
		if command != "structure.preview" {
			return false
		}
		r.DuckDBReconstructionChecks = false
	}
	return r.validDuckDBStructure(command, false) &&
		(command != "structure.preview" || ValidDuckDBReconstructionDraft(*r.Draft))
}

// The dedicated owner chooses whether to load a new or an existing table.
// The adapter validates the retained operation-specific draft.
func (r Request) validDuckDBStructure(command string, create bool) bool {
	switch command {
	case "structure.load":
		return r.Valid(command) && r.Target != nil && r.Target.Schema == "main" && r.Target.Create == create && !r.Target.Reconcile && r == (Request{Target: r.Target})
	case "structure.preview":
		return r.Valid(command) && r == (Request{BaselineID: r.BaselineID, Draft: r.Draft})
	case "structure.apply":
		return r.Valid(command) && r == (Request{Apply: r.Apply})
	case "structure.status", "structure.close":
		return r == (Request{})
	default:
		return false
	}
}

func (r Request) Valid(command string) bool {
	if r.ObserveDuckDBViews {
		return r.ValidDuckDBReconstruction(command)
	}
	if r.DuckDBReconstructionChecks && (command != "structure.preview" || r.Draft == nil || !ValidDuckDBReconstructionDraft(*r.Draft)) {
		return false
	}
	if r.ObserveDuckDBARTContent {
		return r.ValidDuckDBARTIndex(command)
	}
	if r.ReconcileMariaDBTimestampHistory && (command != "structure.load" || r.Target == nil || !r.Target.Create ||
		!r.Target.Reconcile || r.MariaDBCreateEngine != "") {
		return false
	}
	if (r.ObserveMariaDBVirtualExpression || r.ObserveMariaDBAutoIncrementRemoval || r.ObserveMariaDBCollation || r.ObserveMariaDBNumericRebuild) && (command != "structure.load" || r.Target == nil || r.Target.Create) {
		return false
	}
	if r.ObserveMariaDBAutoIncrementEnable && (command != "structure.load" || r.Target == nil || r.Target.Create || r.Target.Reconcile) {
		return false
	}
	if (r.ObserveMariaDBNativeStorageAppend || r.ObserveMariaDBIntegerNarrowing || r.ObserveMariaDBCharset || r.ObserveMariaDBVarcharWiden || r.ObserveMariaDBVarcharNarrowing || r.ObserveMariaDBDecimalNarrowing || r.ObserveMariaDBMixedRebuild || r.ObserveMariaDBTimestampHistoryAppend) && (command != "structure.load" || r.Target == nil || r.Target.Create || r.Target.Reconcile || r.MariaDBCreateEngine != "") {
		return false
	}
	if r.ObserveMariaDBSignedness && command != "structure.load" && command != "structure.apply" && command != "structure.status" {
		return false
	}
	if r.MariaDBCreateEngine != "" && (command != "structure.load" || r.Target == nil || !r.Target.Create || !r.Target.Reconcile || !MariaDBExplicitCreateEngine(r.MariaDBCreateEngine)) {
		return false
	}
	if strings.HasPrefix(command, "structure.physical.") {
		return r.Physical != nil && r.Migration == nil && r.Target == nil && r.BaselineID == "" && r.Draft == nil && r.Apply == nil && r.Validation == nil && r.Physical.Valid(command)
	}
	if r.Physical != nil {
		return false
	}
	if strings.HasPrefix(command, "structure.migration.") {
		return r.Migration != nil && r.Target == nil && r.BaselineID == "" && r.Draft == nil && r.Apply == nil && r.Validation == nil && r.Migration.Valid(command)
	}
	if r.Migration != nil {
		return false
	}
	if command == "structure.validate" {
		return r.Target == nil && r.BaselineID == "" && r.Draft == nil && r.Apply == nil && r.Validation != nil && r.Validation.Valid()
	}
	if r.Validation != nil {
		return false
	}
	switch command {
	case "structure.load":
		return r.Target != nil && r.Target.Valid() && (!r.Target.Reconcile || r.Target.Create) && r.BaselineID == "" && r.Draft == nil && r.Apply == nil
	case "structure.preview":
		return r.Target == nil && ID(r.BaselineID) && r.Draft != nil && r.Draft.Valid() && r.Apply == nil
	case "structure.apply":
		return r.Target == nil && r.BaselineID == "" && r.Draft == nil && r.Apply != nil && r.Apply.Valid()
	case "structure.status", "structure.close":
		return r.Target == nil && r.BaselineID == "" && r.Draft == nil && r.Apply == nil
	}
	return false
}

type StepOutcome struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}
type Outcome struct {
	MariaDBTimestampHistoryAppend bool `json:"-"`

	MariaDBTimestampHistory    bool   `json:"-"`
	MariaDBNativeStorageAppend string `json:"-"`

	MariaDBCreateEngine string        `json:"-"`
	DroppedTarget       bool          `json:"droppedTarget,omitempty"`
	ExecutionID         string        `json:"executionId"`
	PlanID              string        `json:"planId"`
	State               string        `json:"state"`
	Steps               []StepOutcome `json:"steps"`
	Observed            *Baseline     `json:"observed,omitempty"`
	RefreshError        string        `json:"refreshError,omitempty"`
}
type Reply struct {
	Physical   *PhysicalReply     `json:"physical,omitempty"`
	Migration  *MigrationReply    `json:"migration,omitempty"`
	Validation *ValidationOutcome `json:"validation,omitempty"`
	Baseline   *Baseline          `json:"baseline,omitempty"`
	Plan       *Plan              `json:"plan,omitempty"`
	Outcome    *Outcome           `json:"outcome,omitempty"`
}

// Adapters provide positively acknowledged completion separately from observation.
type Execution struct {
	State                string
	Message              string
	Observation          *Baseline
	PhysicalObservation  *PhysicalObject
	PhysicalObservations []PhysicalObject
}
type Adapter interface {
	StructureLoad(context.Context, Target) (Baseline, error)
	StructureRender(Baseline, Draft) ([]string, []string, error)
	StructureApply(context.Context, Baseline, []string) Execution
}

func Token() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(b[:])
}
func Fingerprint(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type Store struct {
	validation *ValidationOutcome
	baseline   *Baseline
	plan       *Plan
	outcome    *Outcome
}

func (s *Store) Load(ctx context.Context, a Adapter, t Target) (Reply, error) {
	s.baseline = nil
	s.plan = nil
	s.validation = nil
	b, e := a.StructureLoad(ctx, t)
	if e != nil {
		return Reply{}, e
	}
	if !ValidBaseline(b) {
		return Reply{}, ErrUnsupported
	}
	b.ID = Token()
	if b.ID == "" {
		return Reply{}, ErrInvalid
	}
	s.baseline = &b
	s.plan = nil
	return Reply{Baseline: &b}, nil
}
func (s *Store) Preview(a Adapter, id string, d Draft) (Reply, error) {
	return s.PreviewContext(context.Background(), a, id, d)
}
func (s *Store) PreviewContext(ctx context.Context, a Adapter, id string, d Draft) (Reply, error) {
	return s.previewContext(ctx, a, id, d, false)
}

func (s *Store) previewContext(ctx context.Context, a Adapter, id string, d Draft, checked bool) (Reply, error) {
	s.plan = nil
	s.validation = nil
	if s.baseline == nil || s.baseline.ID != id {
		return Reply{}, ErrStale
	}
	if err := d.ValidateForEngine(s.baseline.Engine); err != nil {
		return Reply{}, err
	}
	var sql, risks []string
	var references []Baseline
	var conditions []Condition
	var types []TypeGuard
	var indexGuards []IndexGuard
	var resultTarget *Target
	var droppedTarget bool
	var advancedProof *AdvancedEvidence
	var reconstruction *Reconstruction
	var consequences []Consequence
	var validationChecks []ValidationCheck
	var err error
	if advanced, ok := a.(AdvancedAdapter); ok {
		var prepared Prepared
		prepared, err = advanced.StructurePrepare(ctx, *s.baseline, d)
		if err == nil && s.baseline.DuckDBReconstruction && !validDuckDBReconstructionPreview(*s.baseline, d, prepared) {
			return Reply{}, ErrUnsupported
		}
		sql, risks, references, conditions = prepared.SQL, prepared.Risks, prepared.References, prepared.Conditions
		types, resultTarget = prepared.Types, prepared.ResultTarget
		indexGuards = prepared.IndexGuards
		droppedTarget, consequences, validationChecks = prepared.DroppedTarget, prepared.Consequences, prepared.ValidationChecks
		reconstruction = prepared.Reconstruction
		advancedProof = prepared.AdvancedProof
	} else {
		if d.NeedsAuthoringV2() || d.NeedsAuthoringV3() || d.NeedsAuthoringV4() || d.NeedsAuthoringV5() || len(d.Changes)+len(d.Keys)+len(d.Indexes) > 0 || !s.baseline.Target.Create && (len(d.Columns) != 1 || !d.Columns[0].Nullable) {
			return Reply{}, ErrUnsupported
		}
		sql, risks, err = a.StructureRender(*s.baseline, d)
	}
	if err != nil {
		return Reply{}, err
	}
	if d.RenameTable != nil && resultTarget == nil {
		return Reply{}, ErrUnsupported
	}
	if len(sql) == 0 || len(sql) > 64 || (conditions != nil && len(conditions) != len(sql)) {
		return Reply{}, ErrInvalid
	}
	total := 0
	for _, step := range sql {
		total += len(step)
		if len(step) == 0 || strings.ContainsRune(step, 0) {
			return Reply{}, ErrInvalid
		}
	}
	if total > MaxSQLBytes {
		return Reply{}, ErrInvalid
	}
	referenceBytes := 0
	for _, ref := range references {
		if !ValidBaseline(ref) {
			return Reply{}, ErrUnsupported
		}
		raw, _ := json.Marshal([]any{ref, ref.Facts, ref.Attributes})
		referenceBytes += len(raw)
	}
	if referenceBytes > 8<<20 {
		return Reply{}, ErrUnsupported
	}
	if checked {
		if _, ok := a.(ValidationAdapter); !ok || !s.baseline.DuckDBReconstruction || reconstruction == nil || reconstruction.Method != "duckdbReconstruction" {
			return Reply{}, ErrUnsupported
		}
		validationChecks = DuckDBReconstructionChecks(*s.baseline, d)
		if len(validationChecks) == 0 {
			return Reply{}, ErrUnsupported
		}
	}
	if !validReview(consequences, validationChecks) || droppedTarget != d.DropTable {
		return Reply{}, ErrInvalid
	}
	p := &Plan{MariaDBCreateEngine: d.MariaDBCreateEngine, AdvancedProof: advancedProof, Reconstruction: reconstruction, DroppedTarget: droppedTarget, Consequences: consequences, ValidationChecks: validationChecks, ID: Token(), BaselineID: id, Target: s.baseline.Target, SQL: sql, Risks: risks, References: references, Destructive: d.Destructive() || d.RequiresEffectConfirmation() || s.baseline.DuckDBReconstruction || s.baseline.DuckDBTableActions, ResultTarget: resultTarget, Types: types, IndexGuards: indexGuards, Conditions: conditions, Created: time.Now()}
	identities := []string{}
	for _, b := range references {
		identities = append(identities, b.Fingerprint)
	}
	p.RenamedColumns = map[string]string{}
	for _, c := range d.Changes {
		if c.RenameTo != nil {
			p.RenamedColumns[c.Name] = *c.RenameTo
		}
	}
	p.Digest = Fingerprint([]any{p, identities, conditions, types, indexGuards, p.RenamedColumns, reconstruction, advancedProof})
	s.plan = p
	return Reply{Plan: p}, nil
}
func (s *Store) Resolve(a Apply) (*Plan, error) {
	if !a.Valid() || s.plan == nil || s.baseline == nil || s.plan.ID != a.PlanID || s.plan.Digest != a.Digest || time.Since(s.plan.Created) > 10*time.Minute || s.outcome != nil && s.outcome.PlanID == a.PlanID {
		return nil, ErrStale
	}
	return s.plan, nil
}
func (p *Plan) IsMariaDBAutoIncrementEnable() bool {
	if p == nil || len(p.Conditions) != 1 {
		return false
	}
	condition := p.Conditions[0]
	change := condition.Operation.Change
	return condition.NativeTargetID != "" && condition.Operation.Kind == "changeColumn" &&
		change != nil && change.Identity != nil && change.Identity.Kind == "autoIncrement"
}

func (p *Plan) IsMariaDBCharsetConversion() bool {
	if p == nil || len(p.Conditions) != 1 {
		return false
	}
	condition := p.Conditions[0]
	change := condition.Operation.Change
	return condition.NativeTargetID != "" && condition.Operation.Kind == "changeColumn" &&
		change != nil && change.Charset != nil && change.Collation != nil
}

func (p *Plan) IsMariaDBNativeStorageAppend() bool {
	return p != nil && len(p.Conditions) == 1 && p.Conditions[0].MariaDBNativeStorageAppend != ""
}

func (p *Plan) IsMariaDBIntegerNarrowing() bool {
	return p != nil && len(p.Conditions) == 1 && p.Conditions[0].MariaDBIntegerNarrowing
}

func (p *Plan) IsMariaDBVarcharNarrowing() bool {
	return p != nil && len(p.Conditions) == 1 && p.Conditions[0].MariaDBVarcharNarrowing
}

func (p *Plan) IsMariaDBDecimalNarrowing() bool {
	return p != nil && len(p.Conditions) == 1 && p.Conditions[0].MariaDBDecimalNarrowing
}

func (s *Store) Apply(ctx context.Context, a Adapter, r Apply) (Reply, error) {
	p, e := s.Resolve(r)
	if e != nil {
		return Reply{}, e
	}
	b := *s.baseline
	timestampHistory := b.Engine == "mariadb" && len(p.Conditions) == 1 && p.Conditions[0].MariaDBTimestampHistory
	historyAppend := b.Engine == "mariadb" && len(p.Conditions) == 1 && p.Conditions[0].MariaDBTimestampHistoryAppend
	s.outcome = &Outcome{MariaDBTimestampHistoryAppend: historyAppend, MariaDBTimestampHistory: timestampHistory, MariaDBCreateEngine: p.MariaDBCreateEngine, ExecutionID: r.ExecutionID, PlanID: p.ID, State: "applying", Steps: make([]StepOutcome, len(p.SQL))}
	if p.IsMariaDBNativeStorageAppend() {
		s.outcome.MariaDBNativeStorageAppend = p.Conditions[0].MariaDBNativeStorageAppend
	}
	for i := range s.outcome.Steps {
		s.outcome.Steps[i].State = "notStarted"
	}
	if ctx.Err() != nil {
		s.outcome.State = "cancelled"
		return Reply{Outcome: s.outcome}, nil
	}
	var executions []Execution
	if advanced, ok := a.(AdvancedAdapter); ok {
		executions = advanced.StructureApplySteps(ctx, b, *p)
	} else {
		executions = []Execution{a.StructureApply(ctx, b, p.SQL)}
	}
	applied := 0
	unknown := false
	failed := false
	for i, x := range executions {
		if i >= len(p.SQL) {
			unknown = true
			break
		}
		switch x.State {
		case "applied":
			applied++
		case "unknown":
			unknown = true
		case "failed", "notStarted", "rolledBack":
			failed = true
		default:
			x.State = "unknown"
			unknown = true
		}
		s.outcome.Steps[i] = StepOutcome{State: x.State, Message: x.Message}
	}
	switch {
	case unknown:
		s.outcome.State = "outcomeUnknown"
	case applied == len(p.SQL) && !failed:
		s.outcome.State = "applied"
	case applied > 0:
		s.outcome.State = "partiallyApplied"
	case ctx.Err() != nil:
		s.outcome.State = "cancelled"
	default:
		s.outcome.State = "failed"
	}
	s.plan = nil
	s.baseline = nil
	if b.Engine == "duckdb" {
		if b.DuckDBTableActions {
			return s.recordDuckDBTableAction(b, *p, executions)
		}
		observedTarget := b.Target
		observedTarget.Create = false
		if s.outcome.State == "applied" && len(executions) == 1 && executions[0].Observation != nil {
			fresh := *executions[0].Observation
			if (duckDBCreateObserved(b, fresh, *p) || duckDBARTIndexObserved(b, fresh, *p) || duckDBPayloadWidenObserved(b, fresh) ||
				duckDBColumnAppendObserved(b, fresh, *p) || duckDBColumnRenameObserved(b, fresh, *p) || duckDBReconstructionObserved(b, fresh, *p)) &&
				fresh.Engine == b.Engine && fresh.Target == observedTarget && fresh.Scope == b.Scope && ValidBaseline(fresh) {
				fresh.ID = Token()
				s.outcome.Observed = &fresh
			}
		}
		if s.outcome.Observed == nil {
			s.outcome.RefreshError = "Inspect the current DuckDB table separately to reconcile this retained result."
		}
		return Reply{Outcome: s.outcome}, nil
	}
	if p.DroppedTarget && s.outcome.State == "applied" {
		s.outcome.DroppedTarget = true
		if len(p.Conditions) == 1 && p.Conditions[0].NativeTargetID != "" && s.outcome.Steps[0].Message != "" {
			s.outcome.RefreshError = "MariaDB acknowledged the removal of the reviewed table. Reconcile the current name separately."
		}
		return Reply{Outcome: s.outcome}, nil
	}
	if p.DroppedTarget && len(p.Conditions) == 1 && p.Conditions[0].NativeTargetID != "" {
		s.outcome.RefreshError = "Reload the table explicitly to reconcile the current name with the reviewed MariaDB table."
		return Reply{Outcome: s.outcome}, nil
	}
	if historyAppend {
		if s.outcome.State == "applied" && len(executions) == 1 && executions[0].Observation != nil {
			fresh := *executions[0].Observation
			if fresh.Target == b.Target && b.MariaDBTimestampHistoryAppendID != "" && fresh.MariaDBTimestampHistoryAppendID == b.MariaDBTimestampHistoryAppendID &&
				fresh.ObservedMariaDBTimestampHistory() && ValidBaseline(fresh) {
				fresh.ID = Token()
				s.outcome.Observed = &fresh
			}
		}
		if s.outcome.Observed == nil {
			s.outcome.RefreshError = "The current history table was not verified. Reload it separately. The retained original acknowledgement is unchanged."
		}
		return Reply{Outcome: s.outcome}, nil
	}
	if b.Engine == "mariadb" && len(p.Conditions) == 1 && p.Conditions[0].MariaDBVarcharWiden {
		if s.outcome.State == "applied" && len(executions) == 1 && executions[0].Observation != nil {
			fresh := *executions[0].Observation
			if fresh.Target == b.Target && b.NativeTargetID != "" && fresh.NativeTargetID == b.NativeTargetID &&
				fresh.Engine == b.Engine && ValidBaseline(fresh) {
				fresh.ID = Token()
				s.outcome.Observed = &fresh
			}
		}
		if s.outcome.Observed == nil {
			s.outcome.RefreshError = "Reload the table explicitly to reconcile the current name with the retained MariaDB VARCHAR widening receipt."
		}
		return Reply{Outcome: s.outcome}, nil
	}
	storageEngine := s.outcome.MariaDBNativeStorageAppend
	mixedReorder := b.Engine == "mariadb" && len(p.Conditions) == 1 && p.Conditions[0].Operation.Kind == "reorder" && p.Conditions[0].MariaDBMixedRebuild
	nativeRebuild := b.Engine == "mariadb" && len(p.Conditions) == 1 && (p.Conditions[0].Operation.Kind == "nativeRebuild" ||
		mixedReorder || p.Conditions[0].MariaDBStoredAppend || p.IsMariaDBAutoIncrementEnable() || p.IsMariaDBCharsetConversion())
	narrowing := p.IsMariaDBIntegerNarrowing() || p.IsMariaDBVarcharNarrowing() || p.IsMariaDBDecimalNarrowing()
	if storageEngine != "" || nativeRebuild || narrowing || timestampHistory {
		if s.outcome.State == "applied" && len(executions) == 1 && executions[0].Observation != nil {
			fresh := *executions[0].Observation
			storageVerified := storageEngine != "" && fresh.MariaDBNativeStorageAppendReady && fresh.ObservedExplicitMariaDBCreate(storageEngine)
			rebuildVerified := (nativeRebuild && b.NativeTargetID != "" || narrowing && fresh.Advanced == nil) && fresh.Engine == b.Engine && fresh.NativeTargetID != "" && fresh.NativeTargetID != b.NativeTargetID
			target := b.Target
			if timestampHistory {
				target = StepTarget(target, p.Conditions[0])
			}
			historyVerified := timestampHistory && fresh.ObservedMariaDBTimestampHistory()
			if fresh.Target == target && (storageVerified || rebuildVerified || historyVerified) && ValidBaseline(fresh) &&
				(!mixedReorder || VerifyColumnOrder(b, fresh, p.Conditions[0].ColumnOrder, false)) {
				fresh.ID = Token()
				s.outcome.Observed = &fresh
			}
		}
		if s.outcome.Observed == nil {
			s.outcome.RefreshError = "Reload the table explicitly to reconcile the current name with the retained MariaDB rebuild receipt."
			if storageEngine != "" {
				s.outcome.RefreshError = "Reload the table explicitly to reconcile current storage with the retained MariaDB COPY receipt."
			}
			if timestampHistory {
				s.outcome.RefreshError = "The current system-versioned table was not verified. The retained MariaDB CREATE acknowledgement is unchanged."
			}
		}
		return Reply{Outcome: s.outcome}, nil
	}
	observe := b.Target
	if p.ResultTarget != nil && s.outcome.State == "applied" {
		observe = *p.ResultTarget
	}
	observe.Create = false
	if ctx.Err() == nil {
		fresh, err := a.StructureLoad(ctx, observe)
		if err == nil && ValidBaseline(fresh) {
			fresh.ID = Token()
			s.outcome.Observed = &fresh
		} else {
			s.outcome.RefreshError = "The resulting structure could not be refreshed. Reconcile before another edit."
		}
	} else {
		s.outcome.RefreshError = "Refresh was cancelled. Reconcile before another edit."
	}
	return Reply{Outcome: s.outcome}, nil
}
func (s *Store) Status() Reply { return Reply{Outcome: s.outcome, Validation: s.validation} }
func (s *Store) Close()        { s.baseline = nil; s.plan = nil; s.validation = nil }
