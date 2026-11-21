package mariadb

import (
	"context"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"

	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func (s *Session) StructureLoad(ctx context.Context, target tableedit.Target) (tableedit.Baseline, error) {
	var baseline tableedit.Baseline
	var loadErr error
	response := s.executeWith(ctx, protocol.Command{}, func(_ *collector, _ *wire.Result) error {
		identityBefore := ""
		if !target.Create && !target.Reconcile {
			identityBefore, _ = s.readMariaDBTableIdentity(target)
		}
		baseline, loadErr = s.readMariaDBStructure(target, s.readStructureFacts)
		if loadErr != nil {
			return &adapter.ConnectionError{Category: "validation", Message: loadErr.Error()}
		}
		if identityBefore != "" && mariaDBCheckDropTable(baseline) == nil {
			identityAfter, identityErr := s.readMariaDBTableIdentity(target)
			if identityErr == nil && identityBefore == identityAfter {
				baseline.NativeTargetID = identityBefore
			}
		}
		return nil
	})
	if loadErr != nil {
		return baseline, loadErr
	}
	if response.Type != "query.result" {
		return baseline, tableedit.ErrUnsupported
	}
	for i := range baseline.Columns {
		column := &baseline.Columns[i]
		selected, nativeType, err := mariaDBVirtualExpressionColumn(ctx, baseline, column.Name)
		if err == nil && nativeType == column.NativeType {
			expression := selected.Generated.Value.Expression.Text
			column.CandidateMariaDBVirtualExpression = &expression
		}
		if column.Unsigned == nil {
			continue
		}
		unsigned := !*column.Unsigned
		_, _, err = mariaDBSignednessReview(baseline, tableedit.ColumnChange{Name: column.Name, Unsigned: &unsigned})
		column.CanChangeSignedness = err == nil
	}
	return baseline, nil
}
