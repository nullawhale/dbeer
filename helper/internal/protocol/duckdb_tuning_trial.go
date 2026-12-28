package protocol

import (
	"reflect"

	"dbeer/helper/internal/tableedit"
)

const DuckDBTuningTrialCapability = "duckdbTuningTrialV1"

// A trial references the retained recommendation. It cannot carry an index
// name, an expression, DDL, a replacement query or a destination.
type DuckDBTuningTrial struct {
	EstimateQueryID string `json:"estimateQueryId"`
	Column          string `json:"column"`
	EstimatedRows   string `json:"estimatedRows"`
}

func (r DuckDBTuningTrial) Valid() bool {
	return ValidID(r.EstimateQueryID) && (DuckDBTuningARTAdvice{NodeID: "1", Column: r.Column, EstimatedRows: r.EstimatedRows}).Valid()
}

func (r TuningValidationRequest) validDuckDBTrial() bool {
	return r.DuckDBTrial.Valid() && r.MariaDBOptimizer == nil && reflect.DeepEqual(r.Original, r.Variant) &&
		r.Original.Parameters == nil && r.Original.Options == nil && r.Original.PlanKind == "" && len(r.Original.SQL) <= 4096 &&
		r.MaxRows == 1000 && r.MaxBytes == 1<<20 && r.TimeoutMS == 30000
}

type DuckDBTuningTrialResult struct {
	Trial       DuckDBTuningTrial `json:"trial"`
	Before      string            `json:"before"`
	After       string            `json:"after"`
	DraftDigest string            `json:"draftDigest,omitempty"`
}

func (r TuningValidation) validDuckDBTrial() bool {
	d := r.DuckDBTrial
	return r.Version == 1 && d.Trial.Valid() && d.Before == "Sequential Scan" &&
		(d.After == "Index Scan" || d.After == "Sequential Scan") && r.Scope == "duckDBPrivateCopy" &&
		r.Complete && r.Comparison == "multiset" && r.OriginalRows >= 0 && r.OriginalRows <= 1000 &&
		r.VariantRows >= 0 && r.VariantRows <= 1000 && r.ComparedBytes >= 0 && r.ComparedBytes <= 1<<20 &&
		(r.State == "observedDifferent" && d.DraftDigest == "" || r.State == "observedEqual" && r.OriginalRows == r.VariantRows &&
			(d.DraftDigest == "" || d.After == "Index Scan" && r.OriginalRows > 0 && tableedit.IsDigest(d.DraftDigest))) &&
		tuningTexts(r.Limitations)
}
