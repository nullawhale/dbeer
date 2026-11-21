package mariadb

import (
	"context"
	"slices"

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
		historyAppend := mariaDBTimestampHistoryAppendSource(baseline)
		if identityBefore != "" && (historyAppend || mariaDBCheckDropTable(baseline) == nil) {
			identityAfter, identityErr := s.readMariaDBTableIdentity(target)
			if identityErr == nil && identityBefore == identityAfter {
				if historyAppend {
					baseline.MariaDBTimestampHistoryAppendID = identityBefore
				} else {
					baseline.NativeTargetID = identityBefore
				}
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
	if baseline.Advanced != nil && baseline.Facts != nil && slices.Contains(baseline.Advanced.Kinds, "mariaDBSystemVersioned") {
		baseline.MariaDBTimestampHistoryObserved = mariaDBImplicitTimestampPeriods(baseline.Facts.Table.Options)
	}
	if mariaDBNativeStorageAppendEngine(baseline) != "" {
		baseline.MariaDBNativeStorageAppendReady = mariaDBNativeStorageAppendSource(baseline) == nil
	}
	identityColumn := ""
	if baseline.NativeTargetID != "" && mariaDBStructureIdentityGrants(baseline) {
		order := make([]string, len(baseline.Columns))
		for i, column := range baseline.Columns {
			order[i] = column.Name
		}
		_, err := mariaDBNumericReconstructionSQL(baseline, order, true)
		baseline.CandidateMariaDBNumericRebuild = err == nil
		if err != nil {
			_, mixedErr := mariaDBReconstructionSQL(baseline, order, true, true)
			baseline.CandidateMariaDBMixedRebuild = mixedErr == nil
		}
		for _, key := range baseline.Keys {
			if key.Supported && key.Kind == "primary" && len(key.Columns) == 1 {
				identityColumn = key.Columns[0]
				break
			}
		}
	}
	for i := range baseline.Columns {
		column := &baseline.Columns[i]
		if column.Name == identityColumn {
			old, found := tableedit.FindColumn(baseline, column.Name)
			if found && old.Identity.Value != nil {
				target, candidate := "none", &column.AutoIncrementRemovalCandidate
				if old.Identity.Value.Kind == "none" {
					target, candidate = "autoIncrement", &column.AutoIncrementEnableCandidate
				}
				change := tableedit.ColumnChange{Name: column.Name, Identity: &tableedit.Identity{Kind: target}}
				definition, err := mariaDBIdentityChangeDefinition(baseline, change)
				if err == nil && len(definition) <= 8192 {
					*candidate = definition
				}
			}
		}
		if column.Collation != nil && column.Collation.Schema == "" && mariaDBIndependentCollation(column.Collation.Name) {
			other := "utf8mb4_bin"
			if column.Collation.Name == other {
				other = "utf8mb4_unicode_ci"
			}
			change := tableedit.ColumnChange{Name: column.Name, Collation: &tableedit.TypeReference{Name: other}}
			if _, err := mariaDBCollationReview(baseline, change); err == nil {
				column.CandidateMariaDBCollation = column.Collation.Name
			}
		}
		if column.EditableType != nil && column.EditableType.Kind == "varchar" && column.EditableType.Length > 1 && column.EditableType.Length <= 63 {
			proposal := tableedit.ColumnChange{Name: column.Name, Type: &tableedit.DataType{Kind: "varchar", Length: 1}}
			_, _, narrowErr := mariaDBVarcharNarrowingReview(baseline, proposal)
			column.CandidateMariaDBVarcharNarrowing = narrowErr == nil
		}
		if typ := column.EditableType; typ != nil && typ.Kind == "numeric" && typ.Precision > 1 {
			proposal := tableedit.DataType{Kind: "numeric", Precision: typ.Precision - 1, Scale: max(0, typ.Scale-1)}
			_, _, _, err := mariaDBDecimalNarrowingReview(baseline, tableedit.ColumnChange{Name: column.Name, Type: &proposal})
			column.CandidateMariaDBDecimalNarrowing = err == nil
		}
		column.CandidateMariaDBVarcharWidenCollation = mariaDBVarcharWidenCandidate(baseline, *column)
		column.CandidateMariaDBCharset = mariaDBCharsetCandidate(baseline, *column)
		selected, nativeType, err := mariaDBVirtualExpressionColumn(ctx, baseline, column.Name)
		if err == nil && nativeType == column.NativeType {
			expression := selected.Generated.Value.Expression.Text
			column.CandidateMariaDBVirtualExpression = &expression
		}
		if column.Unsigned == nil {
			continue
		}
		if !*column.Unsigned && column.NativeType == "bigint(20)" {
			column.CandidateMariaDBIntegerNarrowing = mariaDBIntegerNarrowingDefinition(baseline, column.Name)
		}
		unsigned := !*column.Unsigned
		_, _, err = mariaDBIntegerConversionReview(baseline, tableedit.ColumnChange{Name: column.Name, Unsigned: &unsigned})
		column.CanChangeSignedness = err == nil
	}
	return baseline, nil
}
