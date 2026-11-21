import Foundation

enum DuckDBCatalogAdmission {
    static let catalogCapability = "duckdbCatalogV1"
    static let browseCapability = "duckdbBrowseV1"
    static let capabilities: Set<String> = [catalogCapability, browseCapability]

    static func admits(_ request: CatalogRequest, capabilities: Set<String>) -> Bool {
        guard capabilities.contains(catalogCapability), request.cursor == nil, request.typeChange == nil,
              request.relationshipScope == nil, request.identity?.isEmpty != false,
              request.sort?.isEmpty != false, request.filters?.isEmpty != false, request.filterExpression == nil,
              (request.kind == "search") == (request.search?.isEmpty == false) else { return false }
        let tableOrView = request.objectKind == "table" || request.objectKind == "view"
        switch request.kind {
        case "schemas":
            return request.schema == nil && request.object == nil && request.objectKind == nil && request.page == nil
        case "search":
            let validSchema = request.schema.map { !$0.isEmpty && $0.utf8.count <= 1_024 && !$0.contains("\0") } ?? true
            return validSchema && request.object == nil && request.objectKind == nil && request.page == nil
        case "objects":
            return tableOrView && request.schema?.isEmpty == false && request.object == nil && request.page == nil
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

    static func allowsConfiguration(_ configuration: TableBrowseConfiguration) -> Bool {
        configuration.filterExpression == nil && configuration.relationshipScope == nil && configuration.sort.isEmpty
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

    private static func quote(_ name: String) -> String {
        "\"" + name.replacingOccurrences(of: "\"", with: "\"\"") + "\""
    }
}
