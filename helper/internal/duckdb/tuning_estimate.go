//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

var duckDBTuningEquality = regexp.MustCompile(`^(?i:SELECT)[[:space:]]+([a-z_][a-z0-9_]{0,62})[[:space:]]+(?i:FROM)[[:space:]]+([a-z_][a-z0-9_]{0,62})[.]([a-z_][a-z0-9_]{0,62})[[:space:]]+(?i:WHERE)[[:space:]]+([a-z_][a-z0-9_]{0,62})[[:space:]]*=[[:space:]]*(-?(?:0|[1-9][0-9]{0,18}))[[:space:]]*;?$`)

type duckDBTuningQuery struct {
	target                            tableedit.Target
	projection, column, equalityValue string
}

type duckDBTuningMetadata struct {
	fingerprint, catalog, primaryKey string
	hasIndex                         bool
}

type duckDBTuningEstimate struct {
	queryID, sessionID, estimatedRows string
	query                             duckDBTuningQuery
	metadata                          duckDBTuningMetadata
	digest                            [32]byte
}

func (s *Session) SupportsDuckDBTuningInspect() bool {
	if !s.canExplain() || s.transferSourceVerified {
		return false
	}
	instances.Lock()
	defer instances.Unlock()
	origin := instances.byFile[s.identity]
	return origin != nil && origin.descriptorVerified && !origin.managedWrites
}

func parseDuckDBTuningQuery(source protocol.ExplainRequest) (duckDBTuningQuery, bool) {
	if len(source.SQL) > 512 || source.Mode != "plan" || source.Parameters != nil || source.Options != nil ||
		source.PlanKind != "" || source.WriteIntent != nil || source.DuckDBWorkingCopy || source.DuckDBFormat != "" || source.Context == nil ||
		source.Context.TransactionStatus != "idle" {
		return duckDBTuningQuery{}, false
	}
	parts := duckDBTuningEquality.FindStringSubmatch(strings.TrimSpace(source.SQL))
	if parts == nil {
		return duckDBTuningQuery{}, false
	}
	n, err := strconv.ParseInt(parts[5], 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != parts[5] {
		return duckDBTuningQuery{}, false
	}
	return duckDBTuningQuery{projection: parts[1], target: tableedit.Target{Schema: parts[2], Table: parts[3]},
		column: parts[4], equalityValue: parts[5]}, true
}

func (s *Session) duckDBTuningMetadata(ctx context.Context, query duckDBTuningQuery) (duckDBTuningMetadata, bool) {
	rowsOK := func(row []any) bool {
		return len(row) == 12 && row[8] == "BIGINT" && row[9] == false && row[10] == true
	}
	_, facts, err := s.catalogQuery(ctx, reviewedARTIndexShape, query.target.Schema, query.target.Table)
	if err != nil || len(facts) != 2 || !rowsOK(facts[0]) || !rowsOK(facts[1]) {
		return duckDBTuningMetadata{}, false
	}
	a, b := facts[0], facts[1]
	for i := range 7 {
		if a[i] != b[i] {
			return duckDBTuningMetadata{}, false
		}
	}
	catalog, hasCatalog := a[0].(string)
	definition, hasDefinition := a[6].(string)
	left, hasLeft := a[7].(string)
	right, hasRight := b[7].(string)
	leftPrimary, hasLeftKey := a[11].(bool)
	rightPrimary, hasRightKey := b[11].(bool)
	if !hasCatalog || !hasDefinition || definition == "" || !hasLeft || !hasRight || left == right ||
		!hasLeftKey || !hasRightKey || leftPrimary == rightPrimary || a[2] != query.target.Schema || a[4] != query.target.Table ||
		query.projection != left && query.projection != right || query.column != left && query.column != right {
		return duckDBTuningMetadata{}, false
	}
	const extraFacts = `SELECT EXISTS(SELECT 1 FROM system.main.duckdb_indexes()
		WHERE database_name = ? AND schema_oid = ? AND table_oid = ?), EXISTS(SELECT 1 FROM system.main.duckdb_types()
		WHERE database_name = system.main.current_database() AND NOT internal)`
	_, evidence, err := s.catalogQuery(ctx, extraFacts, a[0], a[3], a[5])
	if err != nil || len(evidence) != 1 || len(evidence[0]) != 2 || evidence[0][1] != false || !s.sameFile() {
		return duckDBTuningMetadata{}, false
	}
	hasIndex, known := evidence[0][0].(bool)
	if !known {
		return duckDBTuningMetadata{}, false
	}
	data, err := json.Marshal([]any{s.identity.device, s.identity.inode, facts, evidence})
	if err != nil {
		return duckDBTuningMetadata{}, false
	}
	digest := sha256.Sum256(data)
	key := right
	if leftPrimary {
		key = left
	}
	return duckDBTuningMetadata{catalog: catalog, primaryKey: key, hasIndex: hasIndex,
		fingerprint: hex.EncodeToString(digest[:])}, true
}

func duckDBTuningScan(capture protocol.ExplainResult, query duckDBTuningQuery, catalog string) (string, bool) {
	if capture.Mode != "plan" || capture.Format != "json" || capture.Support.Format != "json" ||
		capture.Status != "tree" || !capture.Complete || capture.DML != nil ||
		len(capture.Raw) > 8<<10 || len(capture.Nodes) != 1 || len(capture.Roots) != 1 || capture.Roots[0] != "1" {
		return "", false
	}
	node := capture.Nodes[0]
	if node.ID != "1" || node.Operation != "SEQ_SCAN" || node.Execution != "estimated" || len(node.Children) != 0 ||
		len(node.Details) != 4 || node.Details["Type"] != "Sequential Scan" || node.Details["Projections"] != query.projection ||
		node.Details["Filters"] != "("+query.column+" = "+query.equalityValue+")" || len(node.Metrics) != 1 {
		return "", false
	}
	qualified := false
	for _, database := range []string{catalog, quoteCatalogIdentifier(catalog)} {
		for _, schema := range []string{query.target.Schema, quoteCatalogIdentifier(query.target.Schema)} {
			for _, table := range []string{query.target.Table, quoteCatalogIdentifier(query.target.Table)} {
				qualified = qualified || node.Details["Table"] == database+"."+schema+"."+table
			}
		}
	}
	estimate := node.Metrics["estimatedCardinality"]
	if !qualified || estimate.Value == nil || estimate.Unit != "rows" || estimate.Basis != "total" {
		return "", false
	}
	advice := protocol.DuckDBTuningARTAdvice{NodeID: "1", Column: query.column, EstimatedRows: *estimate.Value}
	return *estimate.Value, advice.Valid()
}

func duckDBTuningDigest(request protocol.ExplainRequest, result protocol.ExplainResult) ([32]byte, error) {
	data, err := json.Marshal([]any{request, result})
	return sha256.Sum256(data), err
}

func (s *Session) retainTuningEstimate(ctx context.Context, command protocol.Command, response protocol.Response) {
	if response.Type != "explain.result" || response.Explain == nil || len(response.Explain.Raw) > 8<<10 ||
		command.Explain == nil || !protocol.ValidID(command.QueryID) || !s.SupportsDuckDBTuningInspect() {
		return
	}
	query, ok := parseDuckDBTuningQuery(*command.Explain)
	if !ok {
		return
	}
	metadata, ok := s.duckDBTuningMetadata(ctx, query)
	if !ok {
		return
	}
	rows, ok := duckDBTuningScan(*response.Explain, query, metadata.catalog)
	if !ok {
		return
	}
	digest, err := duckDBTuningDigest(*command.Explain, *response.Explain)
	if err != nil || ctx.Err() != nil {
		return
	}
	s.tuningEstimate = &duckDBTuningEstimate{queryID: command.QueryID, sessionID: command.SessionID,
		query: query, metadata: metadata, digest: digest, estimatedRows: rows}
}

func (s *Session) InspectDuckDBTuning(ctx context.Context, command protocol.Command) protocol.Response {
	if !s.SupportsDuckDBTuningInspect() || command.Type != "tuning.inspect" ||
		command.TuningInspect == nil || !command.TuningInspect.Valid() || command.TuningInspect.Capture.Support.Engine != "duckdb" {
		return s.failure(ctx, command, "capability", "DuckDB tuning inspection requires the original ordinary read-only Estimate.", false)
	}
	if !s.sameFile() {
		s.Close()
		return s.failure(ctx, command, "conflict", errDuckDBFileChanged.Error(), false)
	}
	stale := func() protocol.Response {
		return s.failure(ctx, command, "conflict", "Collect a new eligible DuckDB Estimate on this original read-only owner.", false)
	}
	r := command.TuningInspect
	plan := s.tuningEstimate
	if plan == nil || plan.sessionID != command.SessionID || r.Source.Context.SessionID != command.SessionID ||
		plan.queryID != r.EstimateQueryID || plan.query.target != r.Target || len(r.Capture.Raw) > 8<<10 {
		return stale()
	}
	digest, err := duckDBTuningDigest(r.Source, r.Capture)
	if err != nil || digest != plan.digest {
		return stale()
	}
	current, ok := s.duckDBTuningMetadata(ctx, plan.query)
	if !s.sameFile() {
		s.Close()
		return s.failure(ctx, command, "conflict", errDuckDBFileChanged.Error(), false)
	}
	if !ok || current != plan.metadata || ctx.Err() != nil {
		return stale()
	}
	out := protocol.TuningInspection{Version: 1, Engine: "duckdb", ServerVersion: r.Capture.Support.ServerVersion,
		EvidenceOrigin: "ownedEstimate", MetadataFingerprint: current.fingerprint, Target: r.Target,
		Indexes: []protocol.TuningIndexAdvice{}, Variants: []protocol.TuningVariant{},
		Limitations: []string{"The original Estimate and current native catalog are read-only observations. Estimated rows do not establish selectivity, execution time or a speedup."}}
	switch {
	case current.hasIndex:
		out.Limitations = append(out.Limitations, "The table already has a native secondary index. Review its coverage before considering another one.")
	case current.primaryKey == plan.query.column:
		out.Limitations = append(out.Limitations, "The predicate already uses the original primary key.")
	default:
		out.DuckDBART = &protocol.DuckDBTuningARTAdvice{NodeID: "1", Column: plan.query.column, EstimatedRows: plan.estimatedRows}
		out.Limitations = append(out.Limitations, "A selective lookup may benefit from a nonunique ART index. Indexes cost build work, memory and write maintenance.")
	}
	return protocol.Response{Type: "tuning.inspect.result", RequestID: command.RequestID, QueryID: command.QueryID,
		SessionID: command.SessionID, Connected: true, TransactionStatus: "idle", TuningInspection: &out}
}
