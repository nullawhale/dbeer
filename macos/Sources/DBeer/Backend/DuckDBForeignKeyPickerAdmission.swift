import Foundation

enum DuckDBForeignKeyPickerAdmission {
    static let kind = "duckdbForeignKeyPicker"
    static let labelCapability = "duckdbForeignKeyLabelsV1"

    static func admits(_ request: CatalogRequest) -> Bool {
        guard request.kind == kind, request.schema == "main", request.object.map(ERTableID.validName) == true,
              request.objectKind == "table",
              request.duckDBForeignKeyPickerSourceQueryId.map({ BackendMessage.validID($0) && !$0.contains("\0") }) == true,
              (0...49).contains(request.page ?? 0), request.identity == nil, request.search == nil, request.cursor == nil,
              request.sort == nil, request.filters == nil, request.relationshipScope == nil, request.typeChange == nil,
              request.duckDBProfileSample == nil, request.duckDBIncomingSourceQueryId == nil else { return false }
        guard let expression = request.filterExpression else {
            return request.duckDBForeignKeyPickerType == nil && request.duckDBForeignKeyPickerLabel == nil
        }
        guard expression.isValid, let filter = expression.condition,
              filter.sqliteValue == nil, filter.nativeValue == nil,
              let text = filter.value else { return false }
        if let label = request.duckDBForeignKeyPickerLabel {
            return label && request.duckDBForeignKeyPickerType == "VARCHAR" && !text.isEmpty &&
                ["eq", "contains"].contains(filter.operator) && validFilter(text, type: "VARCHAR")
        }
        guard filter.operator == "eq" else { return false }
        if let native = request.duckDBForeignKeyPickerType {
            return validFilter(text, type: native)
        }
        guard (request.page ?? 0) == 0, let number = Int64(text) else { return false }
        return String(number) == text
    }

    static func validFilter(_ text: String, type: String) -> Bool {
        let value = ChangeValue(kind: type == "BLOB" ? "binary" : "text", value: text)
        let column = ResultColumn(index: 0, name: "key", engine: .duckdb, nativeType: type)
        return text.utf8.count <= 4_096 && !text.contains("\0") &&
            DuckDBReviewedWriteAdmission.editorValue(value, column: column, nullable: false) == value
    }
}
