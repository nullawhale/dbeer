import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBBrowseSortTests {
    @Test func sharedSortedBrowseRequiresNegotiatedScopeAndStoredColumns() throws {
        struct Fixture: Decodable {
            let version: Int
            let capability: String
            let command: BackendCommand
        }
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-browse-sort-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let request = try #require(fixture.command.catalog)
        let order = try #require(request.sort)
        let capabilities = DuckDBCatalogAdmission.capabilities.union([fixture.capability, "browseFilterTreeV1"])
        #expect(fixture.version == 1 && fixture.capability == DuckDBCatalogAdmission.sortCapability)
        #expect(order == [.init(column: "sort\"amount", direction: "desc"), .init(column: "label", direction: "asc")])
        #expect(DuckDBCatalogAdmission.admits(request, capabilities: capabilities))
        #expect(!DuckDBCatalogAdmission.admits(request, capabilities: capabilities.subtracting([fixture.capability])))
        var mixed = request
        mixed.objectKind = "view"
        #expect(!DuckDBCatalogAdmission.admits(mixed, capabilities: capabilities))
        mixed = request
        mixed.sort?.append(order[0])
        #expect(!DuckDBCatalogAdmission.admits(mixed, capabilities: capabilities))
        let table = TableReference(schema: "main", name: "ordered", kind: "table")
        let columns = [["name": "id", "nativeType": "BIGINT", "nullable": "false", "primaryKey": "1"],
                       ["name": "sort\"amount", "nativeType": "DECIMAL(38,0)"], ["name": "label", "nativeType": "VARCHAR"]]
        #expect(DuckDBCatalogAdmission.sortsMatchColumns(order, table: table, columns: columns))
        #expect(!DuckDBCatalogAdmission.sortsMatchColumns(order, table: table, columns: Array(columns.dropFirst())))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_BROWSE_SORT"] == "1"))
    func workspaceAppliesSortingAndFiltersOnTheOriginalOwner() async throws {
        let env = ProcessInfo.processInfo.environment
        let source = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_WORKING_COPY_FILE"]))
        let executable = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let directory = repository.appendingPathComponent("build/duckdb-browse-sort-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("sort.duckdb")
        try FileManager.default.copyItem(at: source, to: file)
        let original = try Data(contentsOf: file)
        let profile = SavedConnection(name: "DuckDB sort fixture",
            settings: ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
                engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: file.path)))
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(library: .init(
            connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false,
            helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            let table = CatalogNode(profileID: profile.id, name: "witness", kind: .object,
                schema: "main", object: "witness", objectKind: "table")
            let document = try #require(await workspace.openData(table))
            let owner = try #require(document.runtime?.sessionId)
            try #require(TableBrowseNavigation.supportsCustomSorting(document: document, workspace: workspace))
            #expect(document.tableResult?.rows?.first?.first == "0")
            for column in ["label", "id", "id"] {
                TableBrowseNavigation.updateDraftSort(column: column, document: document, workspace: workspace)
            }
            #expect(document.browseDraftConfiguration.sort == [.init(column: "label", direction: "asc"), .init(column: "id", direction: "desc")])
            #expect(document.tableResult?.rows?.first?.first == "0")
            let apply = try #require(TableBrowseNavigation.apply(document: document, workspace: workspace))
            await apply.value
            #expect(document.tableResult?.rows?.first?.first == "249" && document.tableResult?.rows?.last?.first == "50")
            let next = try #require(TableBrowseNavigation.nextPage(document: document, workspace: workspace))
            await next.value
            #expect(document.tableResult?.rows?.count == 50 && document.tableResult?.rows?.first?.first == "49")

            var configuration = document.browseDraftConfiguration
            configuration.filterExpression = .predicate(.init(column: "id", operator: "gte", value: "248"))
            document.browseDraftConfiguration = configuration
            let filtered = try #require(TableBrowseNavigation.apply(document: document, workspace: workspace))
            await filtered.value
            #expect(document.tableResult?.rows == [["249", "seed"], ["248", "seed"]])
            #expect(document.runtime?.sessionId == owner && document.runtime?.transactionStatus == .idle)
            #expect(try Data(contentsOf: file) == original)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }
}
