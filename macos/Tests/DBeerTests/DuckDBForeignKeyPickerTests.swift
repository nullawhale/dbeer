import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBForeignKeyPickerTests {
    @Test func fixtureBindsThePickerToTheOriginalBrowse() throws {
        struct Fixture: Decodable {
            let version: Int
            let capability: String
            let command: BackendCommand
        }
        let file = repository.appendingPathComponent("protocol/fixtures/duckdb-foreign-key-picker-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
        let catalog = try #require(fixture.command.catalog)
        #expect(fixture.version == 1 && fixture.capability == DuckDBReviewedWriteAdmission.foreignKeyCapability)
        #expect(catalog.duckDBForeignKeyPickerSourceQueryId == "child-browse" && fixture.command.stream == nil)
        #expect(DuckDBForeignKeyPickerAdmission.admits(catalog))
        var substituted = catalog
        substituted.page = 1
        #expect(!DuckDBForeignKeyPickerAdmission.admits(substituted))
        substituted = catalog
        substituted.kind = "browse"
        #expect(!DuckDBForeignKeyPickerAdmission.admits(substituted))
    }

    @Test func acceptsOnlyExactBigIntAssignments() throws {
        let key = TableForeignKey(name: "child_parent", target: .init(schema: "main", name: "picker_parent", kind: "table"),
            columns: [.init(source: "parent_id", target: "id", position: 1)])
        let source = [ResultColumn(index: 0, name: "parent_id", engine: .duckdb, nativeType: "BIGINT")]
        let target = [ResultColumn(index: 0, name: "id", engine: .duckdb, nativeType: "BIGINT")]
        let exact = ChangeValue(kind: "text", value: String(Int64.min))
        #expect(try ForeignKeyPickerValues.assignments(key: key, sourceColumns: source, targetColumns: target, values: [exact]) == [0: exact])
        for text in ["+1", "01", "-0", "1.0", "9223372036854775808"] {
            #expect(throws: ForeignKeyPickerFailure.self) {
                try ForeignKeyPickerValues.assignments(key: key, sourceColumns: source, targetColumns: target,
                    values: [.init(kind: "text", value: text)])
            }
        }
        let wrongType = [ResultColumn(index: 0, name: "id", engine: .duckdb, nativeType: "INTEGER")]
        #expect(throws: ForeignKeyPickerFailure.self) {
            try ForeignKeyPickerValues.assignments(key: key, sourceColumns: source, targetColumns: wrongType, values: [exact])
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_FK_PICKER"] == "1"))
    func workspacePagesSearchesStagesAndAppliesOnTheOriginalOwner() async throws {
        let environment = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let fixture = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_FK_FILE"]))
        let fixtureBytes = try Data(contentsOf: fixture)
        let directory = repository.appendingPathComponent("build/duckdb-fk-picker-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("managed FK picker.duckdb")
        try FileManager.default.copyItem(at: fixture, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "DuckDB FK picker fixture", settings: settings)
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)),
            credentialStore: MemoryConnectionCredentialStore(), documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: { _ in true },
            helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            let service = try #require(workspace.services[profile.id])
            try #require(DuckDBReviewedWriteAdmission.supportsForeignKeyPicker(service.capabilities))
            let node = CatalogNode(profileID: profile.id, name: "picker_child", kind: .object, schema: "main",
                object: "picker_child", objectKind: "table")
            let document = try #require(await workspace.openData(node))
            let runtime = try #require(document.runtime)
            let session = try #require(runtime.sessionId)
            let initial = try #require(document.tableResult)
            let grid = try #require(document.grid)
            let source = try #require(grid.rows.first)
            let keys = try #require(workspace.cachedForeignKeyPickerKeys(document, grid: grid))
            let key = try #require(keys.first, Comment(rawValue: document.foreignKeysError ?? "The managed key is unavailable."))
            #expect(keys.count == 1 && grid.canEdit && key.columns.map(\.source) == ["parent_id"])
            #expect(service.sessionId != session && grid.duckDBBrowseSessionID == session)
            let picker = try workspace.makeForeignKeyPicker(document, grid: grid, rowID: source.id, key: key)
            await picker.load()
            try #require(picker.error == nil, Comment(rawValue: picker.error ?? "Parent metadata or data unavailable."))
            #expect(picker.exactMatch && picker.searchColumn == "id")
            #expect(picker.rows.count == 200 && picker.hasNext)
            #expect(picker.rows.first?.values.first?.value == String(Int64.min))
            await picker.searchRows(page: 1)
            #expect(picker.page == 1 && picker.rows.count == 6 && !picker.hasNext)
            picker.search = "01"
            await picker.searchRows()
            #expect(picker.error?.contains("exact signed 64-bit") == true)
            picker.search = "-5"
            await picker.searchRows()
            #expect(picker.error == nil && picker.rows.isEmpty)
            picker.search = String(Int64.max)
            await picker.searchRows()
            try #require(picker.error == nil && picker.rows.count == 1)
            let chosen = try #require(picker.rows.first)
            #expect(chosen.values.first?.value == String(Int64.max))
            #expect(document.tableResult == initial && document.grid === grid && runtime.sessionId == session)
            try #require(picker.choose(chosen))
            #expect(grid.pendingCount == 1 && grid.rows[0].original == source.original)
            #expect(grid.rows[0].values[1].value == String(Int64.max))

            let reader = workspace.newDocument(profileID: profile.id, text: "SELECT parent_id FROM main.picker_child WHERE id=1")
            await workspace.run(reader)
            #expect(reader.runtime?.result?.rows == [["1"]])
            await workspace.previewGrid(document)
            try #require(grid.preview != nil, Comment(rawValue: grid.error ?? "Could not preview staged key."))
            try #require(await workspace.applyGrid(document), Comment(rawValue: grid.error ?? "Could not apply staged key."))
            await workspace.run(reader)
            #expect(reader.runtime?.result?.rows == [[String(Int64.max)]])

            let refreshed = try #require(document.grid)
            let refreshedRow = try #require(refreshed.rows.first)
            let refreshedKey = try #require(workspace.cachedForeignKeyPickerKeys(document, grid: refreshed)?.first)
            let stale = try workspace.makeForeignKeyPicker(document, grid: refreshed, rowID: refreshedRow.id, key: refreshedKey)
            await stale.load()
            let staleChoice = try #require(stale.rows.first)
            await workspace.run(document)
            #expect(!stale.choose(staleChoice) && document.grid !== refreshed)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: fixture) == fixtureBytes)
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }
}
