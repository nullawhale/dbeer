import Foundation

enum DuckDBIncomingRelationsAdmission {
    static let capability = "duckdbIncomingRelationsV1"
    static let kind = "duckdbIncomingRelations"
    static let exactKind = "duckdbExactIncomingRelations"
    static let exactCapability = "duckdbExactIncomingRelationsV1"

    static func includes(_ candidate: String) -> Bool { candidate == kind || candidate == exactKind }

    static func supportsExact(_ capabilities: Set<String>) -> Bool {
        capabilities.contains(exactCapability) && ownerCapabilities.isSubset(of: capabilities) &&
            DuckDBCatalogAdmission.supportsExact(capabilities)
    }
    static let ownerCapabilities: Set<String> = DuckDBCatalogAdmission.capabilities.union([
        capability, "duckdbReadOnlyV1", "serverReadOnly", "browseFilterTreeV1", NativeValue.capability
    ])
    private static let fields = ["sourceSchema", "sourceTable", "name", "targetSchema", "targetTable", "sourceColumn", "targetColumn", "position"]

    static func admits(_ request: CatalogRequest) -> Bool {
        includes(request.kind) && request.schema.map(ERTableID.validName) == true && request.object.map(ERTableID.validName) == true &&
            request.objectKind == "table" && request.duckDBIncomingSourceQueryId.map({ BackendMessage.validID($0) && !$0.contains("\0") }) == true &&
            request.identity == nil && request.search == nil && request.page == nil && request.cursor == nil &&
            request.sort == nil && request.filters == nil && request.filterExpression == nil &&
            request.typeChange == nil && request.relationshipScope == nil && request.duckDBProfileSample == nil &&
            request.duckDBSearchSourceQueryId == nil && request.duckDBForeignKeyPickerSourceQueryId == nil &&
            request.duckDBForeignKeyPickerType == nil && request.duckDBForeignKeyPickerLabel == nil
    }

    static func validReply(_ reply: BackendMessage, request: CatalogRequest) -> Bool {
        guard reply.type == "query.result", reply.connected != false, reply.transactionStatus == .idle,
              reply.commandTag == "SELECT", reply.streamed != true, reply.sqliteValues == nil, reply.storageTokens == nil,
              reply.nativeValues == nil, reply.resultSets == nil, reply.source == nil, reply.nextCursor == nil,
              reply.sql == nil, let columns = reply.columns, columns.map(\.name) == fields,
              columns.enumerated().allSatisfy({ index, column in
                  index == column.index && column.engine == .duckdb && column.nativeType == "VARCHAR"
              }),
              let rows = reply.rows, rows.count <= 64 * 16, reply.displayedRowCount == rows.count, reply.rowCount == Int64(rows.count),
              (reply.truncated == true) == (reply.displayNotice?.isEmpty == false),
              let schema = request.schema, let table = request.object else { return false }
        var bytes = 0
        for row in rows {
            guard row.count == fields.count, row.allSatisfy({ $0.map(ERTableID.validName) == true }),
                  row[0]?.utf8.elementsEqual(schema.utf8) == true, row[3]?.utf8.elementsEqual(schema.utf8) == true,
                  row[4]?.utf8.elementsEqual(table.utf8) == true,
                  let ordinal = row[7], let position = Int(ordinal), (1...16).contains(position), String(position) == ordinal else { return false }
            bytes += row.compactMap { $0 }.reduce(0) { $0 + $1.utf8.count }
            guard bytes <= 512 * 1_024 else { return false }
        }
        return true
    }

    static func relationships(_ reply: BackendMessage, request: CatalogRequest, target: ERTableID) throws -> [DiscoveredTableRelationship] {
        guard validReply(reply, request: request), let rows = reply.rows else { throw BackendTransportError(.invalidMessage) }
        var groups: [(source: ERTableID, name: String, columns: [TableForeignKeyColumn])] = []
        var groupPositions: [String: Int] = [:]
        for row in rows {
            guard let schema = row[0], let table = row[1], let name = row[2],
                  let from = row[5], let to = row[6], let ordinal = row[7], let position = Int(ordinal)
            else { throw BackendTransportError(.invalidMessage) }
            let source = ERTableID(profileID: target.profileID, schema: schema, name: table)
            let identity = source.id + ":" + Data(name.utf8).base64EncodedString()
            if groupPositions[identity] == nil {
                guard groups.count < 64 else { throw BackendTransportError(.invalidMessage) }
                groupPositions[identity] = groups.count
                groups.append((source, name, []))
            }
            guard let index = groupPositions[identity], index == groups.count - 1,
                  position == groups[index].columns.count + 1 else { throw BackendTransportError(.invalidMessage) }
            groups[index].columns.append(.init(source: from, target: to, position: position))
        }
        guard Set(groups.map(\.source)).count <= 32 else { throw BackendTransportError(.invalidMessage) }
        return try groups.map { group in
            let key = TableForeignKey(name: group.name, target: target.reference, columns: group.columns)
            guard key.isValid else { throw BackendTransportError(.invalidMessage) }
            return .init(source: group.source, key: key)
        }
    }
}
