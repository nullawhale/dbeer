package protocol

const DuckDBValueSearchCapability = "duckdbValueSearchV1"
const DuckDBValueSearchPurpose = "valueSearch"
const DuckDBSearchMatchOpenCapability = "duckdbSearchMatchOpenV1"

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
	switch c.Type {
	case "cancel", "disconnect":
		return true
	case "catalog":
	default:
		return false
	}
	r := c.Catalog
	if r == nil || !r.Valid() || r.Cursor != "" || r.RelationshipScope != nil ||
		r.Page != 0 || len(r.Sort) != 0 || len(r.Filters) != 0 {
		return false
	}
	switch r.Kind {
	case "schemas":
		return c.ResultValues == ""
	case "objects", "columns":
		return r.ObjectKind == "table" && c.ResultValues == ""
	case "browse":
		if r.ObjectKind != "table" || c.ResultValues != NativeResultValuesFormat ||
			r.FilterExpression == nil || r.FilterExpression.Kind != "condition" {
			return false
		}
		filter := r.FilterExpression.Condition
		return filter.NativeValue == nil && filter.SQLiteValue == nil && (filter.Value == nil || len(*filter.Value) <= 4096) &&
			(filter.Operator == "eq" || filter.Operator == "contains" || filter.Operator == "isNull")
	default:
		return false
	}
}
