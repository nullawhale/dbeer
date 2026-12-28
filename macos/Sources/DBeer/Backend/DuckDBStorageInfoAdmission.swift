import Foundation

enum DuckDBStorageInfoAdmission {
    static let capability = "duckdbStorageInfoV1"
    static let managedCapability = "duckdbManagedStorageInfoV1"
    static let kind = "duckdbStorageInfo"
    static let ownerCapabilities: Set<String> = [capability, DuckDBCatalogAdmission.catalogCapability, "duckdbReadOnlyV1", "serverReadOnly"]
    static let managedOwnerCapabilities: Set<String> = [managedCapability, DuckDBCatalogAdmission.catalogCapability,
                                                       DuckDBReviewedWriteAdmission.capability, DuckDBCheckpoint.capability]
    static func supports(_ capabilities: Set<String>) -> Bool {
        if capabilities.contains(managedCapability) {
            return managedOwnerCapabilities.isSubset(of: capabilities) &&
                capabilities.isDisjoint(with: [capability, "duckdbReadOnlyV1", "serverReadOnly"])
        }
        return ownerCapabilities.isSubset(of: capabilities) &&
            capabilities.isDisjoint(with: [DuckDBReviewedWriteAdmission.capability, DuckDBCheckpoint.capability])
    }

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
        var previous: (group: Int64, column: Int64, path: Data, segment: Int64)?
        var bytes = 0
        for row in rows {
            let values = row.compactMap { $0 }
            guard values.count == fields.count, values.count == row.count,
                  values.allSatisfy({ !$0.isEmpty && $0.utf8.count <= 256 * 1_024 }),
                  [0, 2, 4, 6, 7].allSatisfy({ canonicalNonnegative(values[$0]) }),
                  ["true", "false"].contains(values[9]), ["true", "false"].contains(values[10]) else { return false }
            guard let group = Int64(values[0]), let column = Int64(values[2]), let segment = Int64(values[4]) else { return false }
            let path = Data(values[3].utf8)
            if let previous {
                if previous.group != group {
                    guard previous.group < group else { return false }
                } else if previous.column != column {
                    guard previous.column < column else { return false }
                } else if previous.path != path {
                    guard previous.path.lexicographicallyPrecedes(path) else { return false }
                } else if previous.segment >= segment { return false }
            }
            previous = (group, column, path, segment)
            bytes += values.reduce(0) { $0 + $1.utf8.count }
            guard bytes <= 1_024 * 1_024 else { return false }
        }
        return true
    }

    static func summary(_ result: BackendMessage) -> String? {
        guard validReply(result), let rows = result.rows else { return nil }
        let groups = Set(rows.compactMap { $0[0] }).count
        let persistent = rows.filter { $0[10] == "true" }.count
        let updated = rows.filter { $0[9] == "true" }.count
        let scope = result.truncated == true ? "Shown segments" : "Table segments"
        return "\(scope) · \(rows.count) in \(groups) row groups · \(persistent) persistent · \(rows.count - persistent) transient · \(updated) with updates"
    }

    private static func canonicalNonnegative(_ text: String) -> Bool {
        guard let value = Int64(text), value >= 0 else { return false }
        return String(value) == text
    }
}
