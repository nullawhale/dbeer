import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBReviewedScalarRowTests {
    private struct Fixture: Decodable {
        struct Column: Decodable {
            let kind, nativeType, canonical, replacement, rejected: String
        }
        let version: Int
        let capability: String
        let columns: [Column]
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func contract() throws -> Fixture {
        let file = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-scalar-rows-v1.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
    }

    private func text(_ value: String) -> ChangeValue { .init(kind: "text", value: value) }

    @Test func sharedScalarContractRejectsInvalidInputsAndWrongEngines() throws {
        let fixture = try contract()
        #expect(fixture.capability == DuckDBReviewedWriteAdmission.scalarRowsCapability && fixture.version == 1)
        try #require(fixture.columns.count == 16)
        for (index, c) in fixture.columns.enumerated() {
            let type = StructureDataType(kind: c.kind)
            let draft = StructureDraft(columns: [
                .init(name: "sample", type: type, nullable: true, default: .init(kind: "none"))
            ])
            #expect(draft.valid(for: .duckdb))
            #expect(!draft.valid(for: .postgresql) && !draft.valid(for: .mysql) && !draft.valid(for: .mariadb))
            #expect(DuckDBAppendColumnType.nativeType(type) == c.nativeType)
            let column = ResultColumn(index: index, name: c.kind, engine: .duckdb, nativeType: c.nativeType)
            func parse(_ value: String) -> ChangeValue? {
                DuckDBReviewedWriteAdmission.editorValue(text(value), column: column, nullable: true)
            }
            #expect(parse(c.canonical) == text(c.canonical))
            #expect(parse(c.replacement) == text(c.replacement))
            #expect(parse(c.rejected) == nil)
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_WRITE_PATH"] != nil))
    func reviewedGridRoundTripsEveryScalarOnAnOwnedFile() async throws {
        let environment = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_WRITE_PATH"]))
        let directory = repository.appendingPathComponent("build/duckdb-scalar-grid/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("scalar.duckdb")
        try FileManager.default.copyItem(at: seed, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "DuckDB scalar grid fixture", settings: settings)
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)),
            credentialStore: MemoryConnectionCredentialStore(), documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: { _ in true },
            helperFactory: { BackendClient(executableURL: executable) })
        let fixture = try contract()
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            await workspace.loadSchemas(profile.id)
            let schema = try #require(workspace.catalogRoots[profile.id]?.first { $0.schema == "main" })
            try await createTable(workspace, schema: schema, fixture: fixture)
            let node = CatalogNode(profileID: profile.id, name: "exact_rows", kind: .object, schema: "main",
                object: "exact_rows", objectKind: "table")
            let document = try #require(await workspace.openData(node))
            try await edit(workspace, document, fixture)
        } catch {
            await workspace.closeTableStructure()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    private func createTable(_ workspace: ApplicationWorkspace, schema: CatalogNode, fixture: Fixture) async throws {
        await workspace.openTableStructure(schema, create: true)
        let editor = try #require(workspace.structureEditor)
        editor.table = "exact_rows"
        await editor.load()
        let key = try #require(fixture.columns.first?.kind)
        editor.draft = .init(columns: fixture.columns.map { c in
            .init(name: c.kind, type: .init(kind: c.kind), nullable: c.kind != key, default: .init(kind: "none"))
        }, keys: [.init(action: "add", kind: "primary", name: "PRIMARY", columns: [key])], authoringVersion: 2)
        await editor.preparePreview()
        await editor.apply()
        try #require(editor.outcome?.state == "applied", Comment(rawValue: editor.error ?? "No exact CREATE receipt"))
        await workspace.closeTableStructure()
    }

    private func edit(_ workspace: ApplicationWorkspace, _ document: SQLDocument, _ fixture: Fixture) async throws {
        let runtime = try #require(document.runtime)
        try #require(runtime.supportsDuckDBReviewedScalarRows)
        let grid = try #require(document.grid)
        try #require(grid.canEdit && grid.duckDBRequiresScalarRows && grid.rows.isEmpty,
            Comment(rawValue: grid.readOnlyReason ?? "Expected an editable scalar table"))
        let before = fixture.columns.map { text($0.canonical) }
        let nulls = [text("1")] + Array(repeating: ChangeValue.null, count: before.count - 1)
        try #require(grid.insertDuckDBRow(values: before))
        try #require(grid.insertDuckDBRow(values: nulls))
        let request = grid.request()
        #expect(!DuckDBReviewedWriteAdmission.admits(request, supportsTypedRows: true))
        #expect(DuckDBReviewedWriteAdmission.admits(request, supportsTypedRows: true, supportsScalarRows: true))
        await workspace.previewGrid(document)
        try #require(grid.preview != nil, Comment(rawValue: grid.error ?? "No scalar INSERT preview"))
        try #require(await workspace.applyGrid(document), Comment(rawValue: grid.error ?? "No scalar INSERT receipt"))
        let seeded = try #require(document.grid)
        try #require(seeded.rows.map(\.original) == [before, nulls])
        var after = [before[0]]
        for index in fixture.columns.indices.dropFirst() {
            let value = text(fixture.columns[index].replacement)
            seeded.set(value, row: 0, column: index)
            after.append(value)
        }
        seeded.selectedRows = IndexSet(integer: 1)
        seeded.deleteSelected()
        await workspace.previewGrid(document)
        try #require(seeded.preview != nil, Comment(rawValue: seeded.error ?? "No scalar edit preview"))
        try #require(await workspace.applyGrid(document), Comment(rawValue: seeded.error ?? "No scalar edit receipt"))
        let refreshed = try #require(document.grid)
        #expect(refreshed.canEdit && refreshed.pendingCount == 0)
        #expect(refreshed.rows.map(\.original) == [after])
    }
}
