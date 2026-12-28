//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"crypto/sha256"
	"encoding/json"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

type duckDBTuningEstimate struct {
	sourceDigest                      string
	recommendation                    protocol.DuckDBTuningTrial
	queryID, sessionID, estimatedRows string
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

func duckDBTuningScan(capture protocol.ExplainResult, query duckDBTuningQuery, catalog string) (string, bool) {
	if len(query.filters) == 0 || capture.Mode != "plan" || capture.Format != "json" || capture.Support.Format != "json" ||
		capture.Status != "tree" || !capture.Complete || capture.DML != nil ||
		len(capture.Raw) > 8<<10 || len(capture.Nodes) != 1 || len(capture.Roots) != 1 || capture.Roots[0] != "1" {
		return "", false
	}
	node := capture.Nodes[0]
	if node.ID != "1" || node.Operation != "SEQ_SCAN" || node.Execution != "estimated" || len(node.Children) != 0 ||
		len(node.Details) != 4 || node.Details["Type"] != "Sequential Scan" || node.Details["Projections"] != query.projection ||
		!query.matchesScanFilters(node.Details["Filters"]) || len(node.Metrics) != 1 {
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
	advice := protocol.DuckDBTuningARTAdvice{NodeID: "1", Column: query.filters[0].column, EstimatedRows: *estimate.Value}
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
	// Retain the digest and catalog facts only. In particular, text and
	// binary predicate literals do not belong in the retained observation.
	s.tuningEstimate = &duckDBTuningEstimate{queryID: command.QueryID, sessionID: command.SessionID,
		metadata: metadata, digest: digest, sourceDigest: tableedit.Fingerprint(*command.Explain), estimatedRows: rows}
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
		plan.queryID != r.EstimateQueryID || len(r.Capture.Raw) > 8<<10 {
		return stale()
	}
	digest, err := duckDBTuningDigest(r.Source, r.Capture)
	if err != nil || digest != plan.digest {
		return stale()
	}
	query, ok := parseDuckDBTuningQuery(r.Source)
	if !ok || query.target != r.Target {
		return stale()
	}
	current, ok := s.duckDBTuningMetadata(ctx, query)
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
	plan.advise(query, &out)
	if a := out.DuckDBART; a != nil {
		plan.recommendation = protocol.DuckDBTuningTrial{EstimateQueryID: plan.queryID, Column: a.Column, EstimatedRows: a.EstimatedRows}
	}
	return protocol.Response{Type: "tuning.inspect.result", RequestID: command.RequestID, QueryID: command.QueryID,
		SessionID: command.SessionID, Connected: true, TransactionStatus: "idle", TuningInspection: &out}
}
