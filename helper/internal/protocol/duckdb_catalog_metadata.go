package protocol

const DuckDBCatalogMetadataCapability = "duckdbCatalogMetadataV1"
const DuckDBERDiscoveryCapability = "duckdbERDiscoveryV1"
const DuckDBKeyMetadataCapability = "duckdbKeyMetadataV1"
const DuckDBRelationMetadataCapability = "duckdbRelationMetadataV1"

// Inventory, columns and search share the same top-level persistent
// relations as the ordinary catalog. Indexes and keys require a table.
func DuckDBCatalogMetadataSelectorValid(selector CatalogRequest) bool {
	if !MetadataSelectorValid(selector) {
		return false
	}
	return DuckDBRelationMetadataSelector(selector) || selector.Kind == "schemas" || selector.ObjectKind == "table" &&
		(selector.Kind == "objects" || selector.Kind == "columns" || selector.Kind == "referencingTables" ||
			selector.Kind == "keys" || selector.Kind == "foreignKeys")
}

func DuckDBRelationMetadataSelector(selector CatalogRequest) bool {
	switch selector.Kind {
	case "search":
		return true
	case "objects":
		return selector.ObjectKind == "view"
	case "columns":
		return selector.ObjectKind == "view" || selector.ObjectKind == ""
	case "indexes":
		return selector.ObjectKind == "table"
	}
	return false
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
