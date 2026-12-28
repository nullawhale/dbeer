import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBReviewedTableRowTests {
    private struct Fixture: Decodable {
        let version: Int
        let capability: String
        let labelCapability: String
        let preview, picker, label: BackendCommand
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func text(_ value: String) -> ChangeValue { .init(kind: "text", value: value) }

    @Test func sharedDefaultsAndTypedPickerRequireTheirDeclaredScopes() throws {
        let file = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-table-rows-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
        #expect(fixture.capability == DuckDBReviewedWriteAdmission.tableRowsCapability && fixture.version == 1)
        var preview = try #require(fixture.preview.changes)
        func admitted(_ request: ChangesRequest, _ extended: Bool) -> Bool {
            DuckDBReviewedWriteAdmission.admits(request, supportsTypedRows: true,
                supportsScalarRows: true, supportsTableRows: extended, keyColumns: [0])
        }
        #expect(admitted(preview, true) && !admitted(preview, false))
        #expect(preview.usesDefaultValues && preview.duckDBDefaults == true)
        preview.duckDBDefaults = nil
        #expect(!admitted(preview, true))
        preview.duckDBDefaults = true
        preview.changes[0].values?[0].value = .default
        #expect(!admitted(preview, true))

        var label = try #require(fixture.label.catalog)
        #expect(fixture.labelCapability == DuckDBForeignKeyPickerAdmission.labelCapability)
        #expect(DuckDBForeignKeyPickerAdmission.admits(label))
        label.duckDBForeignKeyPickerLabel = false
        #expect(!DuckDBForeignKeyPickerAdmission.admits(label))
        label.duckDBForeignKeyPickerLabel = nil
        #expect(!DuckDBForeignKeyPickerAdmission.admits(label))
        label.duckDBForeignKeyPickerLabel = true
        label.duckDBForeignKeyPickerType = "BIGINT"
        #expect(!DuckDBForeignKeyPickerAdmission.admits(label))

        var picker = try #require(fixture.picker.catalog)
        #expect(picker.duckDBForeignKeyPickerType == "UBIGINT")
        #expect(DuckDBForeignKeyPickerAdmission.admits(picker))
        picker.page = 49
        #expect(DuckDBForeignKeyPickerAdmission.admits(picker))
        picker.duckDBForeignKeyPickerType = nil
        #expect(!DuckDBForeignKeyPickerAdmission.admits(picker))
        picker.page = 0
        #expect(!DuckDBForeignKeyPickerAdmission.admits(picker))
        picker.duckDBForeignKeyPickerType = "UBIGINT"
        picker.filterExpression = nil
        #expect(!DuckDBForeignKeyPickerAdmission.admits(picker))
        #expect(!DuckDBForeignKeyPickerAdmission.validFilter("0001", type: "UBIGINT"))
        #expect(!DuckDBForeignKeyPickerAdmission.validFilter("18446744073709551616", type: "UBIGINT"))
        #expect(!DuckDBForeignKeyPickerAdmission.validFilter(String(repeating: "a", count: 4097), type: "VARCHAR"))
        #expect(DuckDBForeignKeyPickerAdmission.validFilter("AA==", type: "BLOB"))
        #expect(!DuckDBForeignKeyPickerAdmission.validFilter("AA", type: "BLOB"))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_DEFINED_ROWS"] != nil))
    func defaultsAndBothForeignKeysUseTheReviewedOriginalRow() async throws {
        let environment = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_DEFINED_ROWS"]))
        let directory = repository.appendingPathComponent("build/duckdb-defined-grid/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("defined.duckdb")
        try FileManager.default.copyItem(at: seed, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "DuckDB defined grid fixture", settings: settings)
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)),
            credentialStore: MemoryConnectionCredentialStore(), documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: { _ in true },
            helperFactory: { BackendClient(executableURL: executable) })
        let before = try Data(contentsOf: seed)
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            let node = CatalogNode(profileID: profile.id, name: "related_rows", kind: .object, schema: "main",
                object: "related_rows", objectKind: "table")
            let document = try #require(await workspace.openData(node))
            try await pick(workspace, document)
            try await change(workspace, document)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: seed) == before)
    }

    private func pick(_ workspace: ApplicationWorkspace, _ document: SQLDocument) async throws {
        let grid = try #require(document.grid)
        let row = try #require(grid.rows.first)
        try #require(grid.canEdit && grid.duckDBRequiresTableRows && grid.duckDBRequiresScalarRows)
        #expect(grid.editableColumns == IndexSet([1, 2, 3, 4, 6]))
        #expect(row.values == ["1", "blue", "7", "5", "", "", "3", "6"].map(text))
        let keys = try #require(workspace.cachedForeignKeyPickerKeys(document, grid: grid))
        try #require(keys.count == 2)
        let composite = try #require(keys.first { $0.columns.count == 2 })
        let picker = try workspace.makeForeignKeyPicker(document, grid: grid, rowID: row.id, key: composite)
        await picker.load()
        try #require(picker.error == nil, Comment(rawValue: picker.error ?? "Could not load the related rows."))
        #expect(picker.searchOptions == ["tenant", "ext", "label"] && picker.rows.count == 3)
        picker.searchColumn = "label"
        #expect(!picker.exactMatch && picker.searchesDuckDBLabel)
        picker.search = "a"
        await picker.searchRows()
        #expect(picker.error == nil && picker.rows.count == 3)
        picker.search = "%"
        await picker.searchRows()
        #expect(picker.error == nil && picker.rows.isEmpty)
        picker.search = "et"
        await picker.searchRows()
        #expect(picker.error == nil && picker.rows.count == 1)
        #expect(picker.rows.first?.values.first == text(String(UInt64.max)))
        picker.exactMatch = true
        #expect(picker.hasUnappliedSearch)
        await picker.searchRows()
        #expect(picker.error == nil && picker.rows.isEmpty)
        picker.search = "Beta"
        await picker.searchRows()
        #expect(picker.error == nil && picker.rows.count == 1)
        picker.searchColumn = "tenant"
        picker.search = "blue"
        await picker.searchRows()
        #expect(picker.error == nil && picker.rows.count == 2)
        picker.searchColumn = "ext"
        picker.search = String(UInt64.max)
        await picker.searchRows()
        try #require(picker.error == nil && picker.rows.count == 1)
        let chosen = try #require(picker.rows.first)
        try #require(picker.choose(chosen))
        #expect(grid.rows[0].values[2] == text(String(UInt64.max)))
        #expect(grid.pendingCount == 1 && grid.rows[0].original == row.original)

        let single = try #require(keys.first { $0.columns.count == 1 })
        let options = try workspace.makeForeignKeyPicker(document, grid: grid, rowID: row.id, key: single)
        await options.load()
        let option = try #require(options.rows.first { $0.values.first?.value == "8" })
        try #require(options.choose(option))
        #expect(grid.rows[0].values[3] == text("8") && grid.pendingCount == 1)
        grid.set(text("forbidden"), row: 0, column: 5)
        #expect(grid.rows[0].values[5] == text(""))
        grid.set(text("Reviewed"), row: 0, column: 4)
        grid.set(text("11"), row: 0, column: 6)
        #expect(grid.request().duckDBDefaults == nil)
        try await apply(workspace, document, grid)
    }

    private func change(_ workspace: ApplicationWorkspace, _ document: SQLDocument) async throws {
        let grid = try #require(document.grid)
        let first = try #require(grid.rows.first)
        #expect(first.values == ["1", "blue", String(UInt64.max), "8", "Reviewed", "REVIEWED", "11", "22"].map(text))
        grid.set(.default, row: 0, column: 6)
        grid.set(.default, row: 0, column: 4)
        #expect(grid.request().duckDBDefaults == true)
        var insert = [text("2"), text("green"), text("7"), text("5"), ChangeValue.null, .default, .default, .default]
        insert[7] = text("99")
        #expect(!grid.insertDuckDBRow(values: insert))
        insert[7] = .default
        try #require(grid.insertDuckDBRow(values: insert))
        #expect(grid.pendingCount == 2)
        try await apply(workspace, document, grid)
        let refreshed = try #require(document.grid)
        try #require(refreshed.rows.count == 2)
        #expect(refreshed.rows[0].values == ["1", "blue", String(UInt64.max), "8", "", "", "3", "6"].map(text))
        #expect(refreshed.rows[1].values == [text("2"), text("green"), text("7"), text("5"), .null, .null, text("3"), text("6")])
    }

    private func apply(_ workspace: ApplicationWorkspace, _ document: SQLDocument, _ grid: GridDraft) async throws {
        await workspace.previewGrid(document)
        try #require(grid.preview != nil, Comment(rawValue: grid.error ?? "Could not review the pending rows."))
        let applied = await workspace.applyGrid(document)
        try #require(applied, Comment(rawValue: grid.error ?? "The reviewed rows were not applied."))
    }
}
