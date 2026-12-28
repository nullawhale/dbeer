import Foundation
import Testing
@testable import DBeer

struct DuckDBCatalogMetadataTests {
    @Test func scopedSelectorsKeepExactUTF8AndExistingWireShape() throws {
        struct Fixture: Decodable {
            let capability: String
            let relationCapability: String
            let relations: BackendCommand
            let batch: BackendCommand
            let next: BackendCommand
            let close: BackendCommand
        }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let file = root.appendingPathComponent("protocol/fixtures/duckdb-catalog-metadata-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
        #expect(fixture.capability == DuckDBCatalogAdmission.metadataCapability)
        #expect(fixture.relationCapability == DuckDBCatalogAdmission.relationMetadataCapability)
        let capabilities: Set<String> = ["catalogMetadataV1", fixture.capability]
        for command in [fixture.batch, fixture.next, fixture.close] {
            #expect(command.catalogMetadata?.valid(for: command.type) == true)
            let selectors = try #require(command.catalogMetadata?.selectors)
            #expect(selectors.allSatisfy { DuckDBCatalogAdmission.supportsPagedMetadata($0, capabilities: capabilities) })
        }
        let key = try #require(fixture.next.catalogMetadata?.selectors.first)
        var changed = key
        changed.object = "cafe\u{301}"
        #expect(!key.matchesMetadataSelector(changed))
        #expect(!DuckDBCatalogAdmission.supportsPagedMetadata(key, capabilities: ["catalogMetadataV1"]))
        changed.objectKind = "view"
        #expect(!DuckDBCatalogAdmission.supportsPagedMetadata(changed, capabilities: capabilities))
        let extended = capabilities.union([fixture.relationCapability, DuckDBCatalogAdmission.indexCapability])
        let request = try #require(fixture.relations.catalogMetadata)
        #expect(request.valid(for: "catalog.batch"))
        for selector in request.selectors {
            #expect(DuckDBCatalogAdmission.supportsPagedMetadata(selector, capabilities: extended))
            #expect(!DuckDBCatalogAdmission.supportsPagedMetadata(selector, capabilities: capabilities))
            #expect(!DuckDBCatalogAdmission.supportsPagedMetadata(selector, capabilities: capabilities.union([fixture.relationCapability])))
        }
        changed.kind = "indexes"
        #expect(!DuckDBCatalogAdmission.supportsPagedMetadata(changed, capabilities: extended))
        changed.kind = "keys"
        #expect(!DuckDBCatalogAdmission.supportsPagedMetadata(changed, capabilities: extended))
    }

    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_PAGED_CATALOG_FILE"] ?? "").isEmpty))
    func mixedBatchRetainsEachOriginalObservation() async throws {
        let env = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let file = try #require(env["DBEER_TEST_DUCKDB_PAGED_CATALOG_FILE"])
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "",
            sslMode: "disable", engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: file))
        let client = BackendClient(executableURL: helper)
        try await client.start()
        do {
            let owner = try await client.request(.connect(settings))
            let session = try #require(owner.sessionId)
            let selectors = [
                CatalogRequest(kind: "indexes", schema: "main", object: "wide", objectKind: "table"),
                CatalogRequest(kind: "columns", schema: "main", object: "visible_view", objectKind: "view"),
                CatalogRequest(kind: "search", search: "VISIBLE_")
            ]
            let reply = try await client.request(.init(type: "catalog.batch", requestId: "batch",
                sessionId: session, queryId: "begin", catalogMetadata: .init(selectors: selectors, pageSize: 1)))
            let pages = try #require(reply.catalogMetadata?.collections)
            try #require(pages.count == 3 && Set(pages.map(\.captureId)).count == 3)
            for (i, next) in ["idx_b", "c1003", "visible_view"].enumerated() {
                let cursor = try #require(pages[i].nextCursor)
                let result = try await client.request(.init(type: "catalog.page", requestId: "next-\(i)",
                    sessionId: session, queryId: "continue-\(i)",
                    catalogMetadata: .init(selectors: [selectors[i]], cursor: cursor, pageSize: 1)))
                let page = try #require(result.catalogMetadata?.collections.first)
                #expect(page.captureId == pages[i].captureId && page.observedAt == pages[i].observedAt)
                #expect(page.rows.first?[0] == next)
            }
            let closed = try await client.request(.init(type: "catalog.close", requestId: "close",
                sessionId: session, queryId: "release", catalogMetadata: .init(captureIds: pages.map(\.captureId))))
            #expect(closed.catalogMetadata?.closed == true)
        } catch {
            _ = await client.shutdown()
            throw error
        }
        _ = await client.shutdown()
    }

    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_PAGED_CATALOG_FILE"] ?? "").isEmpty))
    @MainActor
    func ordinaryWorkspaceLoadsNativeColumnsBeyondLegacyCatalogLimit() async throws {
        let environment = ProcessInfo.processInfo.environment
        let original = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_PAGED_CATALOG_FILE"]))
        let repository = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let helper = environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) } ??
            repository.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: folder) }
        let file = folder.appendingPathComponent("wide.duckdb")
        try FileManager.default.copyItem(at: original, to: file)
        let before = try Data(contentsOf: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "",
            sslMode: "disable", engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: file.path))
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false, helperFactory: { BackendClient(executableURL: helper) })
        await workspace.start()
        do {
            try #require(await workspace.library.saveConnection(name: "Scoped catalog fixture", settings: settings))
            let profileID = try #require(workspace.library.selectedConnectionId)
            await workspace.connectProfile(profileID)
            let session = try #require(workspace.services[profileID]?.sessionId)
            try #require(workspace.services[profileID]?.capabilities.contains(DuckDBCatalogAdmission.relationMetadataCapability) == true)
            let catalog = try await workspace.catalog(.init(kind: "objects", schema: "main", objectKind: "table"),
                                                      profileID: profileID, connectedSessionID: session)
            #expect(catalog.catalogRecords.map { $0["name"] } == ["wide"])
            let columns = try await workspace.catalog(.init(kind: "columns", schema: "main", object: "wide", objectKind: "table"),
                                                      profileID: profileID, connectedSessionID: session)
            let metadata = columns.catalogRecords
            try #require(metadata.count == 1_005 && columns.truncated == false)
            #expect(columns.sessionId == session && workspace.services[profileID]?.sessionId == session)
            #expect(metadata.first?["name"] == "c1004" && metadata.last?["name"] == "c0000")
            #expect(metadata[199]["name"]?.utf8.elementsEqual("é".utf8) == true)
            #expect(metadata[200]["name"]?.utf8.elementsEqual("e\u{301}".utf8) == true)
            #expect(metadata[199]["default"] == "'NULL'" && metadata[200]["default"] == nil)
            let views = try await workspace.catalog(.init(kind: "objects", schema: "main", objectKind: "view"),
                                                    profileID: profileID, connectedSessionID: session)
            #expect(views.catalogRecords.map { $0["name"] } == ["visible_view"])
            var pages: [CatalogMetadataCollection] = []
            let viewColumns = try await workspace.catalog(.init(kind: "columns", schema: "main", object: "visible_view", objectKind: "view"),
                profileID: profileID, connectedSessionID: session, onMetadataPage: { pages.append($0) })
            #expect(viewColumns.catalogRecords.map { $0["name"] } == metadata.map { $0["name"] })
            #expect(pages.count == 6 && Set(pages.map(\.captureId)).count == 1)
            #expect(pages.allSatisfy { $0.state == "complete" && $0.consistency == "repeatableRead" })
            pages.removeAll()
            let indexes = try await workspace.catalog(.init(kind: "indexes", schema: "main", object: "wide", objectKind: "table"),
                profileID: profileID, connectedSessionID: session, onMetadataPage: { pages.append($0) })
            try #require(indexes.catalogRecords.map { $0["name"] } == ["idx_a", "idx_b"])
            #expect(pages.count == 1 && indexes.catalogRecords.first?["unique"] == "true")
            #expect(indexes.catalogRecords.first?["comment"] == nil && indexes.catalogRecords.last?["comment"] == "NULL")
            pages.removeAll()
            let matches = try await workspace.catalog(.init(kind: "search", search: "VISIBLE_"),
                profileID: profileID, connectedSessionID: session, onMetadataPage: { pages.append($0) })
            #expect(pages.count == 1 && matches.catalogRecords.map { $0["schema"] } == ["another", "main"])
            let exact = try await workspace.catalog(.init(kind: "search", schema: "main", search: "visible_"),
                profileID: profileID, connectedSessionID: session)
            #expect(exact.catalogRecords.map { $0["name"] } == ["visible_view"])
            await workspace.shutdown()
            #expect(try Data(contentsOf: file) == before)
        } catch {
            await workspace.shutdown()
            throw error
        }
    }
}
