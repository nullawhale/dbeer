import Foundation

/// A bounded read on the original search owner. It never gives the caller
/// a row identity, editable source or independently restorable table tab.
struct DuckDBSearchPreview: Sendable {
    static let kind = "duckdbSearchPreview"
    static let capability = "duckdbSearchPreviewV1"

    let columns: [ResultColumn]
    let rows: [[String?]]
    let nativeValues: [[NativeValue]]

    static func admits(_ request: CatalogRequest) -> Bool {
        guard request.kind == kind, let source = request.duckDBSearchSourceQueryId,
              BackendMessage.validID(source), !source.contains("\0"),
              request.schema.map(ERTableID.validName) == true, request.object.map(ERTableID.validName) == true,
              request.objectKind == "view" || request.objectKind == "table",
              let filters = request.filterExpression,
              DuckDBSearchPredicates.bounds(filters, enabled: true) != nil else { return false }
        return request == CatalogRequest(kind: kind, schema: request.schema, object: request.object,
            objectKind: request.objectKind, filterExpression: filters, duckDBSearchSourceQueryId: source)
    }

    static func admits(_ command: BackendCommand) -> Bool {
        guard let session = command.sessionId, BackendMessage.validID(session), !session.contains("\0"),
              let query = command.queryId, BackendMessage.validID(query), !query.contains("\0"),
              let request = command.catalog, query != request.duckDBSearchSourceQueryId, admits(request) else { return false }
        return command == BackendCommand(type: "catalog", requestId: command.requestId, sessionId: session,
            queryId: query, catalog: request, resultValues: NativeValue.format)
    }

    init?(_ reply: BackendMessage, request: CatalogRequest) {
        guard Self.admits(request), reply.type == "query.result", reply.connected != false,
              let session = reply.sessionId, BackendMessage.validID(session),
              let query = reply.queryId, BackendMessage.validID(query), query != request.duckDBSearchSourceQueryId,
              reply.transactionStatus == .idle, reply.commandTag == "SELECT", reply.streamed != true,
              reply.sqliteValues == nil, reply.storageTokens == nil, reply.source == nil, reply.sql == nil,
              reply.resultSets == nil, reply.duckdbSearchMatch == nil, reply.nextCursor == nil, reply.truncated != true,
              let columns = reply.columns, !columns.isEmpty, Set(columns.map { Data($0.name.utf8) }).count == columns.count,
              columns.enumerated().allSatisfy({ $0.offset == $0.element.index && $0.element.engine == .duckdb }),
              let rows = reply.rows, (1...200).contains(rows.count),
              reply.rowCount == Int64(rows.count), reply.displayedRowCount == rows.count,
              let matrix = reply.nativeValues, NativeValue.validMatrix(matrix, rows: rows.count, columns: columns.count),
              let expression = request.filterExpression, let (filter, upper) = DuckDBSearchPredicates.bounds(expression, enabled: true),
              let index = columns.firstIndex(where: { $0.name.utf8.elementsEqual(filter.column.utf8) }),
              DuckDBSearchPredicates.accepts(expression, columns: [["name": filter.column, "nativeType": columns[index].nativeType]], enabled: true)
        else { return nil }
        for (row, cells) in zip(rows, matrix) {
            guard row.count == columns.count,
                  columns.indices.allSatisfy({ offset in
                      cells[offset].matches(columns[offset]) && (cells[offset].kind == "null") == (row[offset] == nil)
                  }),
                  DuckDBValueSearchAdmission.matches(cells[index], display: row[index], type: columns[index].nativeType,
                                                     filter: filter, upper: upper) else { return nil }
        }
        self.columns = columns
        self.rows = rows
        self.nativeValues = matrix
    }
}
