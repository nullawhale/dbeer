package tableedit

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"time"
)

const DuckDBAtomicCreateMigrationRisk = "Both tables are created in one DuckDB transaction. A failed CREATE rolls back the group before COMMIT."

type DuckDBAtomicCreateMigrationAdapter interface {
	StructureLoadAtomicCreate(context.Context, [2]Target) ([2]Baseline, error)
	StructurePrepare(context.Context, Baseline, Draft) (Prepared, error)
	StructureApplyAtomicCreate(context.Context, [2]Baseline, [2]Plan) [2]Execution
}

func ValidDuckDBAtomicCreateMigrationDraft(d MigrationDraft) bool {
	if len(d.Objects) != 2 || d.Repairs == nil || len(d.Repairs) != 0 || !d.Valid() ||
		foldDuckDBMigrationName(d.Objects[0].Target.Table) == foldDuckDBMigrationName(d.Objects[1].Target.Table) {
		return false
	}
	for _, object := range d.Objects {
		if !object.Target.Create || object.Target.Schema != "main" || object.After == nil || len(object.After) != 0 ||
			!validDuckDBAtomicCreateColumns(object.Draft) {
			return false
		}
	}
	return true
}

func validDuckDBAtomicCreateColumns(d Draft) bool {
	if len(d.Columns) != 2 || len(d.Keys) != 1 || !reflect.DeepEqual(d, Draft{Columns: d.Columns, Keys: d.Keys}) ||
		foldDuckDBMigrationName(d.Columns[0].Name) == foldDuckDBMigrationName(d.Columns[1].Name) {
		return false
	}
	key := d.Keys[0]
	if len(key.Columns) != 1 || !reflect.DeepEqual(key, KeyEdit{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: key.Columns}) {
		return false
	}
	primary := false
	for _, c := range d.Columns {
		if c != (Column{Name: c.Name, Type: DataType{Kind: "bigint"}, Nullable: c.Nullable, Default: Default{Kind: "none"}}) ||
			c.Nullable == (c.Name == key.Columns[0]) {
			return false
		}
		primary = primary || c.Name == key.Columns[0]
	}
	return primary
}

func foldDuckDBMigrationName(name string) string {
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
	case "structure.migration.apply", "structure.migration.status", "structure.migration.close":
		return true
	default:
		return false
	}
}

func (s *MigrationStore) PreviewDuckDBAtomicCreate(ctx context.Context, a DuckDBAtomicCreateMigrationAdapter, draft MigrationDraft) (MigrationReply, error) {
	s.plan = nil
	if s.reconcile || !ValidDuckDBAtomicCreateMigrationDraft(draft) {
		return s.Status(), ErrUnsupported
	}
	raw, err := json.Marshal(draft)
	if err != nil || json.Unmarshal(raw, &draft) != nil {
		return s.Status(), ErrInvalid
	}
	s.draft = &draft
	bases, err := a.StructureLoadAtomicCreate(ctx, [2]Target{draft.Objects[0].Target, draft.Objects[1].Target})
	if err != nil {
		return s.Status(), err
	}
	if bases[0].Scope != bases[1].Scope || bases[0].DuckDBCatalog != bases[1].DuckDBCatalog {
		return s.Status(), ErrStale
	}
	p := &MigrationPlan{ID: Token(), Engine: "duckdb", DuckDBAtomicCreate: true, Draft: draft, created: time.Now(),
		Risks: []string{DuckDBAtomicCreateMigrationRisk}, Baselines: bases[:]}
	if p.ID == "" {
		return s.Status(), ErrInvalid
	}
	expectations := make([]MigrationExpectation, 0, 2)
	for i, object := range draft.Objects {
		base := &p.Baselines[i]
		if base.Engine != "duckdb" || base.Target != object.Target || !ValidBaseline(*base) {
			return s.Status(), ErrUnsupported
		}
		base.ID = Token()
		if base.ID == "" {
			return s.Status(), ErrInvalid
		}
		expectations = append(expectations, MigrationExpectation{Target: base.Target, InitialFingerprint: base.Fingerprint,
			IdentityDigest: Fingerprint([]any{base.Scope, base.Target}), AfterSteps: []string{}})
	}
	checkpoints := func(prior []string) []MigrationExpectation {
		copied := append([]MigrationExpectation{}, expectations...)
		for i := range copied {
			copied[i].AfterSteps = append([]string{}, prior...)
		}
		return copied
	}
	prior := []string{}
	for i, object := range draft.Objects {
		base := p.Baselines[i]
		prepared, err := a.StructurePrepare(ctx, base, object.Draft)
		if err != nil {
			return s.Status(), err
		}
		if len(prepared.SQL) != 1 || len(prepared.SQL[0]) == 0 || len(prepared.SQL[0]) > MaxSQLBytes ||
			len(prepared.Conditions) != 1 || prepared.Conditions[0].Operation.Kind != "create" {
			return s.Status(), ErrUnsupported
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
	p.Digest = Fingerprint([]any{p, p.prepared, bases[0].Scope, bases[1].Scope})
	s.plan = p
	return MigrationReply{Plan: p, Draft: s.draft}, nil
}

func (s *MigrationStore) ApplyDuckDBAtomicCreate(ctx context.Context, a DuckDBAtomicCreateMigrationAdapter, apply Apply) (MigrationReply, error) {
	p, err := s.Resolve(apply)
	if err != nil || !p.DuckDBAtomicCreate {
		return s.Status(), ErrStale
	}
	s.plan = nil
	s.reconcile = true
	outcome := &MigrationOutcome{PlanID: apply.PlanID, ExecutionID: apply.ExecutionID, DuckDBAtomicCreate: true,
		State: "failed", ReconciliationRequired: true, Steps: make([]MigrationStepOutcome, 0, 2)}
	s.outcome = outcome
	bases := [2]Baseline{p.Baselines[0], p.Baselines[1]}
	results := a.StructureApplyAtomicCreate(ctx, bases, [2]Plan{p.prepared[0], p.prepared[1]})
	known := results[0].State == "applied" && results[1].State == "applied"
	if known {
		outcome.State = "applied"
	} else if results[0].State == "unknown" || results[1].State == "unknown" ||
		results[0].State == "applied" || results[1].State == "applied" {
		outcome.State = "outcomeUnknown"
	} else if ctx.Err() != nil {
		outcome.State = "cancelled"
	}
	observed := known && exactDuckDBAtomicCreateObservation(bases[0], results[0].Observation, p.Draft.Objects[0].Draft) &&
		exactDuckDBAtomicCreateObservation(bases[1], results[1].Observation, p.Draft.Objects[1].Draft) &&
		results[0].Observation.NativeTargetID != results[1].Observation.NativeTargetID
	for i, result := range results {
		unit := MigrationStepOutcome{ID: p.Steps[i].ID, State: "notStarted"}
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
		if observed {
			fresh := result.Observation
			unit.Observed = []MigrationObservation{{Target: fresh.Target, Fingerprint: fresh.Fingerprint, IdentityDigest: fresh.NativeTargetID}}
		}
		unit.Statements = []StepOutcome{{State: result.State, Message: result.Message}}
		outcome.Steps = append(outcome.Steps, unit)
	}
	return s.Status(), nil
}

func exactDuckDBAtomicCreateObservation(base Baseline, fresh *Baseline, draft Draft) bool {
	expected := base.Target
	expected.Create = false
	if fresh == nil || fresh.Target != expected || fresh.Engine != "duckdb" || fresh.Scope != base.Scope ||
		fresh.DuckDBCatalog != base.DuckDBCatalog || fresh.DuckDBARTIndexCreate || fresh.DuckDBPayloadWiden ||
		!IsDigest(fresh.NativeTargetID) || !ValidBaseline(*fresh) || len(fresh.Columns) != 2 {
		return false
	}
	for i, c := range draft.Columns {
		if !reflect.DeepEqual(fresh.Columns[i], ObservedColumn{Name: c.Name, NativeType: "BIGINT", Nullable: c.Nullable}) {
			return false
		}
	}
	return reflect.DeepEqual(fresh.Keys[0].Columns, draft.Keys[0].Columns)
}
