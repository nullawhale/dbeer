import Foundation

enum DuckDBValueSearchAdmission {
    static let capability = "duckdbValueSearchV1"
    static let purpose = "valueSearch"
    static let reopenCapability = "duckdbSearchMatchOpenV1"
    static let ownerCapabilities = DuckDBCatalogAdmission.capabilities.union([
        "catalog", "cancel", "serverReadOnly", "duckdbReadOnlyV1", "browseFilterTreeV1", NativeValue.capability, capability
    ])

    static let reopenOwnerCapabilities = ownerCapabilities.union([reopenCapability])

    static func validMatchReceipt(_ receipt: String) -> Bool {
        receipt.utf8.count == 64 && receipt.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) }
    }

    static func authorizesMatch(_ reply: BackendMessage, request: CatalogRequest) -> Bool {
        guard let expression = request.filterExpression, let condition = expression.condition, let chosen = condition.value,
              let key = Int64(chosen), String(key) == chosen, condition.operator == "eq",
              let receipt = reply.duckdbSearchMatch, validMatchReceipt(receipt), reply.truncated != true, reply.rowCount == 1,
              reply.displayedRowCount == 1 else { return false }
        return count(reply, column: condition.column, nativeType: "BIGINT", predicate: expression) == 1
    }

    static func retainsMatch(_ reply: BackendMessage, filter: CatalogFilter) -> Bool {
        guard let expected = filter.value, let columns = reply.columns,
              let index = columns.firstIndex(where: { $0.name.utf8.elementsEqual(filter.column.utf8) }),
              columns[index].nativeType == "BIGINT", columns[index].engine == .duckdb,
              reply.type == "query.result", reply.transactionStatus == .idle, reply.connected != false,
              reply.source == nil, reply.duckdbSearchMatch == nil, reply.nextCursor == nil,
              reply.truncated != true, reply.rowCount == 1, reply.displayedRowCount == 1,
              let rows = reply.rows, rows.count == 1, rows[0].count == columns.count, rows[0][index] == expected,
              let typed = reply.nativeValues, typed.count == 1, typed[0].count == columns.count else { return false }
        return typed[0][index].kind == "integer" && typed[0][index].value == expected
    }

    static func allows(_ profile: SavedConnection) -> Bool {
        profile.engine != .duckdb || profile.settings(password: "").hasValidNativeFields && profile.duckdb?.reviewedWrites == false
    }

    static func admits(_ command: BackendCommand) -> Bool {
        switch command.type {
        case "cancel", "disconnect":
            return true
        case "catalog":
            guard let request = command.catalog, (request.page ?? 0) == 0, request.filters?.isEmpty != false,
                  DuckDBCatalogAdmission.admits(request, capabilities: ownerCapabilities) else { return false }
            switch request.kind {
            case "schemas":
                return command.resultValues == nil
            case "objects", "columns":
                return request.objectKind == "table" && command.resultValues == nil
            case "browse":
                guard request.objectKind == "table", command.resultValues == NativeValue.format,
                      let expression = request.filterExpression, expression.kind == "condition",
                      let filter = expression.condition else { return false }
                return (filter.value?.utf8.count ?? 0) <= 4_096 && ["eq", "contains", "isNull"].contains(filter.operator)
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
              let filter = predicate.condition else { return nil }
        let typed = reply.nativeValues ?? []
        guard typed.count == display.count,
              NativeValue.validMatrix(typed, rows: display.count, columns: 1),
              zip(display, typed).allSatisfy({ row, cells in
                  row.count == 1 && matches(cells[0], display: row[0], type: nativeType, filter: filter)
              }) else { return nil }
        return display.count
    }

    private static func matches(_ cell: NativeValue, display: String?, type: String, filter: CatalogFilter) -> Bool {
        if filter.operator == "isNull" { return cell.kind == "null" && display == nil }
        guard let value = cell.value, let operand = filter.value, display?.utf8.elementsEqual(value.utf8) == true else { return false }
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
            return type.hasPrefix("DECIMAL(") && cell.kind == "decimal" && canonicalDecimal(value) == canonicalDecimal(operand)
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
