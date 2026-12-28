package protocol

import (
	"strconv"
	"strings"

	"dbeer/helper/internal/tableedit"
	"github.com/google/uuid"
)

const DuckDBSearchPredicatesCapability = "duckdbSearchPredicatesV1"
const DuckDBSearchRelationsCapability = "duckdbSearchRelationsV1"
const DuckDBSearchPreviewCapability = "duckdbSearchPreviewV1"
const DuckDBSearchPreviewKind = "duckdbSearchPreview"
const DuckDBViewFiltersCapability = "duckdbViewFiltersV1"
const DuckDBValueSearchCapability = "duckdbValueSearchV1"
const DuckDBValueSearchPurpose = "valueSearch"
const DuckDBSearchMatchOpenCapability = "duckdbSearchMatchOpenV1"
const DuckDBSearchScalarMatchesCapability = "duckdbSearchScalarMatchesV1"

// ValidDuckDBSearchObservation checks the single stored value before it can
// carry a receipt. The adapter separately proves the key and file identity.
func (r Response) ValidDuckDBSearchObservation() bool {
	return len(r.Columns) == 1 && r.ValidDuckDBSearchCell(0)
}

// ValidDuckDBSearchCell also checks hidden components of an adapter-local
// compound key. Wire observations must always pass ValidDuckDBSearchObservation.
func (r Response) ValidDuckDBSearchCell(index int) bool {
	if r.Type != "query.result" || r.Truncated || r.RowCount != 1 || r.DisplayedRowCount != 1 ||
		r.SQL != "" || r.Source != nil || r.TransactionStatus != "idle" ||
		index < 0 || index >= len(r.Columns) || r.Columns[index].Index != index || r.Columns[index].Engine != "duckdb" ||
		len(r.Rows) != 1 || len(r.Rows[0]) != len(r.Columns) || r.Rows[0][index] == nil ||
		len(r.NativeValues) != 1 || len(r.NativeValues[0]) != len(r.Columns) {
		return false
	}
	cell := r.NativeValues[0][index]
	if cell.Value == nil || *cell.Value != *r.Rows[0][index] || len(*cell.Value) > 4096 || !cell.Valid() ||
		cell.Engine != "" && cell.Engine != "duckdb" || cell.NativeType != "" && cell.NativeType != r.Columns[index].NativeType {
		return false
	}
	value := *cell.Value
	if kind := DuckDBSearchKind(r.Columns[index].NativeType); kind != "" {
		normalized, ok := DuckDBSearchOperand(r.Columns[index].NativeType, value)
		return ok && normalized == value && cell.Kind == kind &&
			(kind != "native" || cell.Engine == "duckdb" && cell.NativeType == r.Columns[index].NativeType)
	}
	switch nativeType := r.Columns[index].NativeType; nativeType {
	case "TINYINT", "SMALLINT", "INTEGER", "BIGINT":
		width := map[string]int{"TINYINT": 8, "SMALLINT": 16, "INTEGER": 32, "BIGINT": 64}[nativeType]
		integer, err := strconv.ParseInt(value, 10, width)
		return cell.Kind == "integer" && err == nil && strconv.FormatInt(integer, 10) == value
	case "BLOB":
		return cell.Kind == "binary"
	case "VARCHAR":
		return cell.Kind == "text" && !strings.ContainsRune(value, 0)
	case "UUID":
		id, err := uuid.Parse(value)
		return err == nil && id.String() == value && cell.Kind == "native" && cell.Engine == "duckdb" && cell.NativeType == "UUID"
	default:
		precision, scale := duckDBChangeDecimalType(nativeType)
		return cell.Kind == "decimal" && tableedit.ValidDuckDBDecimalValue(value, precision, scale)
	}
}

func ValidDuckDBSearchMatchReceipt(receipt string) bool {
	if len(receipt) != 64 {
		return false
	}
	for _, ch := range receipt {
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}

// ValidDuckDBValueSearchCommand admits only table inventory and a first-page
// observation of one bound column on the dedicated native search connection.
func (c Command) ValidDuckDBValueSearchCommand() bool {
	return c.ValidDuckDBSearchCommand(false)
}

func (c Command) ValidDuckDBSearchCommand(extended bool) bool {
	return c.ValidDuckDBRelationSearch(extended, false)
}

func (c Command) ValidDuckDBRelationSearch(extended, relations bool) bool {
	return c.ValidDuckDBScopedSearch(extended, relations, false)
}

func (c Command) ValidDuckDBSearchPreview() bool {
	return c.Type == "catalog" && c.Catalog != nil && c.Catalog.Kind == DuckDBSearchPreviewKind &&
		c.Catalog.Valid() && ValidID(c.SessionID) && !strings.ContainsRune(c.SessionID, 0) &&
		ValidID(c.QueryID) && !strings.ContainsRune(c.QueryID, 0) && c.QueryID != c.Catalog.DuckDBSearchSourceQueryID &&
		c.ResultValues == NativeResultValuesFormat && !c.Stream && c.SQL == "" && c.Parameters == nil && c.Export == nil
}

func (c Command) ValidDuckDBScopedSearch(extended, relations, preview bool) bool {
	switch c.Type {
	case "cancel", "disconnect":
		return true
	case "catalog":
	default:
		return false
	}
	r := c.Catalog
	if r == nil || !r.Valid() || r.Cursor != "" || r.RelationshipScope != nil || r.Identity != "" ||
		r.Page != 0 || len(r.Sort) != 0 || len(r.Filters) != 0 {
		return false
	}
	selectable := r.ObjectKind == "table" || extended && relations && r.ObjectKind == "view"
	switch r.Kind {
	case "schemas":
		return c.ResultValues == ""
	case "objects", "columns":
		return selectable && c.ResultValues == ""
	case DuckDBSearchPreviewKind:
		return extended && relations && preview && c.ValidDuckDBSearchPreview()
	case "browse":
		if !selectable || c.ResultValues != NativeResultValuesFormat ||
			r.FilterExpression == nil {
			return false
		}
		filter, upper := r.FilterExpression.DuckDBSearchBounds()
		if filter == nil {
			return false
		}
		if upper != nil {
			return extended
		}
		return filter.NativeValue == nil && filter.SQLiteValue == nil && (filter.Value == nil || len(*filter.Value) <= 4096) &&
			(filter.Operator == "eq" || filter.Operator == "contains" || filter.Operator == "isNull")
	default:
		return false
	}
}
