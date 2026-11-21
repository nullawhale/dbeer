import Foundation
import Testing
@testable import DBeer

struct DuckDBCatalogMetadataTests {
    @Test func scopedSelectorsKeepExactUTF8AndExistingWireShape() throws {
        struct Fixture: Decodable {
            let capability: String
            let batch: BackendCommand
            let next: BackendCommand
            let close: BackendCommand
        }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let file = root.appendingPathComponent("protocol/fixtures/duckdb-catalog-metadata-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
        #expect(fixture.capability == DuckDBCatalogAdmission.metadataCapability)
        let capabilities: Set<String> = ["catalogMetadataV1", fixture.capability]
        for command in [fixture.batch, fixture.next, fixture.close] {
            #expect(command.catalogMetadata?.valid(for: command.type) == true)
            let selectors = try #require(command.catalogMetadata?.selectors)
            #expect(selectors.allSatisfy { DuckDBCatalogAdmission.supportsPagedMetadata($0, capabilities: capabilities) })
        }
        let key = try #require(fixture.next.catalogMetadata?.selectors.first)
        var changed = key
        changed.object = "cafe\u{301}"
        #expect(!DuckDBCatalogAdmission.sameMetadataSelector(key, changed))
        #expect(!DuckDBCatalogAdmission.supportsPagedMetadata(key, capabilities: ["catalogMetadataV1"]))
        changed.objectKind = "view"
        #expect(!DuckDBCatalogAdmission.supportsPagedMetadata(changed, capabilities: capabilities))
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
            await workspace.shutdown()
            #expect(try Data(contentsOf: file) == before)
        } catch {
            await workspace.shutdown()
            throw error
        }
    }
}
