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
