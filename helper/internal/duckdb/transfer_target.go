//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"dbeer/helper/internal/adapter"
	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

// It is only opened by the transfer job router. Ordinary and structure
// sessions do not implement the transfer destination interface.
type transferTarget struct{ *Session }

func OpenTransferTarget(ctx context.Context, settings protocol.Connection, readOnly bool) (adapter.Session, error) {
	if !settings.Valid() || settings.DatabaseEngine() != "duckdb" || !settings.DuckDB.ReviewedWrites ||
		settings.DuckDBFileIdentity != nil || settings.SessionPurpose != "" || settings.Policy == nil || settings.Policy.ReadOnly {
		return nil, dt.ErrInvalid
	}
	// Opening a writable DuckDB database may replay and checkpoint a WAL.
	// A stale transfer must refuse that file before asking DuckDB to open it.
	path, identity, err := inspectFile(settings.DuckDB.Path)
	if err != nil || !cleanTransferFile(path) {
		return nil, dt.ErrChanged
	}
	local, policy := *settings.DuckDB, *settings.Policy
	local.ReviewedWrites, policy.ReadOnly = !readOnly, readOnly
	settings.DuckDB, settings.Policy = &local, &policy
	physical, err := openSelectedFile(ctx, settings, true)
	if err != nil {
		return nil, err
	}
	session := physical.(*Session)
	if session.identity != identity || session.resolved != path || !cleanTransferFile(path) {
		session.Close()
		return nil, dt.ErrChanged
	}
	session.transferSourceVerified = false
	return &transferTarget{Session: session}, nil
}

func cleanTransferFile(path string) bool {
	for _, extension := range []string{backupWAL, backupCheckpoint} {
		rev, err := transferRevision(path+extension, true)
		if err != nil || rev != (transferFileRevision{}) {
			return false
		}
	}
	return true
}

type transferTargetDefinition struct {
	relation catalogRelation
	create   string
	insert   string
	shape    []tableReadColumn
}

func makeTransferTarget(catalog, schema, table string, columns []protocol.TransferColumn) (transferTargetDefinition, error) {
	return makeTransferDefinition(catalog, schema, table, columns, nil)
}

func makeTransferDefinition(catalog, schema, table string, columns []protocol.TransferColumn, existingTypes []string) (transferTargetDefinition, error) {
	var output transferTargetDefinition
	foldedCatalog := foldCatalogIdentifier(catalog)
	if schema != "main" || !validTransferName(catalog) || !validTransferName(table) ||
		foldedCatalog == "temp" || foldedCatalog == "system" ||
		len(columns) == 0 || len(columns) > protocol.MaxDuckDBTransferTargetColumns ||
		existingTypes != nil && len(existingTypes) != len(columns) {
		return output, dt.ErrInvalid
	}
	names := make([]string, len(columns))
	parts, arguments := make([]string, len(columns)), make([]string, len(columns))
	seen := make(map[string]bool, len(columns))
	output.shape = make([]tableReadColumn, len(columns))
	for i, column := range columns {
		folded := foldCatalogIdentifier(column.Name)
		if !column.ValidDuckDBTarget() || !validTransferName(column.Name) || seen[folded] {
			return output, dt.ErrInvalid
		}
		seen[folded] = true
		nativeType := column.DuckDBNativeType()
		if existingTypes != nil && existingTypes[i] != nativeType {
			if nativeType != "BIGINT" || existingTypes[i] != "INTEGER" {
				return output, dt.ErrInvalid
			}
			nativeType = "INTEGER"
		}
		names[i] = quoteCatalogIdentifier(column.Name)
		parts[i] = names[i] + " " + nativeType
		if !column.Nullable {
			parts[i] += " NOT NULL"
		}
		arguments[i] = "CAST(? AS " + nativeType + ")"
		if column.Type == "binary" {
			arguments[i] = "system.main.from_base64(CAST(? AS VARCHAR))"
		}
		output.shape[i] = tableReadColumn{column.Name, nativeType}
	}
	output.relation = catalogRelation{database: catalog}
	name := output.relation.name(schema, table, true)
	if existingTypes == nil {
		output.create = "CREATE TABLE " + name + " (" + strings.Join(parts, ", ") + ");"
	}
	output.insert = "INSERT INTO " + name + " (" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(arguments, ", ") + ");"
	return output, nil
}

func (s *transferTarget) preflight(ctx context.Context, schema, table string, columns []protocol.TransferColumn) (transferTargetDefinition, string, error) {
	var definition transferTargetDefinition
	if s.conn.Ptr == nil || dt.DuckDBTransferDestination(ctx) != "" && !s.plainTransferPairTypes(ctx) {
		return definition, "", dt.ErrInvalid
	}
	main, wal, err := s.transferRevision()
	if err != nil || wal != (transferFileRevision{}) {
		return definition, "", dt.ErrChanged
	}
	_, facts, err := s.catalogQuery(ctx, visibleCatalogRelations+`
		SELECT system.main.current_database(), EXISTS(
		    SELECT 1 FROM visible_relations r
		    WHERE r.schema_oid = v.oid AND r.database_oid = v.database_oid
		      AND system.main.translate(r.name,'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz') = ?)
		FROM visible_schemas v WHERE v.schema_name = ?`, foldCatalogIdentifier(table), schema)
	if err != nil {
		return definition, "", err
	}
	if len(facts) != 1 || len(facts[0]) != 2 {
		return definition, "", dt.ErrInvalid
	}
	if facts[0][1] == true {
		return definition, "", dt.ErrExists
	}
	catalog, ok := facts[0][0].(string)
	if !ok || facts[0][1] != false {
		return definition, "", dt.ErrInvalid
	}
	definition, err = makeTransferTarget(catalog, schema, table, columns)
	if err != nil {
		return definition, "", err
	}
	after, afterWAL, err := s.transferRevision()
	if err != nil || after != main || afterWAL != wal {
		return definition, "", dt.ErrChanged
	}
	identity := dt.Digest([]any{"duckdb-transfer-target-v1", main, catalog, schema, table})
	return definition, identity, nil
}

func (s *transferTarget) TransferPreview(ctx context.Context, schema, table string, columns []protocol.TransferColumn) (string, string, error) {
	if s.managedWrites {
		return "", "", dt.ErrInvalid
	}
	definition, identity, err := s.preflight(ctx, schema, table, columns)
	return definition.create, identity, err
}

func collectTransferTarget(ctx context.Context, columns []protocol.TransferColumn, read dt.RowReader) ([][]protocol.CellValue, []string, error) {
	if read == nil {
		return nil, nil, dt.ErrInvalid
	}
	var rows [][]protocol.CellValue
	var witnesses []string
	var bytes int
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		row, err := read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		if len(rows) >= protocol.MaxTransferInputRows {
			return nil, nil, dt.ErrDuckDBTargetLimit
		}
		if len(row) != len(columns) {
			return nil, nil, dt.ErrInvalid
		}
		mapped := make([]protocol.CellValue, len(columns))
		for i, cell := range row {
			normalized, err := dt.Normalize(cell, columns[i], "duckdb")
			if err != nil {
				return nil, nil, err
			}
			mapped[i] = normalized
		}
		encoded, err := json.Marshal(mapped)
		if err != nil {
			return nil, nil, err
		}
		bytes += len(encoded)
		if bytes > protocol.MaxDuckDBTransferTargetBytes {
			return nil, nil, dt.ErrDuckDBTargetLimit
		}
		rows = append(rows, mapped)
		witnesses = append(witnesses, string(encoded))
	}
	slices.Sort(witnesses)
	return rows, witnesses, nil
}

func (s *transferTarget) applyRows(ctx context.Context, definition transferTargetDefinition, rows [][]protocol.CellValue, progress func(int64)) error {
	var statement db.PreparedStatement
	stop := interruptRawRead(ctx, s.conn)
	defer func() { stop(); db.DestroyPrepare(&statement) }()
	if db.Prepare(s.conn, definition.insert, &statement) != db.StateSuccess || db.PreparedStatementType(statement) != db.StatementTypeInsert ||
		db.NParams(statement) != db.IdxT(len(definition.shape)) {
		return dt.ErrInvalid
	}
	for i, row := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		for j, cell := range row {
			index := db.IdxT(j + 1)
			var state db.State
			if cell.Kind == "null" {
				state = db.BindNull(statement, index)
			} else if native := definition.shape[j].nativeType; native == "FLOAT" || native == "DOUBLE" {
				bits, err := strconv.ParseUint(*cell.Value, 16, 64)
				if err != nil {
					return dt.ErrInvalid
				}
				if native == "FLOAT" {
					state = db.BindFloat(statement, index, math.Float32frombits(uint32(bits)))
				} else {
					state = db.BindDouble(statement, index, math.Float64frombits(bits))
				}
			} else {
				state = db.BindVarcharLength(statement, index, *cell.Value, db.IdxT(len(*cell.Value)))
			}
			if state != db.StateSuccess {
				return dt.ErrInvalid
			}
		}
		var result db.Result
		state := db.ExecutePrepared(statement, &result)
		exact := state == db.StateSuccess && db.ResultReturnType(result) == db.ResultTypeChangedRows && db.RowsChanged(&result) == 1
		db.DestroyResult(&result)
		if !exact {
			return dt.ErrInvalid
		}
		if progress != nil && (i+1)%1000 == 0 {
			progress(int64(i + 1))
		}
	}
	return ctx.Err()
}

func (s *transferTarget) verifyRows(ctx context.Context, definition transferTargetDefinition, schema, table string, columns []protocol.TransferColumn, expected []string) error {
	_, observed, err := s.catalogQuery(ctx, transferColumns, schema, table)
	if err != nil || len(observed) != len(columns) {
		return dt.ErrChanged
	}
	for index, column := range columns {
		if len(observed[index]) != 12 || observed[index][0] != definition.relation.database || observed[index][2] != schema || observed[index][4] != table ||
			observed[index][7] != column.Name || observed[index][9] != definition.shape[index].nativeType ||
			observed[index][10] != column.Nullable || observed[index][11] != false {
			return dt.ErrChanged
		}
	}
	result := make([]string, 0, len(expected))
	err = s.captureTransferRows(ctx, schema, table, observed, columns, func(cells []protocol.CellValue) error {
		if len(result) >= len(expected) {
			return dt.ErrChanged
		}
		for i, cell := range cells {
			exact, err := dt.Normalize(cell, columns[i], "duckdb")
			if err != nil {
				return err
			}
			cells[i] = exact
		}
		encoded, err := json.Marshal(cells)
		if err == nil {
			result = append(result, string(encoded))
		}
		return err
	})
	if err != nil {
		return err
	}
	slices.Sort(result)
	if !slices.Equal(result, expected) {
		return dt.ErrChanged
	}
	return nil
}

func (s *transferTarget) TransferApply(ctx context.Context, schema, table, identity string, columns []protocol.TransferColumn, read dt.RowReader, progress func(int64)) (dt.Result, error) {
	return s.applyTransfer(ctx, schema, table, identity, columns, read, progress, nil)
}

func (s *transferTarget) applyTransfer(ctx context.Context, schema, table, identity string, columns []protocol.TransferColumn, read dt.RowReader,
	progress func(int64), loseAck func(reviewedTxCommand) bool) (output dt.Result, err error) {
	return s.applyTransferPlan(ctx, schema, table, identity, columns, read, progress, false, loseAck)
}

func (s *transferTarget) applyTransferPlan(ctx context.Context, schema, table, identity string, columns []protocol.TransferColumn, read dt.RowReader,
	progress func(int64), appendRows bool, loseAck func(reviewedTxCommand) bool) (output dt.Result, err error) {
	if !s.managedWrites {
		return output, dt.ErrInvalid
	}
	var definition transferTargetDefinition
	if !appendRows {
		var actual string
		definition, actual, err = s.preflight(ctx, schema, table, columns)
		if err != nil {
			return output, err
		}
		if actual != identity {
			return output, dt.ErrChanged
		}
	}
	rows, expected, err := collectTransferTarget(ctx, columns, read)
	if err != nil {
		return output, err
	}
	release, err := s.reserveManagedWriter(ctx)
	if err != nil {
		if err == errReviewedChangeSource {
			return output, dt.ErrChanged
		}
		return output, err
	}
	defer release()
	var before transferAppendState
	if appendRows {
		if len(rows) == 0 || len(identity) != 64 {
			return output, dt.ErrInvalid
		}
		// Resolve the catalog for the transaction owner. The entire table is
		// captured and compared inside the transaction, before the first INSERT.
		meta, err := s.appendCatalog(ctx, schema, table)
		if err := ctx.Err(); err != nil {
			return output, err
		}
		if err != nil || !meta.target.Matches(columns) {
			return output, dt.ErrAppendChanged
		}
		definition = meta.definition
	}
	tx := &reviewedTransaction{owner: s.conn, catalog: definition.relation.database,
		receipt: reviewedTxReceipt{State: reviewedTxArmed}, loseAck: loseAck}
	if !appendRows {
		tx.plan = []reviewedStatement{{sql: definition.create, kind: db.StatementTypeCreate}}
	}
	defer func() {
		receipt := tx.Status()
		if receipt.State == reviewedTxActive || receipt.State == reviewedTxRollbackOnly {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if tx.Rollback(cleanup) != nil {
				s.Close()
			}
		}
		if receipt.RetireOwner {
			s.Close()
		}
		output.OutcomeUnknown = receipt.State == reviewedTxUnknown && receipt.Commit.Dispatched
	}()
	if err = tx.Begin(ctx); err != nil {
		return output, err
	}
	if appendRows {
		before, err = s.appendSnapshot(ctx, schema, table)
		if err := ctx.Err(); err != nil {
			return output, err
		}
		if err != nil || before.target.Digest != identity || !before.target.Matches(columns) || before.definition.insert != definition.insert {
			return output, dt.ErrAppendChanged
		}
		for _, row := range rows {
			if err := before.checkRow(row); err != nil {
				return output, err
			}
		}
		expected = before.rows
		slices.Sort(expected)
	} else {
		if _, observed, err := s.preflight(ctx, schema, table, columns); err != nil || observed != identity {
			return output, dt.ErrChanged
		}
		if err = tx.ApplyNext(ctx); err != nil {
			return output, err
		}
	}
	if err = s.applyRows(ctx, definition, rows, progress); err != nil {
		return output, err
	}
	if appendRows {
		after, err := s.appendCatalog(ctx, schema, table)
		if err := ctx.Err(); err != nil {
			return output, err
		}
		if err != nil || !reflect.DeepEqual(after.metadata, before.metadata) || !slices.Equal(after.target.PrimaryKey, before.target.PrimaryKey) {
			return output, dt.ErrAppendChanged
		}
	}
	if err = s.verifyRows(ctx, definition, schema, table, columns, expected); err != nil {
		return output, err
	}
	if !s.sameFile() || dt.RecheckDuckDBTransferPair(ctx) != nil {
		return output, dt.ErrChanged
	}
	if err = tx.Commit(ctx); err != nil {
		return output, err
	}
	output.Rows, output.TableCreated = int64(len(rows)), !appendRows
	return output, nil
}
