package tableedit

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"time"
)

const DuckDBAtomicCreateMigrationRisk = "Both tables are created in one DuckDB transaction. A failed CREATE rolls back the group before COMMIT."
const DuckDBAtomicCreateGroupRisk = "All tables are created in one DuckDB transaction. A failed CREATE rolls back the group before COMMIT."
const DuckDBAtomicCreateAppendRisk = "The table creation and column append run in one DuckDB transaction. A failed change rolls both back before COMMIT."
const DuckDBAtomicCreateAppendGroupRisk = "All table changes run in one DuckDB transaction. A failed change rolls back the group before COMMIT."
const DuckDBAtomicMigrationColumnsRisk = "Each additional nullable column is added in order and checked before COMMIT."
const DuckDBAtomicCreateMaxTables = 8
const DuckDBAtomicMaxStatements = 8

type DuckDBAtomicCreateMigrationAdapter interface {
	StructureLoadAtomicCreate(context.Context, []Target) ([]Baseline, error)
	StructurePrepare(context.Context, Baseline, Draft) (Prepared, error)
	StructureApplyAtomicCreate(context.Context, []Baseline, []Plan) []Execution
}

type DuckDBAtomicCreateAppendMigrationAdapter interface {
	StructureLoadAtomicCreateAppend(context.Context, []Target) ([]Baseline, error)
	StructureApplyAtomicCreateAppend(context.Context, []Baseline, []Plan) []Execution
	StructurePrepareAtomicColumns(Baseline, []Column) (Prepared, error)
}

// A new FK parent is resolved from the already ordered table definitions.
// Only an explicit dependency can stand in for native parent evidence.
type duckDBAtomicReferenceAdapter interface {
	StructurePrepareAtomicCreate(context.Context, Baseline, Draft, map[string]Draft) (Prepared, error)
}

func DuckDBMatchesPlannedKey(parent, child Draft, key KeyEdit) bool {
	if key.Kind != "foreign" || len(key.Columns) == 0 || len(key.ReferenceColumns) != len(key.Columns) ||
		!slices.ContainsFunc(parent.Keys, func(k KeyEdit) bool {
			return (k.Kind == "primary" || k.Kind == "unique") && slices.Equal(k.Columns, key.ReferenceColumns)
		}) {
		return false
	}
	for i, local := range key.Columns {
		source := slices.IndexFunc(child.Columns, func(c Column) bool { return c.Name == local })
		destination := slices.IndexFunc(parent.Columns, func(c Column) bool { return c.Name == key.ReferenceColumns[i] })
		if source < 0 || destination < 0 || DuckDBScalarNativeType(child.Columns[source].Type) != DuckDBScalarNativeType(parent.Columns[destination].Type) {
			return false
		}
	}
	return true
}

func validDuckDBMigrationParents(d MigrationDraft) bool {
	targets := make(map[string]MigrationObject, len(d.Objects))
	for _, object := range d.Objects {
		targets[foldDuckDBIdentifier(object.Target.Table)] = object
	}
	for _, child := range d.Objects {
		for _, k := range child.Draft.Keys {
			if k.Kind != "foreign" {
				continue
			}
			if k.Reference == nil {
				return false
			}
			parent, inGroup := targets[foldDuckDBIdentifier(k.Reference.Table)]
			if inGroup && (!parent.Target.Create || parent.Target.Table != k.Reference.Table || !slices.Contains(child.After, parent.ID) ||
				!DuckDBMatchesPlannedKey(parent.Draft, child.Draft, k)) {
				return false
			}
		}
	}
	return true
}

func validDuckDBMigrationColumns(object MigrationObject) bool {
	extra := object.DuckDBAppendColumns
	if object.Target.Schema != "main" || len(extra) == 0 || len(extra) >= DuckDBAtomicMaxStatements {
		return false
	}
	if object.Target.Create {
		if !ValidDuckDBCreateDraft(object.Draft) || len(object.Draft.Columns)+len(extra) > DuckDBCreateMaxColumns {
			return false
		}
	} else if !ValidDuckDBColumnAppendDraft(object.Draft) {
		return false
	}
	names := make(map[string]bool)
	for _, column := range object.Draft.Columns {
		names[foldDuckDBIdentifier(column.Name)] = true
	}
	for _, column := range extra {
		name := foldDuckDBIdentifier(column.Name)
		if names[name] || !ValidDuckDBColumnAppendDraft(Draft{Columns: []Column{column}}) {
			return false
		}
		names[name] = true
	}
	return true
}

func ValidDuckDBAtomicCreateMigrationDraft(d MigrationDraft) bool {
	return duckDBAtomicOrder(d, false) != nil
}

func ValidDuckDBAtomicCreateAppendDraft(d MigrationDraft) bool {
	return duckDBAtomicOrder(d, true) != nil
}

// Preserve authored order among ready objects. Every after edge must refer
// to another object in this group, as checked by MigrationDraft.Valid.
func duckDBAtomicOrder(d MigrationDraft, withAppend bool) []int {
	if len(d.Objects) == 0 || len(d.Objects) > DuckDBAtomicCreateMaxTables || d.Repairs == nil || len(d.Repairs) != 0 || !d.Valid() {
		return nil
	}
	names := make(map[string]bool, len(d.Objects))
	hasAppend := false
	statements := len(d.Objects)
	for _, object := range d.Objects {
		statements += len(object.DuckDBAppendColumns)
		hasAppend = hasAppend || len(object.DuckDBAppendColumns) > 0
		name := foldDuckDBIdentifier(object.Target.Table)
		if object.Target.Schema != "main" || object.After == nil || names[name] {
			return nil
		}
		names[name] = true
		if object.Target.Create {
			if !ValidDuckDBCreateDraft(object.Draft) {
				return nil
			}
		} else {
			hasAppend = true
			if !withAppend || !ValidDuckDBColumnAppendDraft(object.Draft) {
				return nil
			}
		}
	}
	if withAppend != hasAppend || statements < 2 || statements > DuckDBAtomicMaxStatements || !validDuckDBMigrationParents(d) {
		return nil
	}
	done := make(map[string]bool, len(d.Objects))
	order := make([]int, 0, len(d.Objects))
	for len(order) < len(d.Objects) {
		next := slices.IndexFunc(d.Objects, func(object MigrationObject) bool {
			return !done[object.ID] && !slices.ContainsFunc(object.After, func(id string) bool { return !done[id] })
		})
		if next < 0 {
			return nil
		}
		order = append(order, next)
		done[d.Objects[next].ID] = true
	}
	return order
}

func foldDuckDBIdentifier(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, name)
}

func (r Request) ValidDuckDBAtomicCreateMigration(command string) bool {
	if command == "structure.load" {
		return r.ValidDuckDBCreate(command)
	}
	if r.Migration == nil || r != (Request{Migration: r.Migration}) || !r.Migration.Valid(command) {
		return false
	}
	switch command {
	case "structure.migration.preview":
		return ValidDuckDBAtomicCreateMigrationDraft(*r.Migration.Draft)
	case "structure.migration.reconcile":
		return r.Migration.DuckDBInspection != nil
	case "structure.migration.apply", "structure.migration.status", "structure.migration.close":
		return true
	default:
		return false
	}
}

func (r Request) ValidDuckDBAtomicCreateAppend(command string) bool {
	switch command {
	case "structure.load":
		return r.ValidDuckDBColumnAppend(command)
	case "structure.migration.preview":
		return r.Migration != nil && r == (Request{Migration: r.Migration}) && r.Migration.Valid(command) &&
			ValidDuckDBAtomicCreateAppendDraft(*r.Migration.Draft)
	}
	return false
}

func (s *MigrationStore) PreviewDuckDBAtomicCreate(ctx context.Context, a DuckDBAtomicCreateMigrationAdapter, draft MigrationDraft) (MigrationReply, error) {
	return s.previewDuckDBAtomicCreate(ctx, a, draft, false)
}

func (s *MigrationStore) PreviewDuckDBAtomicCreateAppend(ctx context.Context, a DuckDBAtomicCreateMigrationAdapter, draft MigrationDraft) (MigrationReply, error) {
	return s.previewDuckDBAtomicCreate(ctx, a, draft, true)
}

func (s *MigrationStore) previewDuckDBAtomicCreate(ctx context.Context, a DuckDBAtomicCreateMigrationAdapter, draft MigrationDraft, mixed bool) (MigrationReply, error) {
	s.plan = nil
	order := duckDBAtomicOrder(draft, mixed)
	if s.reconcile || order == nil {
		return s.Status(), ErrUnsupported
	}
	load := a.StructureLoadAtomicCreate
	var prepareColumns func(Baseline, []Column) (Prepared, error)
	if mixed {
		mixedAdapter, ok := a.(DuckDBAtomicCreateAppendMigrationAdapter)
		if !ok {
			return s.Status(), ErrUnsupported
		}
		load = mixedAdapter.StructureLoadAtomicCreateAppend
		prepareColumns = mixedAdapter.StructurePrepareAtomicColumns
	}
	// Decode into fresh slices so caller edits cannot change the approved graph.
	raw, err := json.Marshal(draft)
	draft = MigrationDraft{}
	if err != nil || json.Unmarshal(raw, &draft) != nil {
		return s.Status(), ErrInvalid
	}
	s.draft = &draft
	targets := make([]Target, len(draft.Objects))
	for i, index := range order {
		targets[i] = draft.Objects[index].Target
	}
	bases, err := load(ctx, targets)
	if err != nil {
		return s.Status(), err
	}
	if len(bases) != len(targets) {
		return s.Status(), ErrStale
	}
	risk := DuckDBAtomicCreateGroupRisk
	if mixed {
		risk = DuckDBAtomicCreateAppendGroupRisk
		if len(targets) == 2 && targets[0].Create != targets[1].Create &&
			len(draft.Objects[0].DuckDBAppendColumns)+len(draft.Objects[1].DuckDBAppendColumns) == 0 {
			risk = DuckDBAtomicCreateAppendRisk
		}
	} else if len(bases) == 2 {
		risk = DuckDBAtomicCreateMigrationRisk
	}
	p := &MigrationPlan{ID: Token(), Engine: "duckdb", DuckDBAtomicCreate: !mixed, DuckDBAtomicCreateAppend: mixed, Draft: draft, created: time.Now(),
		Risks: []string{risk}, Baselines: bases}
	if p.ID == "" {
		return s.Status(), ErrInvalid
	}
	expectations := make([]MigrationExpectation, 0, len(bases))
	identities := make(map[string]bool, len(bases))
	for i, index := range order {
		object := draft.Objects[index]
		base := &p.Baselines[i]
		if (!mixed && base.Scope != bases[0].Scope) || base.DuckDBCatalog != bases[0].DuckDBCatalog {
			return s.Status(), ErrStale
		}
		if base.Engine != "duckdb" || base.Target != object.Target || !ValidBaseline(*base) ||
			(!base.Target.Create && (!base.DuckDBColumnAppend || len(base.Columns) != 2)) {
			return s.Status(), ErrUnsupported
		}
		base.ID = Token()
		if base.ID == "" {
			return s.Status(), ErrInvalid
		}
		identity := base.NativeTargetID
		if base.Target.Create {
			identity = Fingerprint([]any{base.Scope, base.Target})
		}
		if identities[identity] {
			return s.Status(), ErrStale
		}
		identities[identity] = true
		expectations = append(expectations, MigrationExpectation{Target: base.Target, InitialFingerprint: base.Fingerprint,
			IdentityDigest: identity, AfterSteps: []string{}})
	}
	checkpoints := func(prior []string) []MigrationExpectation {
		copied := append([]MigrationExpectation{}, expectations...)
		for i := range copied {
			copied[i].AfterSteps = append([]string{}, prior...)
		}
		return copied
	}
	prior := []string{}
	parents := make(map[string]Draft)
	for i, index := range order {
		object := draft.Objects[index]
		base := p.Baselines[i]
		var prepared Prepared
		var err error
		if referenceAdapter, ok := a.(duckDBAtomicReferenceAdapter); ok && object.Target.Create && object.Draft.AuthoringVersion == 2 {
			prepared, err = referenceAdapter.StructurePrepareAtomicCreate(ctx, base, object.Draft, parents)
		} else {
			prepared, err = a.StructurePrepare(ctx, base, object.Draft)
		}
		if object.Target.Create {
			parents[object.Target.Table] = object.Draft
		}
		if err != nil {
			return s.Status(), err
		}
		kind := "create"
		if !base.Target.Create {
			kind = "add"
		}
		if len(prepared.SQL) != 1 || len(prepared.SQL[0]) == 0 || len(prepared.SQL[0]) > MaxSQLBytes ||
			len(prepared.Conditions) != 1 || prepared.Conditions[0].Operation.Kind != kind {
			return s.Status(), ErrUnsupported
		}
		if columns := object.DuckDBAppendColumns; len(columns) > 0 {
			extra, err := prepareColumns(base, columns)
			if err != nil || len(extra.SQL) != len(columns) || len(extra.Conditions) != len(columns) {
				return s.Status(), ErrUnsupported
			}
			for j, sql := range extra.SQL {
				op := extra.Conditions[j].Operation
				if len(sql) == 0 || len(sql) > MaxSQLBytes || op.Kind != "add" || op.Column == nil || *op.Column != columns[j] {
					return s.Status(), ErrUnsupported
				}
			}
			prepared.SQL = append(prepared.SQL, extra.SQL...)
			prepared.Conditions = append(prepared.Conditions, extra.Conditions...)
			prepared.Risks = append(prepared.Risks, DuckDBAtomicMigrationColumnsRisk)
			object.Draft.Columns = append(slices.Clone(object.Draft.Columns), columns...)
		}
		step := MigrationStep{ID: migrationStepID("object", object.ID), ObjectID: object.ID, Phase: "object",
			Target: object.Target, Draft: object.Draft, SQL: prepared.SQL, Before: checkpoints(prior),
			Risks: prepared.Risks, Atomic: true}
		prior = append(prior, step.ID)
		step.After = checkpoints(prior)
		step.Digest = Fingerprint([]any{step, prepared.Conditions})
		p.Steps = append(p.Steps, step)
		p.prepared = append(p.prepared, Plan{BaselineID: base.ID, Target: base.Target, SQL: prepared.SQL, Conditions: prepared.Conditions})
	}
	p.Digest = duckDBAtomicDigest(*p)
	s.plan = p
	return MigrationReply{Plan: p, Draft: s.draft}, nil
}

func duckDBAtomicDigest(plan MigrationPlan) string {
	plan.Digest = ""
	fingerprint := []any{plan, plan.prepared}
	for _, base := range plan.Baselines {
		fingerprint = append(fingerprint, base.Scope)
	}
	return Fingerprint(fingerprint)
}

func (s *MigrationStore) ApplyDuckDBAtomicCreate(ctx context.Context, a DuckDBAtomicCreateMigrationAdapter, apply Apply) (MigrationReply, error) {
	p, err := s.Resolve(apply)
	if err != nil || p.DuckDBAtomicCreate == p.DuckDBAtomicCreateAppend || duckDBAtomicDigest(*p) != apply.Digest {
		return s.Status(), ErrStale
	}
	execute := a.StructureApplyAtomicCreate
	if p.DuckDBAtomicCreateAppend {
		mixedAdapter, ok := a.(DuckDBAtomicCreateAppendMigrationAdapter)
		if !ok {
			return s.Status(), ErrUnsupported
		}
		execute = mixedAdapter.StructureApplyAtomicCreateAppend
	}
	s.plan = nil
	s.reconcile = true
	outcome := &MigrationOutcome{PlanID: apply.PlanID, ExecutionID: apply.ExecutionID,
		DuckDBAtomicCreate: p.DuckDBAtomicCreate, DuckDBAtomicCreateAppend: p.DuckDBAtomicCreateAppend,
		State: "failed", ReconciliationRequired: true, Steps: make([]MigrationStepOutcome, 0, len(p.Steps))}
	s.outcome = outcome
	bases := p.Baselines
	results := execute(ctx, bases, p.prepared)
	total := 0
	for _, step := range p.Steps {
		total += len(step.SQL)
	}
	if len(results) != total {
		results = slices.Repeat([]Execution{{State: "unknown", Message: "DuckDB could not confirm the aggregate result."}}, total)
	}
	known, unclear := true, false
	for _, result := range results {
		known = known && result.State == "applied"
		unclear = unclear || result.State == "unknown" || result.State == "applied"
	}
	if known {
		outcome.State = "applied"
	} else if unclear {
		outcome.State = "outcomeUnknown"
	} else if ctx.Err() != nil {
		outcome.State = "cancelled"
	}
	// The native receipt is per statement. Publish one final observation per
	// table, only when every statement and every table was verified.
	observed := known
	identities := make(map[string]bool, len(p.Steps))
	end := 0
	for i, step := range p.Steps {
		end += len(step.SQL)
		fresh := results[end-1].Observation
		if !observed || !exactDuckDBAtomicMigrationObservation(bases[i], fresh, step.Draft, p.prepared[i]) ||
			identities[fresh.NativeTargetID] {
			observed = false
			break
		}
		identities[fresh.NativeTargetID] = true
	}
	for _, step := range p.Steps {
		unit := MigrationStepOutcome{ID: step.ID, State: "notStarted"}
		group := results[:len(step.SQL)]
		results = results[len(group):]
		for _, result := range group {
			switch result.State {
			case "applied":
				unit.State = "applied"
				if !known {
					unit.State, result.State = "outcomeUnknown", "unknown"
				}
			case "unknown":
				unit.State = "outcomeUnknown"
			case "failed", "rolledBack":
				unit.State = "failed"
			default:
				result.State = "notStarted"
			}
			unit.Statements = append(unit.Statements, StepOutcome{State: result.State, Message: result.Message})
		}
		if observed {
			fresh := group[len(group)-1].Observation
			unit.Observed = []MigrationObservation{{Target: fresh.Target, Fingerprint: fresh.Fingerprint, IdentityDigest: fresh.NativeTargetID}}
		}
		outcome.Steps = append(outcome.Steps, unit)
	}
	return s.Status(), nil
}

func exactDuckDBAtomicMigrationObservation(base Baseline, fresh *Baseline, draft Draft, plan Plan) bool {
	expected := base.Target
	expected.Create = false
	if fresh == nil || fresh.Target != expected || fresh.Engine != "duckdb" || fresh.Scope != base.Scope ||
		fresh.DuckDBCatalog != base.DuckDBCatalog || fresh.DuckDBARTIndexCreate || fresh.DuckDBPayloadWiden {
		return false
	}
	if !base.Target.Create {
		if len(plan.Conditions) == 1 {
			return ValidBaseline(*fresh) && duckDBColumnAppendObserved(base, *fresh, plan)
		}
		return ValidDuckDBAtomicAppendObservation(base, *fresh, plan.Conditions)
	}
	return ValidBaseline(*fresh) && matchesDuckDBCreatedColumns(*fresh, draft)
}

// Multi-column observations remain private to the atomic adapter. Do not
// expand the regular single-column structure editor's accepted baseline.
func ValidDuckDBAtomicAppendObservation(base, fresh Baseline, conditions []Condition) bool {
	if !ValidBaseline(base) || !base.DuckDBColumnAppend || len(base.Columns) != 2 || len(conditions) == 0 ||
		len(conditions) > DuckDBAtomicMaxStatements || !IsDigest(fresh.Fingerprint) || fresh.Fingerprint == base.Fingerprint {
		return false
	}
	expected := base
	expected.ID = ""
	expected.Fingerprint = fresh.Fingerprint
	expected.Columns = slices.Clone(base.Columns)
	for _, condition := range conditions {
		column := condition.Operation.Column
		if condition.Operation.Kind != "add" || column == nil || !ValidDuckDBColumnAppendDraft(Draft{Columns: []Column{*column}}) {
			return false
		}
		for _, existing := range expected.Columns {
			if foldDuckDBIdentifier(column.Name) == foldDuckDBIdentifier(existing.Name) {
				return false
			}
		}
		expected.Columns = append(expected.Columns, ObservedColumn{Name: column.Name, NativeType: DuckDBScalarNativeType(column.Type), Nullable: true})
	}
	return reflect.DeepEqual(expected, fresh)
}
