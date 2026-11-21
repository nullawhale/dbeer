import Foundation
import Testing
@testable import DBeer

struct DuckDBCatalogAdmissionTests {
    private let catalog: Set<String> = [DuckDBCatalogAdmission.catalogCapability]
    private let paired: Set<String> = [DuckDBCatalogAdmission.catalogCapability, DuckDBCatalogAdmission.browseCapability]

    @Test func ownerScopeAdmitsOnlyReviewedCatalogAndUnconfiguredBrowse() {
        let schemas = CatalogRequest(kind: "schemas")
        let keys = CatalogRequest(kind: "foreignKeys", schema: "g2 fixtures", object: "g2 Child", objectKind: "table")
        let definition = CatalogRequest(kind: "definition", schema: "g2 fixtures", object: "g2 Child", objectKind: "table", identity: "")
        let browse = CatalogRequest(kind: "browse", schema: "g2 fixtures", object: "g2 Child", objectKind: "table", page: 1)
        #expect(!DuckDBCatalogAdmission.admits(schemas, capabilities: []))
        #expect(DuckDBCatalogAdmission.admits(schemas, capabilities: catalog))
        #expect(DuckDBCatalogAdmission.admits(keys, capabilities: catalog))
        #expect(DuckDBCatalogAdmission.admits(definition, capabilities: catalog))
        #expect(!DuckDBCatalogAdmission.admits(browse, capabilities: catalog))
        #expect(DuckDBCatalogAdmission.admits(browse, capabilities: paired))
        #expect(!DuckDBCatalogAdmission.admits(.init(kind: "completion"), capabilities: paired))
        #expect(!DuckDBCatalogAdmission.admits(.init(kind: "objects", schema: "g2 fixtures", objectKind: "function"), capabilities: paired))
        var sorted = browse
        sorted.sort = [.init(column: "a", direction: "asc")]
        #expect(!DuckDBCatalogAdmission.admits(sorted, capabilities: paired))
        var filtered = browse
        filtered.filters = [.init(column: "a", operator: "eq", value: "123")]
        #expect(!DuckDBCatalogAdmission.admits(filtered, capabilities: paired))
        var detached = browse
        detached.cursor = "foreign-tab"
        #expect(!DuckDBCatalogAdmission.admits(detached, capabilities: paired))
    }

    @Test func morePagesRequireCompleteOrderedNonNullPrimaryKey() {
        let table = TableReference(schema: "g2 fixtures", name: "g2 Parent", kind: "table")
        let view = TableReference(schema: "g2 fixtures", name: "g2 View", kind: "view")
        let first = ["name": "a", "primaryKey": "1", "nullable": "false"]
        let second = ["name": "b", "primaryKey": "2", "nullable": "false"]
        #expect(DuckDBCatalogAdmission.hasStablePageOrder(table, columns: [second, first]))
        #expect(!DuckDBCatalogAdmission.hasStablePageOrder(table, columns: [first, first]))
        #expect(!DuckDBCatalogAdmission.hasStablePageOrder(table, columns: [second]))
        #expect(!DuckDBCatalogAdmission.hasStablePageOrder(view, columns: [first, second]))
        #expect(!DuckDBCatalogAdmission.hasStablePageOrder(table, columns: [["name": "a", "primaryKey": "1", "nullable": "true"]]))
    }

    @Test func filtersRequireNegotiatedTableScopeAndExactTypedOperands() throws {
        let capable = paired.union([DuckDBCatalogAdmission.filterCapability, "browseFilterTreeV1"])
        let grouped = CatalogFilterExpression.group("and", [
            .predicate(.init(column: "amount", operator: "gte", value: "9007199254740993.1201")),
            .group("or", [.predicate(.init(column: "payload", operator: "eq", value: "AP8=")),
                          .predicate(.init(column: "payload", operator: "isNull"))])
        ])
        var request = CatalogRequest(kind: "browse", schema: "main", object: "items", objectKind: "table", page: 1,
                                     filterExpression: grouped)
        #expect(DuckDBCatalogAdmission.admits(request, capabilities: capable))
        #expect(!DuckDBCatalogAdmission.admits(request, capabilities: paired))
        request.objectKind = "view"
        #expect(!DuckDBCatalogAdmission.admits(request, capabilities: capable))
        request.objectKind = "table"
        request.filters = [.init(column: "amount", operator: "eq", value: "0")]
        #expect(!DuckDBCatalogAdmission.admits(request, capabilities: capable))
        let metadata = [["name": "amount", "nativeType": "DECIMAL(38,4)"], ["name": "payload", "nativeType": "BLOB"],
                        ["name": "key", "nativeType": "BIGINT"], ["name": "tiny", "nativeType": "TINYINT"]]
        #expect(DuckDBCatalogAdmission.filtersMatchColumns(grouped, columns: metadata))
        #expect(!DuckDBCatalogAdmission.filtersMatchColumns(grouped, columns: [metadata[0]]))
        for condition in [CatalogFilter(column: "amount", operator: "eq", value: "1.00001"),
                          .init(column: "payload", operator: "eq", value: "AP8"),
                          .init(column: "key", operator: "eq", value: "9223372036854775808"),
                          .init(column: "tiny", operator: "eq", value: "128")] {
            #expect(!DuckDBCatalogAdmission.filtersMatchColumns(.predicate(condition), columns: metadata))
        }
        let blob = ResultColumn(index: 0, name: "payload", engine: .duckdb, nativeType: "BLOB")
        let draft = try TableCellFilters.adding(.exclude, column: blob, values: [.init(kind: "binary", value: "AP8=")], to: .init())
        #expect(draft.filterExpression?.children?.compactMap(\.condition?.operator) == ["ne", "isNull"])
        #expect(DuckDBCatalogAdmission.filtersMatchColumns(draft.filterExpression, columns: metadata))
        let uuidColumn = ResultColumn(index: 0, name: "identifier", engine: .duckdb, nativeType: "UUID")
        let uuid = "018fb660-65b3-778e-a96b-dcdfcb72db01"
        let captured = try #require(NativeValue(kind: "native", value: uuid, engine: "duckdb", nativeType: "UUID").navigationChangeValue(for: uuidColumn))
        let uuidDraft = try TableCellFilters.adding(.equal, column: uuidColumn, values: [captured], to: .init())
        #expect(uuidDraft.filterExpression?.condition?.value == uuid)
    }

    @Test func generatedStatementsMatchExactRequestedObjectAndNoAdditionalSQL() {
        func result(kind: String, text: String) -> BackendMessage {
            .init(type: "query.result", requestId: "typed-catalog",
                  columns: [.init(index: 0, name: kind, engine: .duckdb, nativeType: "VARCHAR")], rows: [[text]])
        }
        let simple = "\"g2 fixtures\".\"q\"\"table\""
        let repeated = "\"g2 fixtures\"." + simple
        #expect(DuckDBCatalogAdmission.generatedText(kind: "name", schema: "g2 fixtures", object: "q\"table",
                                                       reply: result(kind: "name", text: simple)) == simple)
        let select = "SELECT * FROM " + repeated + " LIMIT 200"
        #expect(DuckDBCatalogAdmission.generatedText(kind: "select", schema: "g2 fixtures", object: "q\"table",
                                                       reply: result(kind: "sql", text: select)) == select)
        #expect(DuckDBCatalogAdmission.generatedText(kind: "select", schema: "g2 fixtures", object: "q\"table",
                                                       reply: result(kind: "sql", text: select + "; SELECT 1")) == nil)
        #expect(DuckDBCatalogAdmission.generatedText(kind: "name", schema: "g2 fixtures", object: "q\"table",
                                                       reply: result(kind: "name", text: "\"substitute\"." + simple)) == nil)
    }
}

extension DuckDBCatalogAdmissionTests {
    @Test func sharedReviewedChangesFixtureBindsNativeColumnOrderAndTypedValues() throws {
        struct Fixture: Decodable {
            var version: Int
            var preview: BackendCommand
            var source: SQLResultSource
        }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-reviewed-changes-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        let request = try #require(fixture.preview.changes)
        let columns = request.columns.enumerated().map { index, column in
            ResultColumn(index: index, name: column.name, engine: column.engine, nativeType: column.nativeType)
        }
        #expect(fixture.version == 1 && fixture.preview.type == "changes.preview")
        #expect(DuckDBReviewedWriteAdmission.admits(request) && fixture.source.valid(for: columns))
        #expect(DuckDBReviewedWriteAdmission.sourceMatches(fixture.source, schema: request.schema, table: request.table))
        #expect(fixture.source.sourceServerIdentity == request.sourceServerIdentity)
        #expect(request.changes.first?.original == [.null, .init(kind: "text", value: "-9223372036854775808")])
    }

    @Test(arguments: ["missing-hello", "missing-owner", "conflicting-owner", "paired"])
    func reviewedChangesRequireMatchingDuckDBHelloAndOwner(scope: String) async throws {
        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        scope='\(scope)'
        for line in sys.stdin:
            command=json.loads(line)
            kind=command['type']
            reply=dict(requestId=command['requestId'])
            if kind=='hello':
                caps=['duckdbReadOnlyV1']
                if scope!='missing-hello': caps.append('duckdbReviewedWriteV1')
                reply.update(type='hello.ack',protocolVersion=6,capabilities=caps)
            elif kind=='connect' and scope!='missing-hello':
                caps=[] if scope=='missing-owner' else ['duckdbReviewedWriteV1']
                if scope=='conflicting-owner': caps.append('duckdbReadOnlyV1')
                reply.update(type='connect.result',sessionId='write-owner',engine='duckdb',transactionStatus='idle',capabilities=caps)
            elif kind=='shutdown':
                reply.update(type='shutdown.ack')
            else: raise RuntimeError('unadmitted DuckDB request')
            print(json.dumps(reply),flush=True)
            if kind=='shutdown': break
        """])
        try await client.start()
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: false), duckdb: .init(path: "/fixture/reviewed.duckdb", reviewedWrites: true))
        switch scope {
        case "paired":
            let owner = try await client.request(.connect(settings))
            #expect(owner.capabilities == [DuckDBReviewedWriteAdmission.capability])
            let changes = ChangesRequest(schema: "main", table: "managed_rows", columns: [], changes: [])
            await #expect(throws: BackendRequestError.invalidCommand) {
                try await client.request(.previewChanges(sessionId: "write-owner", queryId: "forged-preview", request: changes))
            }
        case "missing-hello":
            await #expect(throws: BackendRequestError.unsupportedDuckDBReviewedWrites) { try await client.request(.connect(settings)) }
        default:
            await #expect(throws: BackendTransportError.self) { try await client.request(.connect(settings)) }
        }
        _ = await client.shutdown()
    }

    @Test(arguments: [false, true])
    func ownerCapabilityCannotExceedPairedDuckDBHello(advertised: Bool) async throws {
        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        for line in sys.stdin:
            command=json.loads(line)
            kind=command['type']
            reply=dict(requestId=command['requestId'])
            if kind=='hello':
                caps=['duckdbReadOnlyV1','duckdbCatalogV1']
                if \(advertised ? "True" : "False"): caps.append('duckdbBrowseV1')
                reply.update(type='hello.ack',protocolVersion=6,capabilities=caps)
            elif kind=='connect':
                reply.update(type='connect.result',sessionId='catalog-owner',engine='duckdb',transactionStatus='idle',
                    capabilities=['duckdbReadOnlyV1','duckdbCatalogV1','duckdbBrowseV1'])
            elif kind=='shutdown':
                reply.update(type='shutdown.ack')
            else: raise RuntimeError('unexpected catalog request')
            print(json.dumps(reply),flush=True)
            if kind=='shutdown': break
        """])
        try await client.start()
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: "/fixture/read-only.duckdb"))
        if advertised {
            let owner = try await client.request(.connect(settings))
            #expect(owner.capabilities?.contains(DuckDBCatalogAdmission.browseCapability) == true)
            let filtered = CatalogRequest(kind: "browse", schema: "main", object: "t", objectKind: "table", page: 0,
                                          filters: [.init(column: "id", operator: "eq", value: "1")])
            await #expect(throws: BackendRequestError.invalidCommand) {
                try await client.request(.catalog(sessionId: "catalog-owner", request: filtered))
            }
        } else {
            await #expect(throws: BackendTransportError.self) { try await client.request(.connect(settings)) }
        }
        _ = await client.shutdown()
    }
}
