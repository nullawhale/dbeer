//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"time"

	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

const duckDBCreateLimitation = "Create a persistent table in main with a BIGINT primary key and one nullable BIGINT value."

func (s *Session) SupportsReviewedStructureCreate() bool {
	return s.managedStructure && s.SupportsReviewedChanges()
}

func (s *Session) SupportsRetainedStructureStatus() bool {
	return s.managedStructure || s.managedARTIndexPurpose != "" || s.managedPayloadWiden || s.managedAtomicCreate || s.managedColumnAppend
}

func (s *Session) StructureLoad(ctx context.Context, target tableedit.Target) (tableedit.Baseline, error) {
	var empty tableedit.Baseline
	if !s.supportsDuckDBCreateReview() || !s.sameFile() || !target.Valid() || target.Schema != "main" || !target.Create || target.Reconcile {
		return empty, tableedit.ErrUnsupported
	}
	_, rows, err := s.catalogQuery(ctx, visibleCatalogRelations+` SELECT system.main.current_database(), v.database_oid, v.oid,
		EXISTS (SELECT 1 FROM visible_relations r WHERE r.database_oid = v.database_oid AND r.schema_oid = v.oid
		  AND system.main.translate(r.name,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz') = ?)
		FROM visible_schemas v WHERE v.schema_name = 'main'`, foldCatalogIdentifier(target.Table))
	if err != nil {
		return empty, err
	}
	if len(rows) != 1 || len(rows[0]) != 4 || rows[0][1] == nil || rows[0][2] == nil || rows[0][3] != false || !s.sameFile() {
		return empty, tableedit.ErrStale
	}
	catalog, ok := rows[0][0].(string)
	if !ok || !validReviewedChangeName(catalog) || strings.ContainsRune(catalog, 0) || foldCatalogIdentifier(catalog) == "temp" || foldCatalogIdentifier(catalog) == "system" {
		return empty, tableedit.ErrUnsupported
	}
	scope := tableedit.Fingerprint([]any{s.managedChangesIdentity, s.identity.device, s.identity.inode, rows[0][:3]})
	return tableedit.Baseline{Target: target, Engine: "duckdb", Scope: scope,
		Fingerprint: tableedit.Fingerprint([]any{scope, target}), DuckDBCatalog: catalog,
		Columns: []tableedit.ObservedColumn{}, Keys: []tableedit.Key{}, Indexes: []tableedit.Index{}, Limitations: []string{duckDBCreateLimitation}}, nil
}

func (s *Session) StructureRender(base tableedit.Baseline, draft tableedit.Draft) ([]string, []string, error) {
	prepared, err := s.StructurePrepare(context.Background(), base, draft)
	return prepared.SQL, prepared.Risks, err
}

func (s *Session) StructurePrepare(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	var prepared tableedit.Prepared
	if err := ctx.Err(); err != nil {
		return prepared, err
	}
	if !s.supportsDuckDBCreateReview() {
		return prepared, tableedit.ErrUnsupported
	}
	sql, _, err := duckDBCreateSQL(base, draft)
	if err != nil {
		return prepared, err
	}
	key := draft.Keys[0]
	key.Columns = slices.Clone(key.Columns)
	return tableedit.Prepared{SQL: []string{sql}, Risks: []string{duckDBCreateLimitation}, Conditions: []tableedit.Condition{{
		Operation: tableedit.Operation{Kind: "create", Key: &key}, Columns: slices.Clone(draft.Columns),
	}}}, nil
}

func duckDBCreateSQL(base tableedit.Baseline, draft tableedit.Draft) (sql string, primary int, err error) {
	if !base.Target.Create || base.Engine != "duckdb" || !tableedit.ValidBaseline(base) ||
		len(draft.Columns) != 2 || len(draft.Keys) != 1 ||
		!reflect.DeepEqual(draft, tableedit.Draft{Columns: draft.Columns, Keys: draft.Keys}) ||
		!draft.Valid() || foldCatalogIdentifier(draft.Columns[0].Name) == foldCatalogIdentifier(draft.Columns[1].Name) {
		return "", 0, tableedit.ErrUnsupported
	}
	key := draft.Keys[0]
	if key.Action != "add" || key.Kind != "primary" || key.Name != "PRIMARY" || len(key.Columns) != 1 {
		return "", 0, tableedit.ErrUnsupported
	}
	primary = -1
	var columns []string
	for i, column := range draft.Columns {
		if column != (tableedit.Column{Name: column.Name, Type: tableedit.DataType{Kind: "bigint"}, Nullable: column.Nullable, Default: tableedit.Default{Kind: "none"}}) ||
			column.Nullable == (column.Name == key.Columns[0]) {
			return "", 0, tableedit.ErrUnsupported
		}
		definition := quoteCatalogIdentifier(column.Name) + " BIGINT"
		if column.Name == key.Columns[0] {
			primary = i
			definition += " NOT NULL"
		}
		columns = append(columns, definition)
	}
	if primary < 0 {
		return "", 0, tableedit.ErrUnsupported
	}
	columns = append(columns, "PRIMARY KEY ("+quoteCatalogIdentifier(key.Columns[0])+")")
	target := catalogRelation{database: base.DuckDBCatalog}.name(base.Target.Schema, base.Target.Table, true)
	return "CREATE TABLE " + target + " (" + strings.Join(columns, ", ") + ");", primary, nil
}

func (s *Session) StructureApply(context.Context, tableedit.Baseline, []string) tableedit.Execution {
	return tableedit.Execution{State: "notStarted", Message: "Review a typed DuckDB create plan on the original owner."}
}

func (s *Session) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{s.applyDuckDBCreate(ctx, base, plan, nil)}
}

func (s *Session) applyDuckDBCreate(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan, loseAck func(reviewedTxCommand) bool) tableedit.Execution {
	refused := tableedit.Execution{State: "notStarted", Message: "The reviewed DuckDB table or its selected file changed. Load and review again."}
	if !s.SupportsReviewedStructureCreate() || !s.sameFile() || plan.Target != base.Target ||
		len(plan.SQL) != 1 || len(plan.Conditions) != 1 || plan.Conditions[0].Operation.Kind != "create" || plan.Conditions[0].Operation.Key == nil {
		return refused
	}
	condition := plan.Conditions[0]
	draft := tableedit.Draft{Columns: condition.Columns, Keys: []tableedit.KeyEdit{*condition.Operation.Key}}
	sql, primary, err := duckDBCreateSQL(base, draft)
	if err != nil || sql != plan.SQL[0] {
		return refused
	}
	tx := &reviewedTransaction{owner: s.conn, catalog: base.DuckDBCatalog, plan: []reviewedStatement{{sql: sql, kind: db.StatementTypeCreate}},
		receipt: reviewedTxReceipt{State: reviewedTxArmed}, loseAck: loseAck}
	if err = tx.Begin(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	fresh, err := s.StructureLoad(ctx, base.Target)
	if err != nil || fresh.Fingerprint != base.Fingerprint || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	if err = tx.ApplyNext(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB refused the reviewed CREATE TABLE."})
	}
	proof, err := s.reviewedChangeTable(ctx, base.Target.Schema, base.Target.Table)
	if err != nil || proof.target.Catalog != base.DuckDBCatalog || proof.key != primary || proof.columns != [2]string{draft.Columns[0].Name, draft.Columns[1].Name} || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "The created DuckDB table did not match the reviewed definition."})
	}
	observation := fresh
	observation.Target.Create = false
	observation.NativeTargetID = proof.identity
	observation.Fingerprint = tableedit.Fingerprint([]any{fresh.Scope, observation.Target, proof.identity})
	for _, c := range draft.Columns {
		observation.Columns = append(observation.Columns, tableedit.ObservedColumn{Name: c.Name, NativeType: "BIGINT", Nullable: c.Nullable})
	}
	observation.Keys = []tableedit.Key{{Name: "PRIMARY", Kind: "primary", Columns: []string{proof.columns[primary]}}}
	if !tableedit.ValidBaseline(observation) || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	if err = tx.Commit(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB could not confirm CREATE TABLE."})
	}
	if !s.sameFile() {
		s.Close()
		return tableedit.Execution{State: "applied", Message: "DuckDB confirmed creation on the original file. The selected path changed."}
	}
	return tableedit.Execution{State: "applied", Observation: &observation}
}

func (s *Session) finishDuckDBStructureTransaction(ctx context.Context, tx *reviewedTransaction, result tableedit.Execution) tableedit.Execution {
	receipt := tx.Status()
	if receipt.State == reviewedTxActive || receipt.State == reviewedTxRollbackOnly {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if err := tx.Rollback(cleanup); err != nil {
			s.Close()
			return tableedit.Execution{State: "unknown", Message: "DuckDB did not confirm rollback on the original owner."}
		}
		if result.State != "notStarted" {
			result.State = "rolledBack"
		}
	}
	if receipt.RetireOwner {
		s.Close()
	}
	if receipt.State == reviewedTxUnknown {
		return tableedit.Execution{State: "unknown", Message: "DuckDB did not confirm the outcome on the original owner."}
	}
	return result
}
