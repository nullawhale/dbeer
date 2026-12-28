//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"reflect"
	"strconv"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

// StructureValidate never executes SQL supplied by a caller. The private
// typed intent is regenerated before comparing it with the disclosed checks.
func (s duckDBReconstructionOwner) StructureValidate(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.ValidationResult {
	abort := func(message string) []tableedit.ValidationResult {
		if len(plan.ValidationChecks) == 0 {
			return nil
		}
		state := "failed"
		if ctx.Err() != nil {
			state = "cancelled"
			message = "The validation was cancelled."
		}
		return []tableedit.ValidationResult{{ID: plan.ValidationChecks[0].ID, State: state, Message: message}}
	}
	proof := plan.Reconstruction
	invalid := "The original DuckDB reconstruction is unavailable. Review a new plan."
	if !s.SupportsReviewedReconstruction() || !plan.Destructive || plan.BaselineID != base.ID || plan.Target != base.Target ||
		proof == nil || proof.Method != "duckdbReconstruction" || !tableedit.IsDigest(proof.AdvancedDataProof) || proof.DuckDBBackfill != nil ||
		proof.TemporaryTable != tableedit.DuckDBReconstructionStage(base.ID) || len(plan.ValidationChecks) == 0 {
		return abort(invalid)
	}
	var draft tableedit.Draft
	var foreign *tableedit.KeyEdit
	if proof.DuckDBEdits != nil && len(plan.Conditions) == 0 {
		draft = proof.DuckDBEdits.Draft()
	} else if proof.DuckDBEdits == nil && len(plan.Conditions) == 1 && plan.Conditions[0].Operation.Key != nil {
		key := plan.Conditions[0].Operation.Key
		draft = tableedit.Draft{AllowDestructive: true, Keys: []tableedit.KeyEdit{*key}}
		if key.Kind == "foreign" {
			foreign = key
		}
	} else {
		return abort(invalid)
	}
	checks := tableedit.DuckDBReconstructionChecks(base, draft)
	if !reflect.DeepEqual(checks, plan.ValidationChecks) {
		return abort(invalid)
	}
	results := make([]tableedit.ValidationResult, 0, len(checks))
	outcome := s.withReadOnlyTransaction(ctx, protocol.Command{}, func() protocol.Response {
		fresh, err := s.observeReconstruction(ctx, base.Target.Schema, base.Target.Table, nil, nil)
		if err != nil || fresh.digest != proof.AdvancedDataProof || s.reconstructionBaseline(base.Target, fresh).Fingerprint != base.Fingerprint ||
			foreign != nil && (!tableedit.IsDigest(plan.Conditions[0].NativeTargetID) || s.reconstructionParentProof(ctx, base, *foreign) != plan.Conditions[0].NativeTargetID) {
			return protocol.Response{Type: "error"}
		}
		for _, check := range checks {
			if ctx.Err() != nil || !s.sameFile() {
				return protocol.Response{Type: "error"}
			}
			_, rows, err := s.catalogQuery(ctx, *check.SQL)
			if err != nil || len(rows) != 1 || len(rows[0]) != 1 {
				return protocol.Response{Type: "error"}
			}
			count, ok := rows[0][0].(int64)
			if !ok || count < 0 || uint64(count) > fresh.rows {
				return protocol.Response{Type: "error"}
			}
			value := strconv.FormatInt(count, 10)
			result := tableedit.ValidationResult{ID: check.ID, State: "passed", InvalidRows: &value}
			if count != 0 {
				result.State = "failed"
			}
			results = append(results, result)
		}
		return protocol.Response{Type: "query.result"}
	})
	if outcome.Type != "query.result" || !s.sameFile() || ctx.Err() != nil || len(results) != len(checks) {
		return abort("DuckDB could not validate the reviewed rows and schema. Reload the table and review the plan again.")
	}
	return results
}
