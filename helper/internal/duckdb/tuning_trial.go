//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

type duckDBTuningTable struct {
	annotated bool
	columns   []tableedit.ObservedColumn
	primary   []string
	indexes   []tableedit.Index
}

// Compare the full typed contents across explicitly chosen sessions. The
// native file and table identities still bind each independent E2 baseline.
func (t duckDBTuningTable) digest(target tableedit.Target, sortedRows []string) string {
	return tableedit.Fingerprint([]any{"duckdb-art-contents-v1", target.Schema, target.Table, t.columns, t.primary, t.indexes, sortedRows})
}

func (s *Session) SupportsDuckDBTuningTrial() bool {
	return s.SupportsDuckDBTuningInspect() && s.SupportsDuckDBWorkingCopyExplain()
}

func (s *Session) AdmitDuckDBTuningTrial(r protocol.TuningValidationRequest) bool {
	plan := s.tuningEstimate
	if !s.SupportsDuckDBTuningTrial() || !r.Valid() || r.DuckDBTrial == nil || plan == nil || plan.recommendation != *r.DuckDBTrial ||
		plan.sessionID != r.Original.Context.SessionID || plan.metadata.fingerprint != r.MetadataFingerprint ||
		plan.sourceDigest != tableedit.Fingerprint(r.Original) {
		return false
	}
	query, ok := parseDuckDBTuningQuery(r.Original)
	return ok && len(query.filters) == 1 && query.target == r.Target && query.filters[0].column == r.DuckDBTrial.Column && s.sameFile()
}

func (s *Session) RunDuckDBTuningTrial(ctx context.Context, c protocol.Command) protocol.Response {
	if c.Type != "tuning.validate" || c.Authorization == "" || c.TuningValidation == nil ||
		!s.AdmitDuckDBTuningTrial(*c.TuningValidation) || s.tuningEstimate.sessionID != c.SessionID {
		return s.failure(ctx, c, "policy", "Review the original DuckDB ART recommendation and confirm a private trial.", false)
	}
	plan := s.tuningEstimate
	plan.recommendation = protocol.DuckDBTuningTrial{} // Inspect again before another experiment.
	r := c.TuningValidation
	query, _ := parseDuckDBTuningQuery(r.Original)
	ctx, cancel := context.WithTimeout(ctx, maxDuckDBExplainCopyTime)
	defer cancel()
	check := func() bool {
		metadata, ok := s.duckDBTuningMetadata(ctx, query)
		return ok && metadata == plan.metadata && ctx.Err() == nil
	}
	if !check() {
		return s.failure(ctx, c, "conflict", "The DuckDB Estimate or its catalog changed. Inspect a fresh Estimate.", false)
	}
	result := protocol.TuningValidation{Version: 1, Scope: "duckDBPrivateCopy", Comparison: "multiset", Complete: true,
		DuckDBTrial: &protocol.DuckDBTuningTrialResult{Trial: *r.DuckDBTrial},
		Limitations: []string{"Both analyzed reads and the temporary ART index ran on a private copy. The trial transaction was rolled back.",
			"Compared exact projected values including duplicates. A scan choice on this copy does not predict speed or future plans."}}
	err := s.withExplainWorkingCopy(ctx, func(conn db.Connection, verify func() error) error {
		copyDB := &Session{conn: conn}
		return copyDB.runPrivateARTTrial(ctx, query, plan.metadata, &result, verify)
	})
	if errors.Is(err, errBackupSourceChanged) || !s.sameFile() {
		s.Close()
		return s.failure(ctx, c, "conflict", errDuckDBFileChanged.Error(), false)
	}
	if errors.Is(err, errWorkingCopyOwner) || errors.Is(err, errWorkingCopyLimit) {
		return s.failure(ctx, c, "capability", err.Error(), false)
	}
	if err != nil || !check() || !result.Valid() {
		return s.failure(ctx, c, "result", "Could not verify the private ART trial within its limits. The original file was opened read-only.", false)
	}
	return protocol.Response{Type: "tuning.validate.result", SessionID: c.SessionID, RequestID: c.RequestID, QueryID: c.QueryID,
		Connected: true, TransactionStatus: "idle", TuningValidation: &result}
}

func (s *Session) runPrivateARTTrial(ctx context.Context, q duckDBTuningQuery, expected duckDBTuningMetadata, out *protocol.TuningValidation, verify func() error) error {
	var shape duckDBTuningTable
	metadata, ok := s.readTuningCatalog(ctx, q, &shape)
	if !ok || metadata.semantic != expected.semantic || metadata.catalog != expected.catalog ||
		metadata.tableRows != expected.tableRows || metadata.scanCount != expected.scanCount {
		return errWorkingCopyChanged
	}
	relation := catalogRelation{database: metadata.catalog}
	table := relation.name(q.target.Schema, q.target.Table, true)
	predicate := q.filters[0]
	column := quoteCatalogIdentifier(predicate.column)
	var projection tableReadColumn
	var all []tableReadColumn
	for _, c := range shape.columns {
		typed := tableReadColumn{c.Name, c.NativeType}
		all = append(all, typed)
		if c.Name == q.projection {
			projection = typed
		}
	}
	literal := predicate.literal
	if strings.HasPrefix(literal, "'") {
		text, isBlob := strings.CutSuffix(literal, "::BLOB")
		literal = logicalLiteral(text[1 : len(text)-1])
		if isBlob {
			literal += "::BLOB"
		}
	}
	sql := "SELECT " + quoteCatalogIdentifier(projection.name) + " FROM " + table + " WHERE " + column + " = " + literal
	run := func() ([]string, string, error) {
		capture, _, err := collectDuckDBExplain(ctx, s.conn, "EXPLAIN (ANALYZE, FORMAT JSON)\n"+sql, "analyze", nil, verify)
		if err != nil || capture.Limited || capture.Invalid {
			return nil, "", errWorkingCopyChanged
		}
		nodes, roots, _, err := normalizeExplainJSON(ctx, capture.Raw, "analyze")
		// DuckDB wraps an executed table scan in a short linear chain. Never
		// infer index use from an estimate, extra branch or unrecognized plan.
		for _, wrapper := range []string{"RESULT_COLLECTOR", "EXECUTE", "EXPLAIN_ANALYZE"} {
			if len(nodes) > 1 && nodes[0].Operation == wrapper && len(nodes[0].Children) == 1 && nodes[0].Children[0] == nodes[1].ID {
				nodes = nodes[1:]
			}
		}
		if err != nil || len(roots) != 1 || len(nodes) != 1 || nodes[0].Operation != "TABLE_SCAN" || len(nodes[0].Children) != 0 {
			return nil, "", errDuckDBExplainJSON
		}
		scan := nodes[0].Details["Type"]
		rows, err := s.readTrialRows(ctx, sql, []tableReadColumn{projection}, &out.ComparedBytes, 1<<20)
		count := nodes[0].Metrics["operatorRows"].Value
		if err != nil || count == nil || *count != strconv.Itoa(len(rows)) || verify() != nil {
			return nil, "", errWorkingCopyChanged
		}
		return rows, scan, nil
	}
	before, scan, err := run()
	if err != nil || scan != "Sequential Scan" {
		return errWorkingCopyChanged
	}
	out.DuckDBTrial.Before = scan
	// A transferable proposal requires every E2 row and column, including
	// nonprojected cells, under the same bound as the destination editor.
	digest := ""
	if q.target.Schema == "main" && !shape.annotated && len(shape.columns) >= 3 && metadata.tableRows <= 1000 && len(before) > 0 {
		size := 0
		if rows, err := s.readTrialRows(ctx, tableReadSQL(relation, q.target.Schema, q.target.Table, all)+" LIMIT 1001", all, &size, 8<<20); err == nil {
			digest = shape.digest(q.target, rows)
		}
	}
	if err := verify(); err != nil {
		return err
	}
	var index db.Result
	stop := interruptRawRead(ctx, s.conn)
	state := db.Query(s.conn, "CREATE INDEX dbeer_private_art_trial ON "+table+" USING ART ("+column+")", &index)
	stop()
	db.DestroyResult(&index)
	if state != db.StateSuccess || verify() != nil {
		return errWorkingCopyChanged
	}
	after, scan, err := run()
	if err != nil {
		return err
	}
	out.OriginalRows, out.VariantRows = len(before), len(after)
	out.DuckDBTrial.After = scan
	out.State = "observedDifferent"
	if slices.Equal(before, after) {
		out.State = "observedEqual"
		if scan == "Index Scan" {
			out.DuckDBTrial.DraftDigest = digest
		}
	}
	return nil
}

func (s *Session) readTrialRows(ctx context.Context, sql string, columns []tableReadColumn, size *int, limit int) ([]string, error) {
	var rows []string
	err := s.readTableRows(ctx, sql, columns, func(row []protocol.NativeValue) error {
		data, err := json.Marshal(row)
		*size += len(data)
		if err != nil || len(rows) >= 1000 || *size > limit {
			return tableedit.ErrUnsupported
		}
		rows = append(rows, string(data))
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(rows)
	return rows, nil
}
