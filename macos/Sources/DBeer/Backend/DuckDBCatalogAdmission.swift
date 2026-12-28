import Foundation

enum DuckDBCatalogAdmission {
    static let catalogCapability = "duckdbCatalogV1"
    static let browseCapability = "duckdbBrowseV1"
    static let filterCapability = "duckdbBrowseFiltersV1"
    static let viewFilterCapability = "duckdbViewFiltersV1"
    static let sortCapability = "duckdbBrowseSortV1"
    static let exactCapability = "duckdbExactBrowseV1"
    static let cursorCapability = "duckdbBrowseCursorV1"
    static let maximumSortColumns = 8
    static let metadataCapability = "duckdbCatalogMetadataV1"
    static let relationMetadataCapability = "duckdbRelationMetadataV1"
    static let completionCapability = "duckdbJoinCompletionV1"
    static let discoveryCapability = "duckdbERDiscoveryV1"
    static let keyMetadataCapability = "duckdbKeyMetadataV1"
    static let indexCapability = "duckdbIndexCatalogV1"
    static let capabilities: Set<String> = [catalogCapability, browseCapability, filterCapability]
    static let sampleCapability = "duckdbFreshSampleV1"
    static let sampleKind = "duckdbProfileSample"
    static let sampleRowLimit = 1_000
    static let sampleCapabilities: Set<String> = [catalogCapability, browseCapability, sampleCapability, NativeValue.capability]
    static let negotiatedCapabilities = capabilities.union([
        indexCapability, metadataCapability, sampleCapability, sortCapability, DuckDBIncomingRelationsAdmission.capability,
        DuckDBIncomingRelationsAdmission.exactCapability, viewFilterCapability,
        DuckDBProfileRepresentations.capability, DuckDBStorageInfoAdmission.managedCapability,
        DuckDBStorageInfoAdmission.capability, completionCapability, discoveryCapability, exactCapability, cursorCapability,
        keyMetadataCapability, relationMetadataCapability, DuckDBSchemaWatchAdmission.readOnlySourceCapability,
    ])

    static func validSampleIdentifier(_ name: String) -> Bool {
        !name.isEmpty && name.utf8.count <= 1_024 && !name.contains("\0")
    }

    static func sampleValueKind(_ column: ResultColumn, extended: Bool = false) -> String? {
        guard column.engine == .duckdb, validSampleIdentifier(column.name) else { return nil }
        switch column.nativeType {
        case "BOOLEAN": return "boolean"
        case "BLOB": return "binary"
        case "VARCHAR": return "text"
        default:
            if integerWidths[column.nativeType] != nil { return "integer" }
            if extended, column.nativeType == "UUID" { return "native" }
            if extended, let kind = DuckDBSearchPredicates.kind(column.nativeType) { return kind }
            return decimalType(column.nativeType) != nil ? "decimal" : nil
        }
    }

    static func validSampleValue(_ cell: NativeValue, column: ResultColumn, kind: String) -> Bool {
        guard cell.matches(column), cell.kind == "null" || cell.kind == kind else { return false }
        if cell.kind == "null" { return true }
        guard let value = cell.value else { return false }
        if kind == "native" && (cell.engine != "duckdb" || cell.nativeType != column.nativeType) { return false }
        if column.nativeType == "UUID" { return UUID(uuidString: value)?.uuidString.lowercased() == value }
        if DuckDBSearchPredicates.kind(column.nativeType) != nil {
            return DuckDBSearchPredicates.canonical(value, as: column.nativeType) == value
        }
        return true
    }

    static func supportsExact(_ capabilities: Set<String>) -> Bool {
        capabilities.contains(exactCapability) && supportsFilters(capabilities) && supportsSorting(capabilities) &&
            sampleCapabilities.isSubset(of: capabilities)
    }

    static func validCursor(_ value: String) -> Bool {
        value.utf8.count == 64 && value.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) }
    }

    static func admitsSample(_ request: CatalogRequest) -> Bool {
        request.kind == sampleKind && request.duckDBProfileSample?.isValid == true &&
            request.schema.map(validSampleIdentifier) == true && request.object.map(validSampleIdentifier) == true &&
            request.objectKind == "table" && request.identity == nil && request.search == nil && request.page == nil &&
            request.cursor == nil && request.sort == nil && request.filters == nil && request.filterExpression == nil &&
            request.typeChange == nil && request.relationshipScope == nil
    }

    static func supportsPagedMetadata(_ selector: CatalogRequest, capabilities: Set<String>) -> Bool {
        guard capabilities.contains(metadataCapability), capabilities.contains("catalogMetadataV1"), selector.supportsMetadataPaging else { return false }
        if capabilities.isSuperset(of: [relationMetadataCapability, indexCapability]) {
            switch selector.kind {
            case "search": return true
            case "objects" where selector.objectKind == "view": return true
            case "columns" where selector.objectKind == "view" || (selector.objectKind ?? "").isEmpty: return true
            case "indexes": return selector.objectKind == "table"
            default: break
            }
        }
        if selector.kind == "schemas" || selector.kind == "referencingTables" {
            return capabilities.contains(discoveryCapability) && (selector.kind == "schemas" || selector.objectKind == "table")
        }
        if selector.kind == "keys" || selector.kind == "foreignKeys" {
            return capabilities.contains(keyMetadataCapability) && selector.objectKind == "table"
        }
        return selector.objectKind == "table" && ["objects", "columns"].contains(selector.kind)
    }

    static func supportsFilters(_ capabilities: Set<String>) -> Bool {
        Self.capabilities.isSubset(of: capabilities) && capabilities.contains("browseFilterTreeV1")
    }

    static func supportsViewFilters(_ capabilities: Set<String>) -> Bool {
        capabilities.contains(viewFilterCapability) && capabilities.contains(duckDBReadOnlyCapability) && supportsExact(capabilities)
    }

    static func supportsSorting(_ capabilities: Set<String>) -> Bool {
        capabilities.isSuperset(of: [catalogCapability, browseCapability, sortCapability])
    }

    private static func validSort(_ sort: [CatalogSort]) -> Bool {
        sort.count <= maximumSortColumns && Set(sort.map { Data($0.column.utf8) }).count == sort.count &&
            sort.allSatisfy { validSampleIdentifier($0.column) && ["asc", "desc"].contains($0.direction) }
    }

    static func isSortable(_ name: String, columns: [[String: String]], extended: Bool = false) -> Bool {
        let matches = columns.filter { $0["name"] == name }
        guard matches.count == 1, let column = matches.first, column["name"]?.utf8.elementsEqual(name.utf8) == true,
              (column["generated"] ?? "").isEmpty,
              let type = column["nativeType"] else { return false }
        return type == "VARCHAR" || integerWidths[type] != nil || decimalType(type) != nil ||
            extended && (type == "UUID" || type == "BLOB" || DuckDBSearchPredicates.kind(type) != nil)
    }

    static func sortsMatchColumns(_ sorts: [CatalogSort], table: TableReference, columns: [[String: String]], extended: Bool = false) -> Bool {
        sorts.isEmpty || validSort(sorts) && hasStablePageOrder(table, columns: columns) &&
            sorts.allSatisfy { isSortable($0.column, columns: columns, extended: extended) }
    }

    static func admits(_ request: CatalogRequest, capabilities: Set<String>) -> Bool {
        if request.kind == DuckDBSearchPreview.kind || request.duckDBSearchSourceQueryId != nil {
            return capabilities == DuckDBValueSearchAdmission.previewOwnerCapabilities && DuckDBSearchPreview.admits(request)
        }
        if request.kind == DuckDBForeignKeyPickerAdmission.kind || request.duckDBForeignKeyPickerSourceQueryId != nil ||
            request.duckDBForeignKeyPickerType != nil || request.duckDBForeignKeyPickerLabel != nil {
            return DuckDBReviewedWriteAdmission.supportsForeignKeyPicker(capabilities) &&
                (request.duckDBForeignKeyPickerType == nil || DuckDBReviewedWriteAdmission.supportsTableRows(capabilities)) &&
                (request.duckDBForeignKeyPickerLabel == nil || capabilities.contains(DuckDBForeignKeyPickerAdmission.labelCapability)) &&
                DuckDBForeignKeyPickerAdmission.admits(request)
        }
        if request.kind == DuckDBStorageInfoAdmission.kind {
            return DuckDBStorageInfoAdmission.supports(capabilities) && DuckDBStorageInfoAdmission.admits(request)
        }
        if DuckDBIncomingRelationsAdmission.includes(request.kind) {
            if request.kind == DuckDBIncomingRelationsAdmission.exactKind, !DuckDBIncomingRelationsAdmission.supportsExact(capabilities) { return false }
            return DuckDBIncomingRelationsAdmission.ownerCapabilities.isSubset(of: capabilities) &&
                DuckDBIncomingRelationsAdmission.admits(request)
        }
        if request.kind == sampleKind {
            return sampleCapabilities.isSubset(of: capabilities) && admitsSample(request)
        }
        if let cursor = request.cursor {
            guard request.kind == "browse", request.objectKind == "table", (request.page ?? 0) == 0,
                  capabilities.contains(cursorCapability), supportsExact(capabilities), validCursor(cursor) else { return false }
        }
        guard request.duckDBIncomingSourceQueryId == nil, request.duckDBProfileSample == nil, capabilities.contains(catalogCapability), request.typeChange == nil,
              request.relationshipScope == nil, request.identity?.isEmpty != false,
              (request.kind == "search") == (request.search?.isEmpty == false) else { return false }
        if let sort = request.sort, !sort.isEmpty {
            guard request.kind == "browse", request.objectKind == "table", supportsSorting(capabilities), validSort(sort) else { return false }
        }
        let hasFilters = request.filters?.isEmpty == false || request.filterExpression != nil
        if hasFilters {
            let searchableView = request.objectKind == "view" && (request.page ?? 0) == 0 && request.cursor == nil &&
                (capabilities == DuckDBValueSearchAdmission.relationOwnerCapabilities ||
                 capabilities == DuckDBValueSearchAdmission.previewOwnerCapabilities || supportsViewFilters(capabilities))
            guard request.kind == "browse", request.objectKind == "table" || searchableView, supportsFilters(capabilities),
                  request.filterExpression == nil || request.filters?.isEmpty != false,
                  let expression = request.filterExpression ?? CatalogFilterExpression.conjunction(request.filters ?? []),
                  allowsExpression(expression) else { return false }
        }
        let tableOrView = request.objectKind == "table" || request.objectKind == "view"
        switch request.kind {
        case "completion":
            return capabilities.contains(completionCapability) &&
                (request == CatalogRequest(kind: "completion") || request == CatalogRequest(kind: "completion", page: 0))
        case "schemas":
            return request.schema == nil && request.object == nil && request.objectKind == nil && request.page == nil
        case "search":
            let validSchema = request.schema.map { !$0.isEmpty && $0.utf8.count <= 1_024 && !$0.contains("\0") } ?? true
            return validSchema && request.object == nil && request.objectKind == nil && request.page == nil
        case "objects":
            return tableOrView && request.schema?.isEmpty == false && request.object == nil && request.page == nil
        case "indexes":
            return capabilities.contains(indexCapability) && request.objectKind == "table" &&
                request.schema?.isEmpty == false && request.object?.isEmpty == false && request.page == nil
        case "columns", "keys", "foreignKeys", "definition", "name", "select":
            return (tableOrView || request.kind == "columns" && request.objectKind == nil) &&
                request.schema?.isEmpty == false && request.object?.isEmpty == false && request.page == nil
        case "browse":
            return capabilities.contains(browseCapability) && tableOrView && request.schema?.isEmpty == false &&
                request.object?.isEmpty == false && (0...1_000_000).contains(request.page ?? 0)
        default:
            return false
        }
    }

    static func allowsConfiguration(_ configuration: TableBrowseConfiguration, tableKind: String? = nil,
                                    capabilities: Set<String> = []) -> Bool {
        guard configuration.relationshipScope == nil,
              configuration.sort.isEmpty || tableKind == "table" && supportsSorting(capabilities) && validSort(configuration.sort) else { return false }
        guard let expression = configuration.filterExpression else { return true }
        return (tableKind == "table" || tableKind == "view" && supportsViewFilters(capabilities)) &&
            supportsFilters(capabilities) && allowsExpression(expression)
    }

    private static func allowsExpression(_ expression: CatalogFilterExpression) -> Bool {
        expression.isValid && !expression.hasNativeOperands && !expression.hasSQLiteOperands &&
            conditions(in: expression).reduce(0) { $0 + ($1.value?.utf8.count ?? 0) } <= 1_024 * 1_024
    }

    private static func conditions(in expression: CatalogFilterExpression) -> [CatalogFilter] {
        if let condition = expression.condition { return [condition] }
        return (expression.children ?? []).flatMap(conditions(in:))
    }

    static func filtersMatchColumns(_ expression: CatalogFilterExpression?, columns: [[String: String]], extended: Bool = false) -> Bool {
        guard let expression else { return true }
        guard allowsExpression(expression) else { return false }
        return conditions(in: expression).allSatisfy { condition in
            let matches = columns.filter { ($0["name"] ?? "").utf8.elementsEqual(condition.column.utf8) }
            guard matches.count == 1, let column = matches.first, (column["generated"] ?? "").isEmpty,
                  let type = column["nativeType"], filterOperators(for: type, extended: extended).contains(condition.operator) else { return false }
            guard let value = condition.value else { return ["isNull", "isNotNull"].contains(condition.operator) }
            if let width = integerWidths[type] {
                guard let integer = Int64(value), String(integer) == value else { return false }
                if width == 64 { return true }
                let limit: Int64 = 1 << (width - 1)
                return (-limit..<limit).contains(integer)
            }
            if let decimal = decimalType(type) { return exactDecimal(value, precision: decimal.0, scale: decimal.1) }
            if type == "UUID" { return UUID(uuidString: value)?.uuidString.lowercased() == value }
            if type == "BLOB" { return Data(base64Encoded: value)?.base64EncodedString() == value }
            if DuckDBSearchPredicates.kind(type) != nil { return extended && DuckDBSearchPredicates.canonical(value, as: type) != nil }
            return true
        }
    }

    static func filterOperators(for type: String, extended: Bool = false) -> Set<String> {
        let comparison: Set<String> = ["eq", "ne", "isNull", "isNotNull"]
        if integerWidths[type] != nil || decimalType(type) != nil { return comparison.union(["lt", "lte", "gt", "gte"]) }
        if type == "VARCHAR" { return comparison.union(["contains"]) }
        if extended, let kind = DuckDBSearchPredicates.kind(type) {
            return kind == "boolean" ? comparison : comparison.union(["lt", "lte", "gt", "gte"])
        }
        return ["BLOB", "UUID"].contains(type) ? comparison : []
    }

    private static let integerWidths = ["TINYINT": 8, "SMALLINT": 16, "INTEGER": 32, "BIGINT": 64]

    static func decimalType(_ name: String) -> (Int, Int)? {
        guard name.hasPrefix("DECIMAL("), name.hasSuffix(")") else { return nil }
        let parts = name.dropFirst(8).dropLast().split(separator: ",", omittingEmptySubsequences: false)
        guard parts.count == 2, let precision = Int(parts[0]), let scale = Int(parts[1]),
              (1...38).contains(precision), (0...precision).contains(scale), name == "DECIMAL(\(precision),\(scale))" else { return nil }
        return (precision, scale)
    }

    private static func exactDecimal(_ value: String, precision: Int, scale: Int) -> Bool {
        let unsigned = value.first == "-" ? value.dropFirst() : value[...]
        let parts = unsigned.split(separator: ".", omittingEmptySubsequences: false)
        guard (1...2).contains(parts.count), let whole = parts.first, !whole.isEmpty,
              whole == "0" || whole.first != "0" && whole.utf8.count <= precision - scale,
              parts.count == 1 || (!parts[1].isEmpty && parts[1].utf8.count <= scale) else { return false }
        return parts.allSatisfy { $0.utf8.allSatisfy { (48...57).contains($0) } }
    }

    static func hasStablePageOrder(_ table: TableReference, columns: [[String: String]]) -> Bool {
        guard table.kind == "table" else { return false }
        let keys = columns.filter { (Int($0["primaryKey"] ?? "") ?? 0) > 0 }
        guard !keys.isEmpty, keys.count <= 32,
              keys.allSatisfy({ $0["nullable"] == "false" && $0["name"]?.isEmpty == false }) else { return false }
        return keys.compactMap { Int($0["primaryKey"] ?? "") }.sorted() == Array(1...keys.count) &&
            Set(keys.compactMap { $0["name"].map { Data($0.utf8) } }).count == keys.count
    }

    static func generatedText(kind: String, schema: String, object: String, reply: BackendMessage) -> String? {
        guard ["name", "select"].contains(kind), reply.truncated != true, (reply.displayNotice ?? "").isEmpty,
              reply.rowCount.map({ $0 == 1 }) ?? true,
              reply.catalogRecords.count == 1, let row = reply.catalogRecords.first else { return nil }
        let schemaQualifier = quote(schema) + "."
        let qualified = schemaQualifier + quote(object)
        // A catalog and one of its schemas can have the same name.
        let names = [qualified, schemaQualifier + qualified]
        let expected = kind == "select" ? names.map { "SELECT * FROM " + $0 + " LIMIT 200" } : names
        guard let text = row[kind == "select" ? "sql" : "name"],
              expected.contains(where: { $0.utf8.elementsEqual(text.utf8) }) else { return nil }
        return text
    }

    static func quote(_ name: String) -> String {
        "\"" + name.replacingOccurrences(of: "\"", with: "\"\"") + "\""
    }
}
