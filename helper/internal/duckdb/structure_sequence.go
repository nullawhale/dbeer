//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"math"
	"reflect"
	"slices"
	"strings"

	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

type duckDBSequenceOwner struct{ *Session }

func (s *Session) SupportsReviewedSequenceCreate() bool {
	return ReconstructionAvailable() && s.managedSequenceCreate && s.SupportsReviewedChanges()
}

func (s duckDBSequenceOwner) StructureLoad(ctx context.Context, target tableedit.Target) (tableedit.Baseline, error) {
	if !s.SupportsReviewedSequenceCreate() {
		return tableedit.Baseline{}, tableedit.ErrUnsupported
	}
	base, err := s.loadDuckDBCreateTarget(ctx, target)
	if err != nil {
		return tableedit.Baseline{}, err
	}
	base.Limitations = []string{tableedit.DuckDBSequenceLimit}
	return base, nil
}

func (s duckDBSequenceOwner) sequenceMatches(ctx context.Context, base tableedit.Baseline, name string, created bool) bool {
	_, rows, err := s.catalogQuery(ctx, `SELECT sequence_name, start_value, last_value, increment_by, min_value, max_value, cycle, comment,
	    NOT temporary AND system.main.cardinality(tags)=0, database_oid, schema_oid, database_name
	    FROM system.main.duckdb_sequences() WHERE database_name=system.main.current_database() AND schema_name='main'
	    AND system.main.translate(sequence_name,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz')=? LIMIT 2`,
		name)
	if err != nil || !s.sameFile() {
		return false
	}
	if !created {
		return len(rows) == 0
	}
	if len(rows) != 1 || len(rows[0]) != 12 {
		return false
	}
	row := rows[0]
	database, dbOK := row[9].(int64)
	schema, schemaOK := row[10].(int64)
	return dbOK && schemaOK && (base.Scope == "" || row[11] == base.DuckDBCatalog &&
		s.duckDBCreateScope(base.DuckDBCatalog, database, schema) == base.Scope) &&
		row[0] == name && row[1] == int64(1) && row[2] == nil && row[3] == int64(1) && row[4] == int64(1) &&
		row[5] == int64(math.MaxInt64) && row[6] == false && row[7] == nil && row[8] == true
}

func sequenceCreateStatements(base tableedit.Baseline, draft tableedit.Draft) ([]string, error) {
	if !slices.Equal(base.Limitations, []string{tableedit.DuckDBSequenceLimit}) ||
		!tableedit.ValidDuckDBSequenceCreate(draft, base.Target) {
		return nil, tableedit.ErrUnsupported
	}
	seq := draft.DuckDBSequence
	name := catalogRelation{database: base.DuckDBCatalog}.name("main", seq.Name, true)
	create := "CREATE SEQUENCE " + name + " INCREMENT BY 1 MINVALUE 1 MAXVALUE 9223372036854775807 START 1 NO CYCLE;"
	table, err := duckDBCreateTableSQL(base, draft.WithoutDuckDBSequence(), seq, nil)
	if err != nil {
		return nil, err
	}
	return []string{create, table}, nil
}

func (s duckDBSequenceOwner) StructureRender(base tableedit.Baseline, draft tableedit.Draft) ([]string, []string, error) {
	prepared, err := s.StructurePrepare(context.Background(), base, draft)
	return prepared.SQL, prepared.Risks, err
}

func (s duckDBSequenceOwner) StructurePrepare(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	var empty tableedit.Prepared
	if !s.SupportsReviewedSequenceCreate() || !s.sameFile() {
		return empty, tableedit.ErrUnsupported
	}
	statements, err := sequenceCreateStatements(base, draft)
	if err != nil {
		return empty, err
	}
	seq := *draft.DuckDBSequence
	if !s.sequenceMatches(ctx, base, seq.Name, false) {
		return empty, tableedit.ErrStale
	}
	proof, err := s.duckDBCreateEvidence(ctx, base, draft.WithoutDuckDBSequence(), nil)
	if err != nil {
		return empty, err
	}
	// One atomic review and receipt. The native writer binds each generated
	// statement independently and never reparses the displayed SQL block.
	return tableedit.Prepared{SQL: []string{strings.Join(statements, "\n")}, Risks: []string{tableedit.DuckDBSequenceRisk},
		Conditions: []tableedit.Condition{{Operation: tableedit.Operation{Kind: "create"}, Columns: slices.Clone(draft.Columns),
			DuckDBCreate: proof, DuckDBSequence: &seq}}}, nil
}

func (s duckDBSequenceOwner) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{s.applySequence(ctx, base, plan, nil)}
}

func (s duckDBSequenceOwner) applySequence(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan,
	loseAck func(reviewedTxCommand) bool) tableedit.Execution {
	refused := tableedit.Execution{State: "notStarted", Message: "The selected file, sequence or table changed. Preview the pair again."}
	if !s.SupportsReviewedSequenceCreate() || !s.sameFile() || plan.Target != base.Target || plan.BaselineID != base.ID ||
		len(plan.Conditions) != 1 || len(plan.SQL) != 1 || !slices.Equal(plan.Risks, []string{tableedit.DuckDBSequenceRisk}) {
		return refused
	}
	draft, ok := tableedit.DuckDBSequenceIntent(plan.Conditions[0])
	if !ok {
		return refused
	}
	statements, err := sequenceCreateStatements(base, draft)
	if err != nil || strings.Join(statements, "\n") != plan.SQL[0] {
		return refused
	}
	return s.applyDuckDBCreatePair(ctx, s, base, draft, plan, statements, refused, loseAck)
}

func (s duckDBSequenceOwner) observePair(ctx context.Context, fresh tableedit.Baseline, draft tableedit.Draft) (tableedit.Baseline, bool) {
	identity, err := s.observeDuckDBCreateIdentity(ctx, fresh, draft)
	if err != nil || !s.sequenceMatches(ctx, fresh, draft.DuckDBSequence.Name, true) {
		return tableedit.Baseline{}, false
	}
	observation := duckDBCreatedObservation(fresh, draft, identity)
	observation.Columns = tableedit.DuckDBSequenceColumns(draft)
	observation.Limitations = []string{tableedit.DuckDBSequenceRisk}
	return observation, true
}

type duckDBCreatePair interface {
	StructureLoad(context.Context, tableedit.Target) (tableedit.Baseline, error)
	StructurePrepare(context.Context, tableedit.Baseline, tableedit.Draft) (tableedit.Prepared, error)
	observePair(context.Context, tableedit.Baseline, tableedit.Draft) (tableedit.Baseline, bool)
}

func (s *Session) applyDuckDBCreatePair(ctx context.Context, owner duckDBCreatePair, base tableedit.Baseline, draft tableedit.Draft, plan tableedit.Plan,
	statements []string, refused tableedit.Execution, loseAck func(reviewedTxCommand) bool) tableedit.Execution {
	release, err := s.reserveManagedWriter(ctx)
	if err != nil {
		return refused
	}
	defer release()
	tx := &reviewedTransaction{owner: s.conn, catalog: base.DuckDBCatalog, receipt: reviewedTxReceipt{State: reviewedTxArmed}, loseAck: loseAck}
	for _, statement := range statements {
		tx.plan = append(tx.plan, reviewedStatement{sql: statement, kind: db.StatementTypeCreate})
	}
	if err = tx.Begin(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	fresh, err := owner.StructureLoad(ctx, base.Target)
	if err != nil || fresh.Fingerprint != base.Fingerprint {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	prepared, err := owner.StructurePrepare(ctx, base, draft)
	if err != nil || !reflect.DeepEqual(prepared.Conditions, plan.Conditions) || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	failed := tableedit.Execution{State: "failed", Message: "DuckDB could not verify both reviewed objects."}
	for range statements {
		if !s.sameFile() || tx.ApplyNext(ctx) != nil {
			return s.finishDuckDBStructureTransaction(ctx, tx, failed)
		}
	}
	observation, matched := owner.observePair(ctx, fresh, draft)
	if !matched || !tableedit.ValidBaseline(observation) || !s.sameFile() || tx.Commit(ctx) != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, failed)
	}
	if !s.sameFile() {
		s.Close()
		return tableedit.Execution{State: "applied", Message: "DuckDB confirmed both objects on the original file. The selected path changed."}
	}
	return tableedit.Execution{State: "applied", Observation: &observation}
}
