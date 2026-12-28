package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	tc "dbeer/helper/internal/tablecapture"
)

// Only the comparison owner constructs the operation. Neither the edits nor
// connection settings can be supplied again on the apply command.
type DuckDBDataOperation struct {
	Source, Target tc.Outcome
	Destination    Connection
	Changes        ChangesRequest
	Apply          bool
}

type DuckDBDataReview struct {
	Outcome      string          `json:"outcome"`
	ModelDigest  string          `json:"modelDigest"`
	ReviewDigest string          `json:"reviewDigest"`
	Changes      *ChangesRequest `json:"changes,omitempty"`
	AppliedCount int             `json:"appliedCount,omitempty"`
}

// A typed review is tied to a single helper job, both captures and every byte
// of the original values and assignments, including binary, NULL and empty.
func DuckDBDataReviewDigest(job, model string, edits ChangesRequest) string {
	h := sha256.New()
	field := func(value string) { fmt.Fprintf(h, "%d:", len(value)); h.Write([]byte(value)) }
	count := func(n int) { fmt.Fprintf(h, "%d;", n) }
	cell := func(v CellValue) {
		field(v.Kind)
		if v.Value != nil {
			field(*v.Value)
		}
	}
	field("duckdb-data-review-v1")
	field(job)
	field(model)
	field(edits.Schema)
	field(edits.Table)
	field(edits.SourceServerIdentity)
	count(len(edits.Columns))
	for _, c := range edits.Columns {
		field(c.Name)
		field(c.NativeType)
	}
	count(len(edits.Changes))
	for _, c := range edits.Changes {
		field(c.Kind)
		count(len(c.Original))
		for _, v := range c.Original {
			cell(v)
		}
		count(len(c.Values))
		for _, v := range c.Values {
			field(v.Column)
			cell(v.Value)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// A managed destination is always compared using an ordinary read-only owner.
func (c Connection) DuckDBComparisonReader() Connection {
	local, policy := *c.DuckDB, *c.Policy
	local.ReviewedWrites, policy.ReadOnly = false, true
	c.DuckDB, c.Policy = &local, &policy
	return c
}
