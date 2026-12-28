import Foundation

enum DuckDBValueSearchAdmission {
    static let capability = "duckdbValueSearchV1"
    static let purpose = "valueSearch"
    static let reopenCapability = "duckdbSearchMatchOpenV1"
    static let scalarCapability = "duckdbSearchScalarMatchesV1"
    static let relationCapability = "duckdbSearchRelationsV1"
    static let ownerCapabilities = DuckDBCatalogAdmission.capabilities.union([
        "catalog", "cancel", "serverReadOnly", "duckdbReadOnlyV1", "browseFilterTreeV1", NativeValue.capability, capability
    ])

    static let reopenOwnerCapabilities = ownerCapabilities.union([reopenCapability])
    static let scalarOwnerCapabilities = reopenOwnerCapabilities.union([scalarCapability])
    static let extendedOwnerCapabilities = scalarOwnerCapabilities.union([DuckDBSearchPredicates.capability])
    static let relationOwnerCapabilities = extendedOwnerCapabilities.union([relationCapability])
    static let previewOwnerCapabilities = relationOwnerCapabilities.union([DuckDBSearchPreview.capability])

    static func validOwner(_ capabilities: [String]) -> Bool {
        let offered = Set(capabilities)
        return capabilities.count == offered.count &&
            [ownerCapabilities, reopenOwnerCapabilities, scalarOwnerCapabilities, extendedOwnerCapabilities, relationOwnerCapabilities, previewOwnerCapabilities].contains(offered)
    }

    static func validMatchReceipt(_ receipt: String) -> Bool {
        receipt.utf8.count == 64 && receipt.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) }
    }

    static func authorizesMatch(_ reply: BackendMessage, request: CatalogRequest, scalarKeys: Bool = false, extended: Bool = false) -> Bool {
        guard request.kind == "browse", request.objectKind == "table", (request.page ?? 0) == 0,
              let expression = request.filterExpression, expression.kind == "condition", let condition = expression.condition,
              let chosen = condition.value, chosen.utf8.count <= 4_096, condition.operator == "eq",
              let type = reply.columns?.first?.nativeType, scalarKeys || type == "BIGINT",
              DuckDBSearchPredicates.accepts(expression, columns: [["name": condition.column, "nativeType": type]], enabled: extended),
              reply.transactionStatus == .idle, reply.nextCursor == nil,
              let receipt = reply.duckdbSearchMatch, validMatchReceipt(receipt), reply.truncated != true, reply.rowCount == 1,
              reply.displayedRowCount == 1 else { return false }
        return count(reply, column: condition.column, nativeType: type, predicate: expression) == 1
    }

    static func verifiesPrimaryKey(_ columns: [[String: String]], filter: CatalogFilter, nativeType: String,
                                   compound: Bool) -> Bool {
        guard filter.operator == "eq", columns.allSatisfy({ column in
            guard let raw = column["primaryKey"], let position = Int(raw) else { return false }
            return (0...32).contains(position) && String(position) == raw
        }) else { return false }
        let keys = columns.filter { $0["primaryKey"] != "0" }
        guard (1...(compound ? 32 : 1)).contains(keys.count),
              Set(keys.compactMap { $0["primaryKey"] }) == Set((1...keys.count).map { String($0) }),
              Set(keys.compactMap { $0["name"].map { Data($0.utf8) } }).count == keys.count,
              keys.allSatisfy({ key in
                  guard let type = key["nativeType"] else { return false }
                  return key["nullable"] == "false" && (key["generated"] ?? "").isEmpty &&
                      DuckDBCatalogAdmission.filterOperators(for: type, extended: true).contains("eq")
              }) else { return false }
        return keys.contains { $0["name"]?.utf8.elementsEqual(filter.column.utf8) == true && $0["nativeType"] == nativeType }
    }

    static func retainsMatch(_ reply: BackendMessage, filter: CatalogFilter, nativeType: String) -> Bool {
        guard filter.operator == "eq", let columns = reply.columns else { return false }
        let matchesByName = columns.indices.filter { columns[$0].name.utf8.elementsEqual(filter.column.utf8) }
        guard matchesByName.count == 1, let index = matchesByName.first,
              columns[index].index == index, columns[index].nativeType == nativeType, columns[index].engine == .duckdb,
              reply.type == "query.result", reply.transactionStatus == .idle, reply.connected != false,
              reply.source == nil, reply.duckdbSearchMatch == nil, reply.nextCursor == nil,
              reply.truncated != true, reply.rowCount == 1, reply.displayedRowCount == 1,
              let rows = reply.rows, rows.count == 1, rows[0].count == columns.count,
              let typed = reply.nativeValues, typed.count == 1, typed[0].count == columns.count else { return false }
        return matches(typed[0][index], display: rows[0][index], type: nativeType, filter: filter)
    }

    static func allows(_ profile: SavedConnection) -> Bool {
        profile.engine != .duckdb || profile.settings(password: "").hasValidNativeFields && profile.duckdb?.reviewedWrites == false
    }

    static func admits(_ command: BackendCommand, extended: Bool = false, relations: Bool = false, preview: Bool = false) -> Bool {
        switch command.type {
        case "cancel", "disconnect":
            return true
        case "catalog":
            let views = extended && relations
            if command.catalog?.kind == DuckDBSearchPreview.kind {
                return views && preview && DuckDBSearchPreview.admits(command)
            }
            guard let request = command.catalog, (request.page ?? 0) == 0, request.filters?.isEmpty != false,
                  DuckDBCatalogAdmission.admits(request, capabilities: views ? relationOwnerCapabilities : ownerCapabilities) else { return false }
            let selectable = request.objectKind == "table" || views && request.objectKind == "view"
            switch request.kind {
            case "schemas":
                return command.resultValues == nil
            case "objects", "columns":
                return selectable && command.resultValues == nil
            case "browse":
                guard selectable, command.resultValues == NativeValue.format,
                      let expression = request.filterExpression else { return false }
                return DuckDBSearchPredicates.bounds(expression, enabled: extended) != nil
            default:
                return false
            }
        default:
            return false
        }
    }

    static func count(_ reply: BackendMessage, column name: String, nativeType: String,
                      predicate: CatalogFilterExpression) -> Int? {
        guard reply.type == "query.result", reply.connected != false, reply.sql == nil, reply.source == nil,
              let columns = reply.columns, columns.count == 1, let column = columns.first,
              column.index == 0, column.engine == .duckdb, column.name.utf8.elementsEqual(name.utf8), column.nativeType == nativeType,
              let display = reply.rows, display.count <= 200, let count = reply.rowCount, (Int64(display.count)...200).contains(count),
              reply.truncated == true || count == Int64(display.count),
              let (filter, upper) = DuckDBSearchPredicates.bounds(predicate, enabled: true),
              filter.column.utf8.elementsEqual(name.utf8),
              DuckDBSearchPredicates.accepts(predicate, columns: [["name": name, "nativeType": nativeType]], enabled: true) else { return nil }
        let typed = reply.nativeValues ?? []
        guard typed.count == display.count,
              NativeValue.validMatrix(typed, rows: display.count, columns: 1),
              zip(display, typed).allSatisfy({ row, cells in
                  row.count == 1 && matches(cells[0], display: row[0], type: nativeType, filter: filter, upper: upper)
              }) else { return nil }
        return display.count
    }

    static func matches(_ cell: NativeValue, display: String?, type: String, filter: CatalogFilter, upper: CatalogFilter? = nil) -> Bool {
        guard cell.engine == nil || cell.engine == "duckdb", cell.nativeType == nil || cell.nativeType == type else { return false }
        if filter.operator == "isNull" { return cell.kind == "null" && display == nil }
        guard let value = cell.value, let operand = filter.value, display?.utf8.elementsEqual(value.utf8) == true else { return false }
        if let upper {
            return DuckDBSearchPredicates.matchesInterval(cell, value: value, type: type, lower: operand, upper: upper)
        }
        if DuckDBSearchPredicates.kind(type) != nil {
            return DuckDBSearchPredicates.matchesCell(cell, type: type, value: value) &&
                DuckDBSearchPredicates.canonical(operand, as: type) == value
        }
        if filter.operator == "contains" {
            return type == "VARCHAR" && cell.kind == "text" &&
                (operand.isEmpty || Data(value.utf8).range(of: Data(operand.utf8)) != nil)
        }
        switch type {
        case "VARCHAR":
            return cell.kind == "text" && value.utf8.elementsEqual(operand.utf8)
        case "BLOB":
            return cell.kind == "binary" && value == operand
        case "UUID":
            return cell.kind == "native" && cell.engine == "duckdb" && cell.nativeType == "UUID" && value == operand
        case "TINYINT", "SMALLINT", "INTEGER", "BIGINT":
            return cell.kind == "integer" && value == operand
        default:
            guard let (_, scale) = DuckDBCatalogAdmission.decimalType(type), cell.kind == "decimal" else { return false }
            let fraction = value.firstIndex(of: ".").map { value[value.index(after: $0)...].utf8.count } ?? 0
            return fraction == scale && canonicalDecimal(value) == canonicalDecimal(operand)
        }
    }

    private static func canonicalDecimal(_ text: String) -> String {
        var value = text
        if value.contains(".") {
            while value.last == "0" { value.removeLast() }
            if value.last == "." { value.removeLast() }
        }
        return value == "-0" ? "0" : value
    }
}
