package protocol

const DuckDBCatalogMetadataCapability = "duckdbCatalogMetadataV1"

// DuckDB pages only persistent table names and the ordered columns of a
// selected table. Other catalog selectors retain their existing owner route.
func DuckDBCatalogMetadataSelectorValid(selector CatalogRequest) bool {
	if !MetadataSelectorValid(selector) || selector.ObjectKind != "table" {
		return false
	}
	return selector.Kind == "objects" || selector.Kind == "columns"
}

func (c Command) ValidDuckDBCatalogMetadataCommand() bool {
	request := c.CatalogMetadata
	if request == nil || !request.Valid(c.Type) {
		return false
	}
	for _, selector := range request.Selectors {
		if !DuckDBCatalogMetadataSelectorValid(selector) {
			return false
		}
	}
	return true
}
