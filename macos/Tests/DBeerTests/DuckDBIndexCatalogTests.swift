import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBIndexCatalogTests {
    @Test func indexesRequireTheirOwnCapabilityAndAStoredTable() {
        let request = CatalogRequest(kind: "indexes", schema: "main", object: "accounts", objectKind: "table")
        #expect(!DuckDBCatalogAdmission.admits(request, capabilities: DuckDBCatalogAdmission.capabilities))
        let capabilities = DuckDBCatalogAdmission.negotiatedCapabilities
        #expect(DuckDBCatalogAdmission.admits(request, capabilities: capabilities))
        var view = request
        view.object = "account_view"
        view.objectKind = "view"
        #expect(!DuckDBCatalogAdmission.admits(view, capabilities: capabilities))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_INDEX_CATALOG"] == "1"))
    func workspaceDisplaysStoredIndexDefinitions() async throws {
        let environment = ProcessInfo.processInfo.environment
        let path = try #require(environment["DBEER_TEST_DUCKDB_INDEX_CATALOG_PATH"])
        let executable = try #require(environment["DBEER_TEST_HELPER"])
        let source = URL(fileURLWithPath: path)
        let original = try Data(contentsOf: source)
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: directory) }
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: path))
        let profile = SavedConnection(name: "Index catalog fixture", settings: settings)
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(library: .init(
            connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            automaticallyWatchFiles: false, helperFactory: { BackendClient(executableURL: URL(fileURLWithPath: executable)) })
        do {
            await workspace.start()
            await workspace.connectProfile(profile.id)
            #expect(workspace.services[profile.id]?.capabilities.contains(DuckDBCatalogAdmission.indexCapability) == true)
            await workspace.loadSchemas(profile.id)
            let schema = try #require(workspace.catalogRoots[profile.id]?.first { $0.name == "main" })
            await workspace.expand(schema)
            let tables = try #require(schema.children?.first { $0.objectKind == "table" })
            await workspace.expand(tables)
            let table = try #require(tables.children?.first { $0.name == "accounts" })
            await workspace.expand(table)
            let indexes = try #require(table.children?.first { $0.objectKind == "indexes" })
            await workspace.expand(indexes)
            let definitions = try #require(indexes.children)
            #expect(indexes.error == nil && definitions.map(\.name) == ["balance index", "balance offset"])
            #expect(definitions.last?.detail?.contains("% 7") == true)
            #expect(try Data(contentsOf: source) == original)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }
}
