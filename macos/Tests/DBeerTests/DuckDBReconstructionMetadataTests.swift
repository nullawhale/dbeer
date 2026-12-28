import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBReconstructionMetadataTests {
    private struct Fixture: Decodable {
        let version: Int
        let capability, table: String
        let duckDBComments: DuckDBTableComments
        let draft: StructureDraft
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func fixture() throws -> Fixture {
        let file = repository.appendingPathComponent("protocol/fixtures/duckdb-reconstruction-metadata-v1.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
    }

    @Test func metadataIsPositionalAndBounded() throws {
        let data = try fixture()
        try #require(data.version == 1 && data.capability == DuckDBReconstructionAdmission.metadataCapability)
        #expect(DuckDBReconstructionAdmission.needsMetadata(data.draft))
        #expect(DuckDBReconstructionAdmission.validDraftShape(data.draft))
        #expect(data.duckDBComments.valid(columnCount: 6))
        #expect(!data.duckDBComments.valid(columnCount: 5))
        #expect(!DuckDBTableComments(table: nil, columns: [nil]).valid(columnCount: 1))
        #expect(DuckDBTableComments(table: nil, columns: [""]).valid(columnCount: 1))
        #expect(!DuckDBTableComments(table: "bad\0text", columns: [nil]).valid(columnCount: 1))
        #expect(!DuckDBTableComments(table: String(repeating: "é", count: 2049), columns: [nil]).valid(columnCount: 1))
        for value in [#"{"columns":[null],"extra":true}"#, #"{"columns":[null],"table":null}"#] {
            #expect(throws: (any Error).self) { try JSONDecoder().decode(DuckDBTableComments.self, from: Data(value.utf8)) }
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_ANNOTATIONS"] != nil))
    func preservesIndexExpressionsCommentsDefaultsAndGeneratedColumns() async throws {
        let environment = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_ANNOTATIONS"]))
        let directory = repository.appendingPathComponent("build/duckdb-reconstruction/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("annotated.duckdb")
        try FileManager.default.copyItem(at: seed, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "Rebuild metadata", settings: settings)
        var confirmations = 0
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false,
            closeDecision: { _ in .discard }, executionDecision: { _ in confirmations += 1; return true },
            helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            let data = try fixture()
            let node = CatalogNode(profileID: profile.id, name: data.table, kind: .object, schema: "main",
                                   object: data.table, objectKind: "table")
            await workspace.openTableStructure(node, create: false, duckDBEdit: .reconstruction)
            let current = workspace.structureEditor
            let editor = try #require(current)
            try await exercise(editor, data)
            #expect(confirmations == 1)
            await workspace.closeTableStructure()
            let document = try #require(await workspace.openData(node))
            let grid = try #require(document.grid)
            try #require(grid.rows.count == 2 && grid.columns.count == 7)
            #expect(grid.rows[0].values[2].value == "A" && grid.rows[1].values[4].value == "16")
            #expect(grid.rows.allSatisfy { $0.values[6].value == "17" })
        } catch {
            await workspace.closeTableStructure()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    private func exercise(_ editor: TableStructureEditorModel, _ data: Fixture) async throws {
        let baseline = try #require(editor.baseline, Comment(rawValue: editor.error ?? "Missing reconstruction facts"))
        try #require(editor.duckDBRebuildMetadataAvailable)
        #expect(baseline.duckDBComments == data.duckDBComments)
        #expect(baseline.indexes?.map(\.name) == ["normalized", "note_qty"])
        #expect(baseline.indexes?.first?.displayARTTerms == ["lower(label)"])
        editor.beginDuckDBColumnEdits()
        editor.editDuckDBColumn("label") { $0.drop = true }
        #expect(!editor.canPreview)
        editor.editDuckDBColumn("label") { $0.drop = false }
        for change in data.draft.changes ?? [] {
            editor.editDuckDBColumn(change.name) { $0 = change }
        }
        editor.appendDuckDBRebuildColumn()
        editor.editDuckDBRebuildColumn(at: 0) { $0 = data.draft.columns[0] }
        try #require(editor.draft == data.draft && editor.canPreview)
        await editor.preparePreview()
        let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "Missing preview"))
        #expect(plan.destructive == true && plan.sql.count == 1)
        #expect(plan.sql[0].contains(#"IS 'Owner''s table; SELECT text';"#))
        #expect(plan.sql[0].contains(#"(system.main.lower("new ""label"))"#))
        var tampered = plan
        tampered.sql[0] = tampered.sql[0].replacingOccurrences(of: "Owner", with: "Other")
        #expect(!DuckDBReconstructionAdmission.matchesPlan(tampered, data.draft, baseline))
        await editor.apply()
        let fresh = try #require(editor.outcome?.observed, Comment(rawValue: editor.error ?? "Missing observed metadata"))
        #expect(editor.outcome?.state == "applied")
        #expect(fresh.duckDBComments?.columns == data.duckDBComments.columns + [nil])
        #expect(fresh.columns[2].duckDBGeneratedExpression == #"upper("new ""label")"#)
        #expect(fresh.columns[3].defaultExpression == "9" && fresh.columns[5].defaultExpression == nil)
        #expect(fresh.indexes?.last?.columns == ["qty", "new \"label"])
        var changed = fresh
        changed.duckDBComments = nil
        #expect(!DuckDBReconstructionAdmission.observes(changed, target: baseline.target, draft: data.draft, original: baseline))
    }
}
