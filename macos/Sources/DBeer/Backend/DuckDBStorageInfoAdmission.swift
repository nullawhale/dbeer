import Foundation

enum DuckDBStorageInfoAdmission {
    static let capability = "duckdbStorageInfoV1"
    static let kind = "duckdbStorageInfo"
    static let ownerCapabilities: Set<String> = [capability, DuckDBCatalogAdmission.catalogCapability, "duckdbReadOnlyV1", "serverReadOnly"]
    static let limit = 200
    static let partialNotice = "Additional native storage segments were omitted."
    private static let fields = ["rowGroup", "column", "columnId", "columnPath", "segment", "segmentType", "rowOffset",
                                 "entryCount", "compression", "hasUpdates", "persistent"]
    static let displayColumns = ["Row Group", "Column", "Column ID", "Column Path", "Segment", "Segment Type", "Offset in Row Group",
                                 "Entries", "Compression", "Has Updates", "Persistent"].enumerated().map {
        ResultColumn(index: $0.offset, name: $0.element, engine: .duckdb, nativeType: "VARCHAR")
    }

    static func admits(_ request: CatalogRequest) -> Bool {
        request.kind == kind && request.objectKind == "table" &&
            request.schema.map(DuckDBCatalogAdmission.validSampleIdentifier) == true &&
            request.object.map(DuckDBCatalogAdmission.validSampleIdentifier) == true &&
            request.identity == nil && request.search == nil && request.page == nil && request.cursor == nil &&
            request.sort == nil && request.filters == nil && request.filterExpression == nil &&
            request.typeChange == nil && request.relationshipScope == nil &&
            request.duckDBIncomingSourceQueryId == nil && request.duckDBProfileSample == nil
    }

    static func validReply(_ reply: BackendMessage) -> Bool {
        guard reply.type == "query.result", reply.connected != false, reply.transactionStatus == .idle,
              reply.commandTag == "SELECT", reply.streamed != true, reply.sql == nil, reply.source == nil,
              reply.sqliteValues == nil, reply.nativeValues == nil, reply.resultSets == nil, reply.storageTokens == nil,
              reply.nextCursor == nil, let columns = reply.columns, columns.map(\.name) == fields,
              columns.enumerated().allSatisfy({ index, column in
                  column == ResultColumn(index: index, name: fields[index], engine: .duckdb, nativeType: "VARCHAR")
              }), let rows = reply.rows, rows.count <= limit,
              reply.rowCount == Int64(rows.count), reply.displayedRowCount == rows.count else { return false }
        if reply.truncated == true {
            guard rows.count == limit && reply.displayNotice == partialNotice else { return false }
        } else if reply.displayNotice != nil { return false }
        var bytes = 0
        for row in rows {
            let values = row.compactMap { $0 }
            guard values.count == fields.count, values.count == row.count,
                  values.allSatisfy({ !$0.isEmpty && $0.utf8.count <= 256 * 1_024 }),
                  [0, 2, 4, 6, 7].allSatisfy({ canonicalNonnegative(values[$0]) }),
                  ["true", "false"].contains(values[9]), ["true", "false"].contains(values[10]) else { return false }
            bytes += values.reduce(0) { $0 + $1.utf8.count }
            guard bytes <= 1_024 * 1_024 else { return false }
        }
        return true
    }

    private static func canonicalNonnegative(_ text: String) -> Bool {
        guard let value = Int64(text), value >= 0 else { return false }
        return String(value) == text
    }
}
