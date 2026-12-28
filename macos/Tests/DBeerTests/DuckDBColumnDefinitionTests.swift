import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBColumnDefinitionTests {
    private struct Fixture: Decodable {
        let version: Int
        let table, capability: String
        let draft: StructureDraft
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func fixture() throws -> Fixture {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-column-definitions-v1.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    }

    @Test func definitionsAreTypedAndRevalidatedOnObservation() throws {
        let data = try fixture()
        try #require(data.version == 1 && data.capability == DuckDBColumnDefinition.capability)
        let draft = data.draft
        let target = StructureTarget(schema: "main", table: data.table, create: true)
        let sql = try #require(DuckDBStructureCreateAdmission.statement(draft, target: target, catalog: "native", supportsTypedCreate: true))
        #expect(sql.contains(#""name" VARCHAR NOT NULL DEFAULT 'O''Brien'"#))
        #expect(sql.contains(#"GENERATED ALWAYS AS (("qty" * 2)) VIRTUAL"#))
        #expect(!DuckDBStructureCreateAdmission.validDraft(draft))
        let keys = DuckDBStructureCreateAdmission.observedKeys(draft)
        let before = draft.columns.compactMap(DuckDBColumnDefinition.observation)
        try #require(before.count == 16 && DuckDBColumnDefinition.validObservation(before, keys: keys, table: data.table))
        #expect(before[8].defaultExpression == "NULL" && before[9].defaultExpression == "''" && before[10].defaultExpression == "'NULL'")
        var bad = before
        bad[13].duckDBGeneratedExpression = #"lower("duplicate")"#
        #expect(!DuckDBColumnDefinition.validObservation(bad, keys: keys, table: data.table))
        bad = before
        bad[2].defaultExpression = "'unexpected' || 'suffix'"
        #expect(!DuckDBColumnDefinition.validObservation(bad, keys: keys, table: data.table))
        for value in [#"("qty" * 2); SELECT 1"#, #"("qty" * 2147483648)"#, #"upper("name")"#, #""doubled""#] {
            var substituted = draft
            substituted.columns[12].generated?.expression = value
            #expect(!DuckDBStructureCreateAdmission.validDraft(substituted, supportsTypedCreate: true))
        }
        var injected = draft
        injected.columns[7].default.value = "CURRENT_DATE; SELECT 1"
        #expect(!DuckDBStructureCreateAdmission.validDraft(injected, supportsTypedCreate: true))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_WRITE_PATH"] != nil))
    func reviewedWorkspaceAuthorsAndObservesTheTypedDefinitions() async throws {
        let seed = URL(fileURLWithPath: try #require(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_WRITE_PATH"]))
        let executable = URL(fileURLWithPath: try #require(ProcessInfo.processInfo.environment["DBEER_TEST_HELPER"]))
        let directory = repository.appendingPathComponent("build/duckdb-column-definitions/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("definitions.duckdb")
        try FileManager.default.copyItem(at: seed, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "Reviewed column definitions", settings: settings)
        var confirmations: [OperationConfirmation] = []
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false,
            closeDecision: { _ in .discard }, executionDecision: { decision in
                confirmations.append(decision)
                return confirmations.count > 1
            },
            helperFactory: { BackendClient(executableURL: executable) })
        let data = try fixture()
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            let schema = CatalogNode(profileID: profile.id, name: "main", kind: .schema, schema: "main")
            await workspace.openTableStructure(schema, create: true)
            let editor = try #require(workspace.structureEditor)
            try await review(editor, data)
            #expect(confirmations.count == 2)
            #expect(confirmations.allSatisfy { $0.assessment.operations.first?.kind == "destructive" &&
                $0.operations.first?.type == "structure.apply" && $0.generatedPreview?.contains("GENERATED ALWAYS") == true })
        } catch {
            await workspace.closeTableStructure()
            await workspace.shutdown()
            throw error
        }
        await workspace.closeTableStructure()
        await workspace.shutdown()
    }

    private func review(_ editor: TableStructureEditorModel, _ data: Fixture) async throws {
        editor.table = data.table
        await editor.load()
        try #require(editor.duckDBColumnDefinitionsAvailable)
        let columns = data.draft.columns
        for (index, column) in columns.enumerated() {
            if index >= editor.draft.columns.count { editor.addDuckDBCreateColumn() }
            editor.setDuckDBCreateColumnName(column.name, at: index)
            editor.setDuckDBCreateColumnType(column.type, at: index)
            editor.setDuckDBCreateNullable(column.nullable, at: index)
            if let recipe = DuckDBVirtualColumn.parse(column, in: columns) {
                editor.setDuckDBGeneration(recipe, at: index)
            } else {
                editor.setDuckDBDefault(column.default, at: index)
            }
        }
        editor.setDuckDBCreateColumnName("new \"name", at: 2)
        #expect(editor.draft.columns[13].generated?.expression == #"upper("new ""name")"#)
        editor.setDuckDBCreateColumnName("name", at: 2)
        try #require(editor.draft == data.draft && editor.canPreview)
        await editor.preparePreview()
        try #require(editor.preview != nil, Comment(rawValue: editor.error ?? "Missing definition preview"))
        try #require(editor.preview?.destructive == true)
        await editor.apply()
        try #require(editor.outcome == nil && editor.preview != nil)
        await editor.apply()
        try #require(editor.outcome?.state == "applied", Comment(rawValue: editor.error ?? "Missing definition receipt"))
        let observed = try #require(editor.outcome?.observed)
        let expected = columns.compactMap(DuckDBColumnDefinition.observation)
        #expect(StructureTarget.intentBytes(observed.columns) == StructureTarget.intentBytes(expected))
    }
}
