//go:build cgo && darwin && arm64

package duckdb

import (
	"strings"

	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

func reviewedTypedRowPlan(proof reviewedChangeTable, request *protocol.ChangesRequest) ([]reviewedStatement, error) {
	columns := proof.gridColumns()
	if len(request.Columns) != len(columns) {
		return nil, errReviewedChangeSource
	}
	indexes := make(map[string]int, len(columns))
	conditions := make([]string, len(columns))
	for i, column := range columns {
		snapshot := request.Columns[i]
		if snapshot.Name != column.name || snapshot.NativeType != column.nativeType {
			return nil, errReviewedChangeSource
		}
		indexes[column.name] = i
		identifier, operand := quoteCatalogIdentifier(column.name), column.operand()
		if column.nativeType == "VARCHAR" {
			// Compare stored bytes, including embedded NULs, independent of collation.
			identifier, operand = "system.main.encode("+identifier+")", "system.main.encode("+operand+")"
		}
		conditions[i] = identifier + " IS NOT DISTINCT FROM " + operand
	}
	filter := " WHERE " + strings.Join(conditions, " AND ")
	table := catalogRelation{database: proof.target.Catalog}.name(proof.target.Schema, proof.target.Table, true)
	plan := make([]reviewedStatement, 0, len(request.Changes))
	keys := make(map[[protocol.MaxDuckDBChangeColumns]string]struct{}, len(request.Changes))
	for _, change := range request.Changes {
		inserting := change.Kind == "insert"
		var primary [protocol.MaxDuckDBChangeColumns]string
		var original []reviewedArgument
		if !inserting {
			original = make([]reviewedArgument, len(columns))
			for i, cell := range change.Original {
				column := columns[i]
				if cell.Kind == "null" && !column.nullable {
					return nil, errReviewedWriteInvalid
				}
				original[i] = column.argument(cell)
				if column.primaryKey != 0 {
					primary[column.primaryKey-1] = original[i].text
				}
			}
		}
		names := make([]string, 0, len(change.Values))
		operands := make([]string, 0, len(change.Values))
		args := make([]reviewedArgument, 0, len(change.Values)+len(original))
		for _, assignment := range change.Values {
			i, exists := indexes[assignment.Column]
			if !exists {
				return nil, errReviewedWriteInvalid
			}
			column := columns[i]
			if column.generated {
				if !inserting || assignment.Value.Kind != "default" || !request.DuckDBDefaults {
					return nil, errReviewedWriteInvalid
				}
				continue
			}
			if assignment.Value.Kind == "default" {
				if !request.DuckDBDefaults || column.primaryKey != 0 || !column.hasDefault {
					return nil, errReviewedWriteInvalid
				}
				names = append(names, quoteCatalogIdentifier(column.name))
				operands = append(operands, "DEFAULT")
				continue
			}
			if (column.primaryKey != 0 && !inserting) || (assignment.Value.Kind == "null" && !column.nullable) {
				return nil, errReviewedWriteInvalid
			}
			arg := column.argument(assignment.Value)
			if column.primaryKey != 0 {
				primary[column.primaryKey-1] = arg.text
			}
			names = append(names, quoteCatalogIdentifier(column.name))
			operands = append(operands, column.operand())
			args = append(args, arg)
		}
		if _, duplicate := keys[primary]; duplicate {
			return nil, errReviewedWriteInvalid
		}
		keys[primary] = struct{}{}
		switch change.Kind {
		case "insert":
			plan = append(plan, reviewedStatement{kind: db.StatementTypeInsert, args: args,
				sql: "INSERT INTO " + table + " (" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(operands, ", ") + ")"})
		case "update":
			for i := range names {
				names[i] += " = " + operands[i]
			}
			plan = append(plan, reviewedStatement{kind: db.StatementTypeUpdate, args: append(args, original...),
				sql: "UPDATE " + table + " SET " + strings.Join(names, ", ") + filter})
		case "delete":
			plan = append(plan, reviewedStatement{kind: db.StatementTypeDelete, args: original, sql: "DELETE FROM " + table + filter})
		}
	}
	return plan, nil
}

func (column reviewedGridColumn) operand() string {
	if column.nativeType == "BLOB" {
		// The length-bearing text binder can represent even zero-length binary.
		return "system.main.from_base64(CAST(? AS VARCHAR))"
	}
	return "CAST(? AS " + column.nativeType + ")"
}

func (column reviewedGridColumn) argument(cell protocol.CellValue) reviewedArgument {
	arg := reviewedArgument{nativeType: column.nativeType, null: cell.Kind == "null"}
	if !arg.null {
		arg.text = *cell.Value
	}
	return arg
}
