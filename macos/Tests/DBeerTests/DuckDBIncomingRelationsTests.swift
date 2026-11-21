import Foundation
import Testing
@testable import DBeer

struct DuckDBIncomingRelationsTests {
    @Test func sharedFixturePreservesExactParentAndCompositeMapping() throws {
        struct Fixture: Decodable {
            let version: Int
            let capability: String
            let command: BackendCommand
            let reply: BackendMessage
        }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let path = root.appendingPathComponent("protocol/fixtures/duckdb-incoming-relations-v1.json")
        let bytes = try Data(contentsOf: path)
        let fixture = try JSONDecoder().decode(Fixture.self, from: bytes)
        let request = try #require(fixture.command.catalog)
        #expect(fixture.version == 1 && fixture.capability == DuckDBIncomingRelationsAdmission.capability)
        #expect(fixture.command.sessionId == "browse-owner" && request.duckDBIncomingSourceQueryId == "parent-browse")
        #expect(!request.supportsMetadataPaging)
        let capabilities = DuckDBIncomingRelationsAdmission.ownerCapabilities
        #expect(DuckDBCatalogAdmission.admits(request, capabilities: capabilities))
        #expect(!DuckDBCatalogAdmission.admits(request, capabilities: capabilities.subtracting([fixture.capability])))
        let target = ERTableID(profileID: UUID(), schema: "main", name: "Parent Record")
        let relationships = try DuckDBIncomingRelationsAdmission.relationships(fixture.reply, request: request, target: target)
        let relation = try #require(relationships.first)
        #expect(relationships.count == 1 && relation.source.name == "Child Record" && relation.target == target)
        #expect(relation.inverseKey().columns.map(\.source) == ["Key B", "Key A"])
        #expect(relation.inverseKey().columns.map(\.target) == ["Ref B", "Ref A"])
        var alias = fixture.reply
        alias.rows?[0][4] = "parent record"
        #expect(!DuckDBIncomingRelationsAdmission.validReply(alias, request: request))
        var unordered = fixture.reply
        unordered.rows?.reverse()
        #expect(throws: (any Error).self) { try DuckDBIncomingRelationsAdmission.relationships(unordered, request: request, target: target) }
        var partial = fixture.reply
        partial.truncated = true
        #expect(!DuckDBIncomingRelationsAdmission.validReply(partial, request: request))
        partial.displayNotice = "Partial native scope."
        #expect(DuckDBIncomingRelationsAdmission.validReply(partial, request: request))
        let mixed = String(decoding: bytes, as: UTF8.self).replacingOccurrences(of: "\"objectKind\": \"table\"",
            with: "\"objectKind\": \"table\", \"page\": 0")
        #expect(throws: (any Error).self) { try JSONDecoder().decode(Fixture.self, from: Data(mixed.utf8)) }
    }

    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_INCOMING_FILE"] ?? "").isEmpty))
    @MainActor
    func workspaceFollowsExactIncomingRowsOnTheOriginalTableOwner() async throws {
        let env = ProcessInfo.processInfo.environment
        let source = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_INCOMING_FILE"]))
        let executable = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("read-only incoming.duckdb")
        try FileManager.default.copyItem(at: source, to: file)
        let original = try Data(contentsOf: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: file.path))
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false, helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            try #require(await workspace.library.saveConnection(name: "DuckDB incoming fixture", settings: settings))
            let profile = try #require(workspace.library.savedConnections.first)
            await workspace.connectProfile(profile.id)
            let table = CatalogNode(profileID: profile.id, name: "Parent Record", kind: .object, schema: "main",
                object: "Parent Record", objectKind: "table")
            let document = try #require(await workspace.openData(table))
            let session = try #require(document.duckDBTableSession)
            let initialGrid = try #require(document.grid)
            let initialResult = try #require(document.tableResult)
            #expect(workspace.supportsIncomingRows(document) && document.incomingRelationships == nil)
            await workspace.discoverIncomingRows(document)
            let first = try #require(document.incomingRelationships)
            let firstRelation = try #require(first.relationships.first, Comment(rawValue: first.notice ?? "No incoming relation was returned."))
            try #require(first.complete && first.relationships.count == 1)
            #expect(document.grid === initialGrid && document.tableResult?.queryId == initialResult.queryId)
            let firstRow = try #require(initialGrid.rows.first(where: { $0.values.last?.value == "AP8=" }))
            await workspace.followIncomingRelationship(firstRelation, rowID: firstRow.id, in: document, inNewTab: true)
            #expect(document.table?.name == "Parent Record" && document.duckDBTableSession == session)
            await workspace.run(document)
            let reloaded = try #require(document.grid)
            let reloadedRow = try #require(reloaded.rows.first(where: { $0.values.last?.value == "AP8=" }))
            await workspace.followIncomingRelationship(firstRelation, rowID: reloadedRow.id, in: document, inNewTab: false)
            #expect(document.table?.name == "Parent Record" && !first.reader.contextIsCurrent)
            await workspace.discoverIncomingRows(document)
            let discovery = try #require(document.incomingRelationships)
            let relation = try #require(discovery.relationships.first)
            #expect(relation.key.columns.map(\.target) == ["Key B", "Key A"])
            await workspace.followIncomingRelationship(relation, rowID: reloadedRow.id, in: document, inNewTab: false)
            try #require(document.table?.name == "Child Record" && document.duckDBTableSession == session,
                         Comment(rawValue: document.tableNavigationError ?? "DuckDB incoming navigation failed."))
            #expect(document.grid?.rows.count == 200 && document.grid?.rows.first?.values.first?.value == "1")
            #expect(document.grid?.rows.last?.values.first?.value == "200" && document.canNavigateTableBack)
            document.page = 1
            await workspace.run(document)
            #expect(document.duckDBTableSession == session && document.grid?.rows.count == 5)
            #expect(document.grid?.rows.first?.values.first?.value == "201" && document.tableNavigationError == nil)
            await workspace.shutdown()
            #expect(try Data(contentsOf: file) == original)
        } catch {
            await workspace.shutdown()
            throw error
        }
    }
}
