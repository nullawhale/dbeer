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
const duckDBTypedCreateRisk = "Create a persistent table in main with an ordered scalar primary key and nullable scalar columns without defaults."

func (s *Session) SupportsReviewedStructureCreate() bool {
	return s.managedStructure && s.SupportsReviewedChanges()
}

func (s *Session) SupportsRetainedStructureStatus() bool {
	return s.managedStructure || s.managedARTIndexPurpose != "" || s.managedPayloadWiden || s.managedAtomicCreate ||
		s.managedColumnAppend || s.managedColumnRename || s.managedReconstruction || s.managedTableActions || s.managedSequenceCreate || s.managedEnumCreate
}

func (s *Session) StructureLoad(ctx context.Context, target tableedit.Target) (tableedit.Baseline, error) {
	if !target.Create && s.SupportsReviewedAtomicCreateAppend() {
		return s.loadDuckDBColumnAppend(ctx, target)
	}
	if !s.supportsDuckDBCreateReview() {
		return tableedit.Baseline{}, tableedit.ErrUnsupported
	}
	return s.loadDuckDBCreateTarget(ctx, target)
}

func (s *Session) loadDuckDBCreateTarget(ctx context.Context, target tableedit.Target) (tableedit.Baseline, error) {
	var empty tableedit.Baseline
	if !s.sameFile() || !target.Valid() || target.Schema != "main" || !target.Create || target.Reconcile {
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
	databaseOID, hasDatabase := rows[0][1].(int64)
	schemaOID, hasSchema := rows[0][2].(int64)
	if !ok || !hasDatabase || !hasSchema || !validReviewedChangeName(catalog) || strings.ContainsRune(catalog, 0) || foldCatalogIdentifier(catalog) == "temp" || foldCatalogIdentifier(catalog) == "system" {
		return empty, tableedit.ErrUnsupported
	}
	scope := s.duckDBCreateScope(catalog, databaseOID, schemaOID)
	return tableedit.Baseline{Target: target, Engine: "duckdb", Scope: scope,
		Fingerprint: tableedit.Fingerprint([]any{scope, target}), DuckDBCatalog: catalog,
		Columns: []tableedit.ObservedColumn{}, Keys: []tableedit.Key{}, Indexes: []tableedit.Index{}, Limitations: []string{duckDBCreateLimitation}}, nil
}

func (s *Session) duckDBCreateScope(catalog string, databaseOID, schemaOID int64) string {
	return tableedit.Fingerprint([]any{s.managedChangesIdentity, s.identity.device, s.identity.inode,
		[]any{catalog, databaseOID, schemaOID}})
}

func (s *Session) StructureRender(base tableedit.Baseline, draft tableedit.Draft) ([]string, []string, error) {
	prepared, err := s.StructurePrepare(context.Background(), base, draft)
	return prepared.SQL, prepared.Risks, err
}

func (s *Session) StructurePrepare(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	return s.structurePrepareCreate(ctx, base, draft, nil)
}

func (s *Session) StructurePrepareAtomicCreate(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft, parents map[string]tableedit.Draft) (tableedit.Prepared, error) {
	if !s.SupportsReviewedAtomicCreateMigration() || !base.Target.Create {
		return tableedit.Prepared{}, tableedit.ErrUnsupported
	}
	return s.structurePrepareCreate(ctx, base, draft, parents)
}

func (s *Session) structurePrepareCreate(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft, parents map[string]tableedit.Draft) (tableedit.Prepared, error) {
	var prepared tableedit.Prepared
	if err := ctx.Err(); err != nil {
		return prepared, err
	}
	if base.DuckDBColumnAppend && s.SupportsReviewedAtomicCreateAppend() {
		return prepareDuckDBColumnAppend(base, draft)
	}
	legacy := tableedit.ValidDuckDBLegacyCreateDraft(draft)
	if !s.supportsDuckDBCreateReview() {
		return prepared, tableedit.ErrUnsupported
	}
	sql, err := duckDBCreateSQL(base, draft)
	if err != nil {
		return prepared, err
	}
	if draft.AuthoringVersion == 2 {
		proof, err := s.duckDBCreateEvidence(ctx, base, draft, parents)
		if err != nil {
			return prepared, err
		}
		return tableedit.Prepared{SQL: []string{sql}, Risks: []string{tableedit.DuckDBCreateConstraintsRisk}, Conditions: []tableedit.Condition{{
			Operation: tableedit.Operation{Kind: "create"}, Columns: slices.Clone(draft.Columns), DuckDBCreate: proof,
		}}}, nil
	}
	key := draft.Keys[0]
	key.Columns = slices.Clone(key.Columns)
	risk := duckDBTypedCreateRisk
	if legacy {
		risk = duckDBCreateLimitation
	}
	return tableedit.Prepared{SQL: []string{sql}, Risks: []string{risk}, Conditions: []tableedit.Condition{{
		Operation: tableedit.Operation{Kind: "create", Key: &key}, Columns: slices.Clone(draft.Columns),
	}}}, nil
}

func appendDuckDBConstraints(definitions []string, keys []tableedit.Key) []string {
	for _, key := range keys {
		switch key.Kind {
		case "primary":
			definitions = append(definitions, "PRIMARY KEY "+logicalKeySQL(key.Columns))
		case "unique":
			definitions = append(definitions, "UNIQUE "+logicalKeySQL(key.Columns))
		case "foreign":
			definitions = append(definitions, "FOREIGN KEY "+logicalKeySQL(key.Columns)+" REFERENCES "+
				quoteCatalogIdentifier(key.Reference.Table)+" "+logicalKeySQL(key.ReferenceColumns))
		}
	}
	return definitions
}

func (s *Session) duckDBCreateEvidence(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft, parents map[string]tableedit.Draft) (*tableedit.DuckDBCreateEvidence, error) {
	if !tableedit.ValidDuckDBCreateConstraints(draft, base.Target) {
		return nil, tableedit.ErrUnsupported
	}
	base.Columns = tableedit.DuckDBCreateColumns(draft)
	proof := &tableedit.DuckDBCreateEvidence{Keys: slices.Clone(draft.Keys)}
	for i, k := range draft.Keys {
		proof.Keys[i].Columns = slices.Clone(k.Columns)
		if k.Kind != "foreign" {
			continue
		}
		reference := *k.Reference
		proof.Keys[i].Reference = &reference
		proof.Keys[i].ReferenceColumns = slices.Clone(k.ReferenceColumns)
		if parent, planned := parents[reference.Table]; planned {
			if !tableedit.DuckDBMatchesPlannedKey(parent, draft, k) {
				return nil, errReconstructionParent
			}
			proof.ParentIDs = append(proof.ParentIDs, tableedit.Fingerprint([]any{"planned-parent-v1", base.Scope, reference, parent}))
			continue
		}
		id := (duckDBReconstructionOwner{s}).reconstructionParentProof(ctx, base, k)
		if id == "" {
			return nil, errReconstructionParent
		}
		proof.ParentIDs = append(proof.ParentIDs, id)
	}
	return proof, nil
}

func (s *Session) matchesDuckDBCreateEvidence(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft, proof *tableedit.DuckDBCreateEvidence, parents map[string]tableedit.Draft) bool {
	if draft.AuthoringVersion != 2 {
		return proof == nil
	}
	current, err := s.duckDBCreateEvidence(ctx, base, draft, parents)
	return err == nil && reflect.DeepEqual(current, proof)
}

func duckDBCreateSQL(base tableedit.Baseline, draft tableedit.Draft) (string, error) {
	return duckDBCreateTableSQL(base, draft, nil, nil)
}

func duckDBCreateTableSQL(base tableedit.Baseline, draft tableedit.Draft, sequence *tableedit.DuckDBSequence, enum *tableedit.DuckDBEnum) (string, error) {
	if !tableedit.ValidDuckDBCreateDraft(draft) || !base.Target.Create || base.Engine != "duckdb" || !tableedit.ValidBaseline(base) {
		return "", tableedit.ErrUnsupported
	}
	columns := make([]string, 0, len(draft.Columns)+1)
	for _, column := range draft.Columns {
		definition, ok := tableedit.DuckDBColumnDefinition(column, draft.Columns)
		if !ok {
			return "", tableedit.ErrUnsupported
		}
		if sequence != nil && sequence.Column == column.Name {
			definition += " DEFAULT " + sequence.Expression()
		}
		columns = append(columns, definition)
	}
	if draft.AuthoringVersion == 2 && !tableedit.ValidDuckDBCreateConstraints(draft, base.Target) {
		return "", tableedit.ErrUnsupported
	}
	if enum != nil {
		if sequence != nil || !enum.Valid() {
			return "", tableedit.ErrUnsupported
		}
		name := catalogRelation{database: base.DuckDBCatalog}.name("main", enum.Name, true)
		columns = append(columns, quoteCatalogIdentifier(enum.Column)+" "+name)
	}
	columns = appendDuckDBConstraints(columns, tableedit.DuckDBCreateKeys(draft))
	target := catalogRelation{database: base.DuckDBCatalog}.name(base.Target.Schema, base.Target.Table, true)
	return "CREATE TABLE " + target + " (" + strings.Join(columns, ", ") + ");", nil
}

func (s *Session) StructureApply(context.Context, tableedit.Baseline, []string) tableedit.Execution {
	return tableedit.Execution{State: "notStarted", Message: "Review a typed DuckDB create plan on the original owner."}
}

func (s *Session) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{s.applyDuckDBCreate(ctx, base, plan, nil)}
}

func (s *Session) applyDuckDBCreate(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan, loseAck func(reviewedTxCommand) bool) tableedit.Execution {
	refused := tableedit.Execution{State: "notStarted", Message: "The reviewed DuckDB table or its selected file changed. Load and review again."}
	if !s.SupportsReviewedStructureCreate() || !s.sameFile() || plan.Target != base.Target || plan.BaselineID != base.ID ||
		len(plan.SQL) != 1 || len(plan.Conditions) != 1 {
		return refused
	}
	condition := plan.Conditions[0]
	draft, ok := tableedit.DuckDBCreateIntent(condition)
	if !ok || draft.AuthoringVersion == 2 && !slices.Equal(plan.Risks, []string{tableedit.DuckDBCreateConstraintsRisk}) {
		return refused
	}
	sql, err := duckDBCreateSQL(base, draft)
	if err != nil || sql != plan.SQL[0] {
		return refused
	}
	release, err := s.reserveManagedWriter(ctx)
	if err != nil {
		return refused
	}
	defer release()
	tx := &reviewedTransaction{owner: s.conn, catalog: base.DuckDBCatalog, plan: []reviewedStatement{{sql: sql, kind: db.StatementTypeCreate}},
		receipt: reviewedTxReceipt{State: reviewedTxArmed}, loseAck: loseAck}
	if err = tx.Begin(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	fresh, err := s.StructureLoad(ctx, base.Target)
	if err != nil || fresh.Fingerprint != base.Fingerprint || !s.matchesDuckDBCreateEvidence(ctx, base, draft, condition.DuckDBCreate, nil) || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	if err = tx.ApplyNext(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "DuckDB refused the reviewed CREATE TABLE."})
	}
	identity, err := s.observeDuckDBCreateIdentity(ctx, base, draft)
	if err != nil || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, tableedit.Execution{State: "failed", Message: "The created DuckDB table did not match the reviewed definition."})
	}
	observation := duckDBCreatedObservation(fresh, draft, identity)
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

func (s *Session) observeDuckDBCreateIdentity(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft) (string, error) {
	var proof reviewedChangeTable
	var err error
	if draft.AuthoringVersion == 2 {
		expected := draft.Columns
		if seq := draft.DuckDBSequence; seq != nil {
			if !s.SupportsReviewedSequenceCreate() || !tableedit.ValidDuckDBSequenceCreate(draft, base.Target) {
				return "", tableedit.ErrStale
			}
			expected = slices.Clone(expected)
			for i := range expected {
				if expected[i].Name == seq.Column {
					expected[i].Default = tableedit.Default{Kind: "duckdbSequence", Value: &seq.Name}
				}
			}
		}
		proof, err = s.readTypedDefinition(ctx, base.Target.Schema, base.Target.Table, reviewedCreateDefinition, false, expected)
		if err == nil {
			var secondary []tableedit.Key
			secondary, err = (duckDBReconstructionOwner{s}).reconstructionKeys(ctx, &proof)
			expected := tableedit.DuckDBCreateKeys(draft)
			if len(expected) > 0 && expected[0].Kind == "primary" {
				expected = expected[1:]
			}
			if err != nil || !slices.EqualFunc(secondary, expected, func(a, b tableedit.Key) bool { return reflect.DeepEqual(a, b) }) {
				return "", tableedit.ErrStale
			}
		}
	} else if tableedit.ValidDuckDBLegacyCreateDraft(draft) {
		proof, err = s.reviewedChangeTable(ctx, base.Target.Schema, base.Target.Table)
	} else {
		proof, err = s.observeTypedChangeTable(ctx, base.Target.Schema, base.Target.Table, "")
	}
	if err != nil || proof.target.Catalog != base.DuckDBCatalog {
		return "", tableedit.ErrStale
	}
	scope := s.duckDBCreateScope(proof.target.Catalog, proof.databaseOID, proof.schemaOID)
	columns := proof.gridColumns()
	if scope != base.Scope || len(columns) != len(draft.Columns) {
		return "", tableedit.ErrStale
	}
	keyOrder := make(map[string]int)
	if len(draft.Keys) > 0 && draft.Keys[0].Kind == "primary" {
		for i, k := range draft.Keys[0].Columns {
			keyOrder[k] = i + 1
		}
	}
	for i, column := range draft.Columns {
		expected := reviewedGridColumn{name: column.Name, nativeType: tableedit.DuckDBScalarNativeType(column.Type),
			nullable: column.Nullable, primaryKey: keyOrder[column.Name]}
		if columns[i] != expected {
			return "", tableedit.ErrStale
		}
	}
	qualified := catalogRelation{database: base.DuckDBCatalog}.name(base.Target.Schema, base.Target.Table, true)
	_, populated, err := s.catalogQuery(ctx, "SELECT 1::BIGINT FROM "+qualified+" LIMIT 1")
	if err != nil || len(populated) != 0 {
		return "", tableedit.ErrStale
	}
	return proof.identity, nil
}

func duckDBCreatedObservation(base tableedit.Baseline, draft tableedit.Draft, identity string) tableedit.Baseline {
	observed := base
	observed.Target.Create = false
	observed.NativeTargetID = identity
	observed.Fingerprint = tableedit.Fingerprint([]any{base.Scope, observed.Target, identity})
	observed.Columns = tableedit.DuckDBCreateColumns(draft)
	observed.Keys = tableedit.DuckDBCreateKeys(draft)
	if draft.AuthoringVersion == 2 {
		observed.Limitations = []string{tableedit.DuckDBCreateConstraintsRisk}
	}
	return observed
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
