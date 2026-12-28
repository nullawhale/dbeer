package datacomparisonjob

import (
	"context"
	"reflect"

	"dbeer/helper/internal/protocol"
	tc "dbeer/helper/internal/tablecapture"
)

type duckDBExtendedDataReader interface {
	DescribeTableExtended(context.Context, tc.Table) (tc.Descriptor, error)
	CaptureTableExtended(context.Context, tc.Spec, tc.Sink) (tc.Descriptor, tc.Outcome, error)
}

type duckDBSyncReader interface {
	ReviewDuckDBData(context.Context, protocol.DuckDBDataOperation) (unknown bool, err error)
}

type duckDBSyncState struct {
	source, target protocol.Connection
	columns        []tc.Column
	review         string
}

func eligibleDuckDBSync(summary *protocol.DataComparisonSummary, source, target tc.Descriptor, mappings []tc.Mapping) bool {
	s := summary.Comparison
	if !s.Complete || s.AmbiguousRows != 0 || s.UncertainRows != 0 || s.SchemaDifferenceCount != 0 ||
		s.ReportRows < 1 || s.ReportRows > protocol.MaxDuckDBChangeRows ||
		!summary.Source.FullOriginals || !summary.Target.FullOriginals ||
		summary.Source.ExcludedColumns != 0 || summary.Target.ExcludedColumns != 0 ||
		len(summary.Source.PartialReasons) != 0 || len(summary.Target.PartialReasons) != 0 ||
		len(target.Columns) > protocol.MaxDuckDBChangeColumns || len(mappings) != len(target.Columns) ||
		!reflect.DeepEqual(source.Columns, target.Columns) || !sameDuckDBKeyTypes(source, target, mappings) {
		return false
	}
	names := make(map[string]bool, len(mappings))
	for _, m := range mappings {
		if m.Source != m.Target || names[m.Source] {
			return false
		}
		names[m.Source] = true
	}
	for i, c := range target.Columns {
		if i != c.Index || !names[c.Name] || c.Identity || c.Generated || c.ValueComparison != "" ||
			!protocol.DuckDBReviewedNativeType(c.NativeType) {
			return false
		}
	}
	return true
}

func (j *job) duckDBEdits(ctx context.Context, target tc.Outcome, columns []tc.Column) (protocol.ChangesRequest, bool) {
	edits := protocol.ChangesRequest{Schema: target.Table.Schema, Table: target.Table.Name, SourceServerIdentity: target.DescriptorDigest}
	for _, c := range columns {
		edits.Columns = append(edits.Columns, protocol.SnapshotColumn{Name: c.Name, NativeType: c.NativeType, Engine: "duckdb"})
	}
	if !j.result.MappedTypesCompatible() {
		return edits, false
	}
	for i, n := int64(0), j.result.Summary().ReportRows; i < n; i++ {
		kind, left, right, err := j.result.OriginalDifference(ctx, i)
		if err != nil || left != nil && len(left) != len(columns) || right != nil && len(right) != len(columns) {
			return edits, false
		}
		var change protocol.RowChange
		switch {
		case kind == "deleted" && left != nil && right == nil:
			change.Kind = "insert"
		case kind == "added" && left == nil && right != nil:
			change.Kind = "delete"
		case kind == "changed" && left != nil && right != nil:
			change.Kind = "update"
		default:
			return edits, false
		}
		for index, column := range columns {
			cell := func(v *string) protocol.CellValue {
				kind := "text"
				if v == nil {
					kind = "null"
				} else if column.NativeType == "BLOB" {
					kind = "binary"
				}
				return protocol.CellValue{Kind: kind, Value: v}
			}
			if right != nil {
				change.Original = append(change.Original, cell(right[index]))
			}
			if left == nil || right != nil && reflect.DeepEqual(left[index], right[index]) {
				continue
			}
			if right != nil && column.PrimaryKey > 0 || left[index] == nil && !column.Nullable {
				return edits, false
			}
			change.Values = append(change.Values, protocol.ColumnAssignment{Column: column.Name, Value: cell(left[index])})
		}
		edits.Changes = append(edits.Changes, change)
	}
	return edits, edits.Valid()
}

func (m *Manager) duckDBReview(c protocol.Command, j *job, out protocol.Response) protocol.Response {
	r, state, summary := c.DataComparison, j.duckDB, j.state.Load().summary
	apply := c.Type == "data.duckdbApply"
	if state == nil || summary == nil || r.ModelDigest != summary.ModelDigest || r.Confirmed != apply ||
		apply && (state.review == "" || r.ReviewDigest != state.review) || !apply && r.ReviewDigest != "" {
		return fail(c)
	}
	// Consume the entire write scope before any apply attempt. The original
	// comparison remains inspectable even when the acknowledgement is lost.
	if apply {
		j.duckDB = nil
	} else {
		state.review = ""
	}
	ctx, cancel := context.WithTimeout(j.ctx, m.options.CaptureTimeout)
	defer cancel()
	edits, valid := j.duckDBEdits(ctx, summary.Target, state.columns)
	if !valid {
		return fail(c)
	}
	digest := protocol.DuckDBDataReviewDigest(j.id, r.ModelDigest, edits)
	if apply && digest != state.review {
		return fail(c)
	}
	review := &protocol.DuckDBDataReview{ModelDigest: r.ModelDigest, ReviewDigest: digest}
	out.DataComparison.DuckDBReview = review
	session, err := m.open(ctx, state.source)
	if session != nil {
		defer session.Close()
	}
	reader, ok := session.(duckDBSyncReader)
	unknown := false
	if ok && err == nil {
		unknown, err = reader.ReviewDuckDBData(ctx, protocol.DuckDBDataOperation{
			Source: summary.Source, Target: summary.Target, Destination: state.target, Changes: edits, Apply: apply})
	}
	switch {
	case apply && unknown:
		review.Outcome = "unknown"
	case apply && (!ok || err != nil):
		review.Outcome = "conflict"
	case apply:
		review.Outcome = "applied"
		review.AppliedCount = len(edits.Changes)
	case !ok || err != nil || unknown || ctx.Err() != nil:
		return protocol.ErrorResponse(c, "conflict", "Check the DuckDB files and table definitions, then compare again before reviewing changes.")
	default:
		review.Outcome = "preview"
		review.Changes = &edits
		state.review = digest
	}
	return out
}
