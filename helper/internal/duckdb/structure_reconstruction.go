//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"dbeer/helper/internal/duckscalar"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

const reviewedReconstructionRows = 1000
const reviewedReconstructionBytes = 8 << 20

// A complete bounded multiset can prove a table copy even when the source
// lacks a key. Row editing still requires its own independent key evidence.
const reviewedReconstructionTarget = reviewedRelationTarget + reviewedTargetConstraints + `, primary_column AS (
    SELECT constraint_column_indexes AS ordinals FROM target_constraints WHERE constraint_type = 'PRIMARY KEY'
    UNION ALL SELECT []::BIGINT[] FROM target WHERE NOT has_primary_key
)`

// Decline same-name incoming references throughout the database, even when the
// engine would distinguish the other schema. Reconstruction cannot retarget dependencies.
const reviewedReconstructionDependencies = reviewedNoFileDDLDependencies + reviewedNoReconstructionReferences

const reviewedNoReconstructionReferences = `
	  AND NOT EXISTS (SELECT 1 FROM system.main.duckdb_constraints() k
	                  WHERE k.database_oid = t.database_oid AND k.constraint_type = 'FOREIGN KEY'
	                    AND system.main.lower(k.referenced_table) = system.main.lower(t.name))`

type duckDBReconstructionOwner struct{ *Session }

type reviewedReconstructionState struct {
	table       reviewedChangeTable
	rows        uint64
	digest      string
	secondary   []tableedit.Key
	definitions []tableedit.ObservedColumn
	indexes     []tableedit.Index
	views       []tableedit.DuckDBReconstructionView
	viewIDs     []int64
	comments    *tableedit.DuckDBComments
}

func (s *Session) SupportsDuckDBReconstruction() bool {
	return ReconstructionAvailable() && s.SupportsReviewedChanges() && !s.SupportsRetainedStructureStatus() && !s.transferSourceVerified
}

func (s *Session) SupportsReviewedReconstruction() bool {
	return ReconstructionAvailable() && s.managedReconstruction && s.SupportsReviewedChanges()
}

func (s duckDBReconstructionOwner) StructureLoad(ctx context.Context, target tableedit.Target) (tableedit.Baseline, error) {
	if !s.SupportsReviewedReconstruction() || !target.Valid() || target.Create || target.Reconcile || target.Schema != "main" {
		return tableedit.Baseline{}, tableedit.ErrUnsupported
	}
	state, err := s.readReconstruction(ctx, target, nil, nil)
	if err != nil {
		return tableedit.Baseline{}, err
	}
	return s.reconstructionBaseline(target, state), nil
}

func (s duckDBReconstructionOwner) reconstructionBaseline(target tableedit.Target, state reviewedReconstructionState) tableedit.Baseline {
	table := state.table
	scope := tableedit.Fingerprint([]any{"duckdb-reconstruction-scope-v1", s.managedChangesIdentity,
		s.identity.device, s.identity.inode, table.databaseOID, table.schemaOID, target})
	baseline := tableedit.Baseline{Target: target, Engine: "duckdb", Scope: scope, DuckDBReconstruction: true,
		DuckDBCatalog: table.target.Catalog, Fingerprint: tableedit.Fingerprint([]any{scope, table.identity, state.digest}),
		NativeTargetID: tableedit.Fingerprint([]any{scope, table.tableOID}),
		Indexes:        state.indexes, DuckDBViews: state.views, DuckDBComments: state.comments, Columns: state.definitions, Limitations: []string{tableedit.DuckDBReconstructionLimitation}}
	columns, key := table.gridColumns(), make([]string, table.typedCount)
	keyCount := 0
	for _, column := range columns {
		if column.primaryKey > 0 {
			key[column.primaryKey-1] = column.name
			keyCount++
		}
	}
	if keyCount > 0 {
		baseline.Keys = []tableedit.Key{{Name: "PRIMARY", Kind: "primary", Columns: key[:keyCount]}}
	} else {
		baseline.Keys = []tableedit.Key{}
		baseline.Limitations = []string{tableedit.DuckDBKeylessReconstructionLimitation}
	}
	baseline.Keys = append(baseline.Keys, state.secondary...)
	return baseline
}

func (s duckDBReconstructionOwner) observeReconstruction(ctx context.Context, schema, tableName string,
	projection []tableReadColumn, backfill *tableedit.DuckDBBackfill) (reviewedReconstructionState, error) {
	var state reviewedReconstructionState
	if !(s.SupportsReviewedReconstruction() || s.SupportsReviewedTableActions()) || !s.sameFile() {
		return state, tableedit.ErrUnsupported
	}
	_, raw, err := s.catalogQuery(ctx, definedGridColumns, schema, tableName)
	if err != nil {
		return state, err
	}
	definitions, valid := storedGridDefinition(raw)
	if !valid {
		return state, tableedit.ErrUnsupported
	}
	shape := reviewedDefinedShape + reviewedReconstructionDependencies
	if s.SupportsReviewedReconstruction() {
		shape = reviewedDefinedShape + reviewedNoExternalDDL + reviewedNoReconstructionReferences
	}
	table, err := s.readTypedDefinition(ctx, schema, tableName, shape, false, definitions, "CONSTRAINT", "DEFERRABLE", "INITIALLY")
	if err != nil {
		return state, err
	}
	art, _, err := s.readARTInventory(ctx, table, true)
	if err != nil {
		return state, err
	}
	comments, err := s.reconstructionComments(ctx, table)
	if err != nil {
		return state, err
	}
	table.identity = tableedit.Fingerprint([]any{"duckdb-reconstruction-metadata-v1", table.identity, art.indexes, art.identities, comments})
	var views []tableedit.DuckDBReconstructionView
	var viewIDs []int64
	if s.SupportsReviewedReconstruction() {
		views, viewIDs, err = s.reconstructionViewEvidence(ctx)
		if err != nil {
			return state, err
		}
		if len(views) > 0 {
			table.identity = tableedit.Fingerprint([]any{"duckdb-reconstruction-views-v1", table.identity, views, state.viewIDs})
		}
	}
	keys, err := s.reconstructionKeys(ctx, &table)
	if err != nil {
		return state, err
	}
	if projection == nil {
		if backfill != nil {
			return state, tableedit.ErrUnsupported
		}
		for _, column := range table.gridColumns() {
			projection = append(projection, tableReadColumn{name: column.name, nativeType: column.nativeType})
		}
	}
	readColumns := projection
	sourceIndex := -1
	if backfill != nil {
		if backfill.Source != "" {
			sourceIndex = slices.IndexFunc(projection, func(column tableReadColumn) bool {
				return column.name == backfill.Source && column.nativeType == tableedit.DuckDBScalarNativeType(backfill.Column.Type)
			})
			if sourceIndex < 0 {
				return state, tableedit.ErrUnsupported
			}
		}
		readColumns = append(slices.Clone(projection), tableReadColumn{
			name: backfill.Column.Name, nativeType: tableedit.DuckDBScalarNativeType(backfill.Column.Type)})
	}
	query := tableReadSQL(catalogRelation{database: table.target.Catalog}, schema, tableName, readColumns) +
		" LIMIT " + strconv.Itoa(reviewedReconstructionRows+1)
	state, err = s.reconstructionRows(ctx, table, query, readColumns, backfill, sourceIndex)
	state.secondary = keys
	state.indexes = art.indexes
	state.views = views
	state.viewIDs = viewIDs
	state.comments = comments
	state.definitions = tableedit.DuckDBCreateColumns(tableedit.Draft{Columns: definitions})
	return state, err
}

func (s duckDBReconstructionOwner) reconstructionRows(ctx context.Context, table reviewedChangeTable, query string,
	readColumns []tableReadColumn, backfill *tableedit.DuckDBBackfill, sourceIndex int) (reviewedReconstructionState, error) {
	var rows []string
	bytes := 0
	err := s.readTableRows(ctx, query, readColumns, func(row []protocol.NativeValue) error {
		if backfill != nil {
			value := row[len(readColumns)-1]
			if sourceIndex >= 0 && row[sourceIndex].Kind != "null" {
				if !reflect.DeepEqual(row[sourceIndex], value) {
					return tableedit.ErrStale
				}
			} else if !reconstructionBackfillMatches(*backfill, value) {
				return tableedit.ErrStale
			}
			raw, err := json.Marshal(value)
			if err != nil {
				return err
			}
			bytes += len(raw) + 1
			row = row[:len(readColumns)-1]
		}
		raw, err := json.Marshal(row)
		if err != nil {
			return err
		}
		bytes += len(raw)
		if len(rows) >= reviewedReconstructionRows || bytes > reviewedReconstructionBytes {
			return tableedit.ErrUnsupported
		}
		rows = append(rows, string(raw))
		return nil
	})
	if err != nil {
		return reviewedReconstructionState{}, err
	}
	// Same projected order, and the native result retains exact scalar kinds and bytes.
	slices.Sort(rows)
	return reviewedReconstructionState{table: table, rows: uint64(len(rows)), digest: tableedit.Fingerprint(rows)}, nil
}

func (s duckDBReconstructionOwner) readReconstruction(ctx context.Context, target tableedit.Target,
	projection []tableReadColumn, backfill *tableedit.DuckDBBackfill) (reviewedReconstructionState, error) {
	var state reviewedReconstructionState
	var err error
	result := s.withReadOnlyTransaction(ctx, protocol.Command{}, func() protocol.Response {
		state, err = s.observeReconstruction(ctx, target.Schema, target.Table, projection, backfill)
		if err != nil {
			return protocol.Response{Type: "error"}
		}
		return protocol.Response{Type: "query.result"}
	})
	if err != nil {
		return reviewedReconstructionState{}, err
	}
	if result.Type != "query.result" || ctx.Err() != nil || !s.sameFile() {
		return reviewedReconstructionState{}, tableedit.ErrStale
	}
	return state, nil
}

func (s duckDBReconstructionOwner) reconstructionStageAbsent(ctx context.Context, schema, stage string) bool {
	_, rows, err := s.catalogQuery(ctx, visibleCatalogRelations+`
		SELECT 1::BIGINT FROM visible_relations
		WHERE schema_name = ? AND system.main.translate(name,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz') = ? LIMIT 1`,
		schema, foldCatalogIdentifier(stage))
	return err == nil && len(rows) == 0
}

func reconstructionSelection(edits *tableedit.DuckDBColumnProjection, alias bool) string {
	names := make([]string, 0, len(edits.Columns))
	for i, c := range edits.Columns {
		if !alias && c.DuckDBGeneratedExpression != nil {
			continue
		}
		source := edits.Sources[i]
		expression := quoteCatalogIdentifier(source)
		if source == "" {
			literal := "NULL"
			if c.DefaultExpression != nil {
				literal = *c.DefaultExpression
			}
			expression = "CAST(" + literal + " AS " + c.NativeType + ")"
		} else if edits.Casts[i] {
			expression = "CAST(" + expression + " AS " + c.NativeType + ")"
		}
		if alias {
			expression += " AS " + quoteCatalogIdentifier(c.Name)
		}
		names = append(names, expression)
	}
	return strings.Join(names, ", ")
}

func duckDBReconstructionStatements(base tableedit.Baseline, columns []tableedit.ObservedColumn, stage string,
	keys []tableedit.Key, backfill *tableedit.DuckDBBackfill, edits *tableedit.DuckDBColumnProjection) []reviewedStatement {
	relation := catalogRelation{database: base.DuckDBCatalog}
	source := relation.name(base.Target.Schema, base.Target.Table, true)
	staged := relation.name(base.Target.Schema, stage, true)
	indexes, comments, valid := tableedit.DuckDBProjectedMetadata(base, columns, edits)
	if !valid {
		return nil
	}
	names, definitions := make([]string, 0, len(columns)), make([]string, 0, len(columns)+1)
	for _, column := range columns {
		name := quoteCatalogIdentifier(column.Name)
		definition := name + " " + column.NativeType
		if column.DuckDBGeneratedExpression != nil {
			definition += " GENERATED ALWAYS AS (" + *column.DuckDBGeneratedExpression + ") VIRTUAL"
		} else {
			names = append(names, name)
			if !column.Nullable {
				definition += " NOT NULL"
			}
			if column.DefaultExpression != nil {
				definition += " DEFAULT " + *column.DefaultExpression
			}
		}
		definitions = append(definitions, definition)
	}
	if len(names) == 0 {
		return nil
	}
	definitions = appendDuckDBConstraints(definitions, keys)
	projection := strings.Join(names, ", ")
	selection := projection
	if edits != nil {
		selection = reconstructionSelection(edits, false)
	}
	if backfill != nil {
		names[len(names)-1] = backfill.Expression()
		selection = strings.Join(names, ", ")
	}
	statements := []reviewedStatement{
		{sql: "CREATE TABLE " + staged + " (" + strings.Join(definitions, ", ") + ");", kind: db.StatementTypeCreate},
		{sql: "INSERT INTO " + staged + " (" + projection + ") SELECT " + selection + " FROM " + source + ";", kind: db.StatementTypeInsert},
		{sql: "DROP TABLE " + source + " RESTRICT;", kind: db.StatementTypeDrop},
		{sql: "ALTER TABLE " + staged + " RENAME TO " + quoteCatalogIdentifier(base.Target.Table) + ";", kind: db.StatementTypeAlter},
	}
	return append(statements, reconstructionMetadataStatements(source, columns, indexes, comments)...)
}

func reconstructionSQL(statements []reviewedStatement) string {
	sql := make([]string, len(statements))
	for i, statement := range statements {
		sql[i] = statement.sql
	}
	return strings.Join(sql, "\n")
}

func (s duckDBReconstructionOwner) StructureRender(base tableedit.Baseline, draft tableedit.Draft) ([]string, []string, error) {
	prepared, err := s.StructurePrepare(context.Background(), base, draft)
	return prepared.SQL, prepared.Risks, err
}

func (s duckDBReconstructionOwner) StructurePrepare(ctx context.Context, base tableedit.Baseline, draft tableedit.Draft) (tableedit.Prepared, error) {
	columns, err := tableedit.DuckDBReconstructionColumns(base, draft)
	stage := tableedit.DuckDBReconstructionStage(base.ID)
	if err != nil || stage == "" || !s.SupportsReviewedReconstruction() {
		return tableedit.Prepared{}, tableedit.ErrUnsupported
	}
	fresh, err := s.readReconstruction(ctx, base.Target, nil, nil)
	if err != nil || s.reconstructionBaseline(base.Target, fresh).Fingerprint != base.Fingerprint ||
		!s.reconstructionStageAbsent(ctx, base.Target.Schema, stage) {
		return tableedit.Prepared{}, tableedit.ErrStale
	}
	order := make([]string, len(columns))
	for i, column := range columns {
		order[i] = column.Name
	}
	edit := tableedit.DuckDBReconstructionKey(draft)
	keys := tableedit.DuckDBReconstructionKeys(base, edit)
	backfill := tableedit.DuckDBReconstructionBackfill(draft)
	edits := tableedit.DuckDBReconstructionEdits(draft)
	var selected *tableedit.DuckDBColumnProjection
	if edits != nil {
		selected, err = edits.Project(base)
		if err != nil {
			return tableedit.Prepared{}, err
		}
		keys = selected.Keys
	}
	var conditions []tableedit.Condition
	if edit != nil {
		parentProof := base.NativeTargetID
		if edit.Kind == "foreign" && edit.Action != "drop" {
			parentProof = s.reconstructionParentProof(ctx, base, *edit)
		}
		if parentProof == "" {
			return tableedit.Prepared{}, errReconstructionParent
		}
		conditions = []tableedit.Condition{{NativeTargetID: parentProof, Operation: tableedit.Operation{Kind: tableedit.DuckDBReconstructionKeyOperation(*edit), Key: edit}}}
	}
	statements := duckDBReconstructionStatements(base, columns, stage, keys, backfill, selected)
	if len(statements) < 4 {
		return tableedit.Prepared{}, tableedit.ErrUnsupported
	}
	return tableedit.Prepared{
		SQL:        []string{reconstructionSQL(statements)},
		Risks:      tableedit.DuckDBReconstructionRisks(draft),
		Conditions: conditions,
		Reconstruction: &tableedit.Reconstruction{Method: "duckdbReconstruction", TemporaryTable: stage,
			ColumnOrder: order, AdvancedDataProof: fresh.digest, DuckDBBackfill: backfill, DuckDBEdits: edits},
	}, nil
}

func (s duckDBReconstructionOwner) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{s.applyReconstruction(ctx, base, plan, nil)}
}

func (s duckDBReconstructionOwner) applyReconstruction(ctx context.Context, base tableedit.Baseline,
	plan tableedit.Plan, loseAck func(reviewedTxCommand) bool) tableedit.Execution {
	refused := tableedit.Execution{State: "notStarted", Message: "The reviewed DuckDB table, values or staging name changed. Load and review again."}
	reconstruction := plan.Reconstruction
	stage := tableedit.DuckDBReconstructionStage(base.ID)
	if !s.SupportsReviewedReconstruction() || !plan.Destructive || plan.BaselineID != base.ID || plan.Target != base.Target ||
		stage == "" || len(plan.SQL) != 1 || reconstruction == nil || reconstruction.Method != "duckdbReconstruction" ||
		reconstruction.TemporaryTable != stage {
		return refused
	}
	order := reconstruction.ColumnOrder
	if slices.EqualFunc(base.Columns, order, func(column tableedit.ObservedColumn, name string) bool { return column.Name == name }) {
		order = nil
	}
	draft := tableedit.Draft{AuthoringVersion: 5, AllowDestructive: true, Reconstruct: true, ColumnOrder: order}
	var selected *tableedit.DuckDBColumnProjection
	if edits := reconstruction.DuckDBEdits; edits != nil {
		if reconstruction.DuckDBBackfill != nil || len(plan.Conditions) != 0 {
			return refused
		}
		var err error
		selected, err = edits.Project(base)
		if err != nil {
			return refused
		}
		draft = edits.Draft()
	}
	backfill := reconstruction.DuckDBBackfill
	if backfill != nil {
		if len(plan.Conditions) != 0 {
			return refused
		}
		draft = backfill.Draft()
	}
	var edit *tableedit.KeyEdit
	var parentProof string
	if len(plan.Conditions) != 0 {
		if len(plan.Conditions) != 1 || order != nil {
			return refused
		}
		condition := plan.Conditions[0]
		if condition.Operation.Key == nil || condition.Operation.Kind != tableedit.DuckDBReconstructionKeyOperation(*condition.Operation.Key) || !tableedit.IsDigest(condition.NativeTargetID) {
			return refused
		}
		draft = tableedit.Draft{AllowDestructive: true, Keys: []tableedit.KeyEdit{*condition.Operation.Key}}
		edit, parentProof = tableedit.DuckDBReconstructionKey(draft), condition.NativeTargetID
		if edit == nil || (edit.Kind != "foreign" || edit.Action == "drop") && parentProof != base.NativeTargetID {
			return refused
		}
	}
	columns, err := tableedit.DuckDBReconstructionColumns(base, draft)
	if err != nil || !slices.EqualFunc(columns, reconstruction.ColumnOrder, func(column tableedit.ObservedColumn, name string) bool {
		return column.Name == name
	}) {
		return refused
	}
	keys := tableedit.DuckDBReconstructionKeys(base, edit)
	if selected != nil {
		keys = selected.Keys
	}
	statements := duckDBReconstructionStatements(base, columns, stage, keys, backfill, selected)
	if len(statements) < 4 || reconstructionSQL(statements) != plan.SQL[0] || !slices.Equal(plan.Risks, tableedit.DuckDBReconstructionRisks(draft)) {
		return refused
	}

	validateParent := edit != nil && edit.Kind == "foreign" && edit.Action != "drop"
	release, err := s.reserveManagedWriter(ctx)
	if err != nil {
		return refused
	}
	defer release()
	tx := &reviewedTransaction{owner: s.conn, catalog: base.DuckDBCatalog, plan: statements,
		receipt: reviewedTxReceipt{State: reviewedTxArmed}, loseAck: loseAck}
	failed := tableedit.Execution{State: "failed", Message: "DuckDB could not verify and commit the reviewed table reconstruction."}
	if err := tx.Begin(ctx); err != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	projection := make([]tableReadColumn, len(base.Columns))
	for i, column := range base.Columns {
		projection[i] = tableReadColumn{name: column.Name, nativeType: column.NativeType}
	}
	fresh, err := s.observeReconstruction(ctx, base.Target.Schema, base.Target.Table, projection, nil)
	if err != nil || fresh.digest != reconstruction.AdvancedDataProof ||
		s.reconstructionBaseline(base.Target, fresh).Fingerprint != base.Fingerprint ||
		!s.reconstructionStageAbsent(ctx, base.Target.Schema, stage) ||
		validateParent && s.reconstructionParentProof(ctx, base, *edit) != parentProof || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, refused)
	}
	if selected != nil {
		// Evaluate typed expressions only after proving the reviewed source.
		// Compare every staged and final row with this independent SELECT.
		projection = make([]tableReadColumn, len(columns))
		for i, col := range columns {
			projection[i] = tableReadColumn{name: col.Name, nativeType: col.NativeType}
		}
		source := catalogRelation{database: base.DuckDBCatalog}.name(base.Target.Schema, base.Target.Table, true)
		query := "SELECT " + reconstructionSelection(selected, true) + " FROM " + source + " LIMIT " + strconv.Itoa(reviewedReconstructionRows+1)
		projected, err := s.reconstructionRows(ctx, fresh.table, query, projection, nil, -1)
		if err != nil || projected.rows != fresh.rows || !s.sameFile() {
			failed.Message = "DuckDB could not verify the projected columns. Check the target range, precision and size."
			return s.finishDuckDBStructureTransaction(ctx, tx, failed)
		}
		fresh = projected
	}
	statements[1].expectedRows = &fresh.rows
	if tx.ApplyNext(ctx) != nil || !s.sameFile() || tx.ApplyNext(ctx) != nil {
		if selected != nil && slices.Contains(plan.Risks, tableedit.DuckDBRequireColumnRisk) {
			failed.Message = "DuckDB could not copy the reviewed rows. Check the new NOT NULL constraints."
		}
		if validateParent {
			failed.Message = "DuckDB could not create the foreign key and copy the reviewed rows. Verify that the referenced key exists for each non-NULL value."
		}
		return s.finishDuckDBStructureTransaction(ctx, tx, failed)
	}
	staged, err := s.observeReconstruction(ctx, base.Target.Schema, stage, projection, backfill)
	if err != nil || !s.matchesReconstruction(base, columns, keys, fresh, staged) || len(staged.indexes) != 0 || staged.comments != nil || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, failed)
	}
	for range statements[2:] {
		if !s.sameFile() || tx.ApplyNext(ctx) != nil {
			return s.finishDuckDBStructureTransaction(ctx, tx, failed)
		}
	}
	final, err := s.observeReconstruction(ctx, base.Target.Schema, base.Target.Table, projection, backfill)
	if err != nil || !s.matchesReconstruction(base, columns, keys, fresh, final) || !expectedReconstructionMetadata(base, columns, selected, final) ||
		!s.reconstructionStageAbsent(ctx, base.Target.Schema, stage) || !s.sameFile() {
		return s.finishDuckDBStructureTransaction(ctx, tx, failed)
	}
	// Copy verification uses the old projection and checks any backfill
	// separately. The persisted observation must match a fresh StructureLoad
	// of the full table in its new physical order.
	if order != nil && selected == nil {
		complete, err := s.observeReconstruction(ctx, base.Target.Schema, base.Target.Table, nil, nil)
		if err != nil || complete.table != final.table || complete.rows != final.rows || !s.sameFile() {
			return s.finishDuckDBStructureTransaction(ctx, tx, failed)
		}
		final = complete
	}
	observation := s.reconstructionBaseline(base.Target, final)
	if !tableedit.ValidBaseline(observation) || observation.NativeTargetID == base.NativeTargetID {
		return s.finishDuckDBStructureTransaction(ctx, tx, failed)
	}
	if tx.Commit(ctx) != nil {
		return s.finishDuckDBStructureTransaction(ctx, tx, failed)
	}
	if s.sameFile() {
		current, err := s.readReconstruction(ctx, base.Target, nil, nil)
		if err == nil && reflect.DeepEqual(current, final) && s.sameFile() {
			return tableedit.Execution{State: "applied", Observation: &observation}
		}
	}
	if s.conn.Ptr != nil && !s.sameFile() {
		s.Close()
	}
	return tableedit.Execution{State: "applied", Message: "DuckDB confirmed the table reconstruction. Inspect the current table separately."}
}

func reconstructionBackfillMatches(backfill tableedit.DuckDBBackfill, value protocol.NativeValue) bool {
	kind := "decimal"
	switch backfill.Column.Type.Kind {
	case "integer", "bigint":
		kind = "integer"
	case "boolean":
		kind = "boolean"
	case "text":
		kind = "text"
	case "blob":
		kind = "binary"
	default:
		if native := duckscalar.NativeType(backfill.Column.Type.Kind); native != "" {
			kind = duckscalar.ValueKind(native)
		}
	}
	return value.Kind == kind && value.Value != nil && *value.Value == backfill.Value
}

func (s duckDBReconstructionOwner) matchesReconstruction(base tableedit.Baseline, columns []tableedit.ObservedColumn, keys []tableedit.Key,
	before, after reviewedReconstructionState) bool {
	observed := s.reconstructionBaseline(base.Target, after)
	return observed.Scope == base.Scope && observed.DuckDBCatalog == base.DuckDBCatalog &&
		before.table.tableOID != after.table.tableOID && before.rows == after.rows && before.digest == after.digest &&
		slices.Equal(before.viewIDs, after.viewIDs) && reflect.DeepEqual(before.views, after.views) &&
		reflect.DeepEqual(observed.Columns, columns) && reflect.DeepEqual(observed.Keys, keys)
}
