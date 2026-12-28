import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBEnumCreateTests {
    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private struct Fixture: Decodable {
        let version: Int
        let purpose, capability, limit, risk, sql: String
        let target: StructureTarget
        let draft: StructureDraft
    }

    private func fixture() throws -> Fixture {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-enum-create-v1.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    }

    @Test func byteExactLabelsAndOrderStayBoundToTheType() throws {
        let item = try fixture()
        #expect(item.version == 1 && item.purpose == DuckDBStructureScope.enumCreate.rawValue)
        #expect(item.capability == DuckDBStructureScope.enumCreate.capability)
        #expect(item.limit == DuckDBEnumCreate.limit && item.risk == DuckDBEnumCreate.risk)
        #expect(item.draft.valid(for: .duckdb) && !item.draft.valid(for: .postgresql))
        #expect(!DuckDBStructureCreateAdmission.validDraft(item.draft, supportsTypedCreate: true))
        #expect(!DuckDBSequenceCreate.validIntent(item.draft))
        let sql = try #require(DuckDBEnumCreate.sql(item.draft, target: item.target, catalog: "reviewed structure"))
        #expect(sql.utf8.elementsEqual(item.sql.utf8))
        var reordered = item.draft
        reordered.duckDBEnum?.labels.swapAt(1, 2)
        #expect(reordered != item.draft)
        let changed = try #require(DuckDBEnumCreate.sql(reordered, target: item.target, catalog: "reviewed structure"))
        #expect(!changed.utf8.elementsEqual(sql.utf8))
        for labels in [[], ["a", "a"], ["\0"], [String(repeating: "a", count: 513)], (0...32).map(String.init)] {
            var invalid = item.draft
            invalid.duckDBEnum?.labels = labels
            #expect(!invalid.valid && DuckDBEnumCreate.sql(invalid, target: item.target, catalog: "file") == nil)
        }
        var invalid = item.draft
        invalid.duckDBEnum?.name = "x'); SELECT 1; --"
        #expect(!invalid.valid)
        invalid = item.draft
        invalid.duckDBEnum?.column = "ID"
        #expect(!invalid.valid)
        invalid = item.draft
        invalid.duckDBSequence = .init(name: "ticket_id", column: "id")
        #expect(!invalid.valid)
        let encoded = try JSONEncoder().encode(invalid)
        #expect(throws: (any Error).self) { try JSONDecoder().decode(StructureDraft.self, from: encoded) }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_STRUCTURE_CREATE"] == "1"))
    func signedEnumEditorReviewsDictionariesAndReportsLimitedEvidence() async throws {
        let item = try fixture()
        let environment = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let original = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_WRITE_PATH"]))
        let directory = repository.appendingPathComponent("build/duckdb-enum-create/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("reviewed structure.duckdb")
        let intent = directory.appendingPathComponent("enum.dbeerstructure")
        try FileManager.default.copyItem(at: original, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "Named type and table", settings: settings)
        var decisions: [OperationConfirmation] = []
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard },
            executionDecision: { decisions.append($0); return true }, helperFactory: { BackendClient(executableURL: helper) })
        let main = CatalogNode(profileID: profile.id, name: "main", kind: .schema, schema: "main")
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            try #require(workspace.canCreateDuckDBEnumTable(main))
            await workspace.openTableStructure(main, create: true, duckDBEdit: .enumCreate)
            let composer = try #require(workspace.structureEditor)
            composer.table = item.target.table
            await composer.load()
            try #require(composer.baseline?.limitations == [item.limit] && !composer.canPreview)
            composer.draft = item.draft
            try #require(composer.canSaveDraft && composer.canPreview)
            await composer.saveDraft(to: intent, expectedDocument: composer.portableDraft, expectedVersion: nil)
            await workspace.closeTableStructure()
            await workspace.openTableStructure(main, create: true, duckDBEdit: .enumCreate)
            let editor = try #require(workspace.structureEditor)
            await editor.openDraft(from: intent, expectedDocument: editor.portableDraft, replaceReviewed: false)
            try #require(editor.baseline == nil && editor.draft == item.draft && !editor.canApply)
            await editor.load()
            await editor.preparePreview()
            let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "Missing paired preview"))
            #expect(plan.sql.count == 1 && plan.sql[0].utf8.elementsEqual(item.sql.utf8) && plan.risks == [item.risk])
            editor.draft.duckDBEnum?.labels.swapAt(1, 2)
            #expect(!editor.canApply)
            editor.draft = item.draft
            await editor.preparePreview()
            await editor.apply()
            let outcome = try #require(editor.outcome, Comment(rawValue: editor.error ?? "Missing reviewed outcome"))
            try #require(outcome.state == "applied" && outcome.observed?.duckDBEnum == item.draft.duckDBEnum)
            await editor.apply()
            await editor.checkExecutionStatus()
            #expect(decisions.count == 1 && editor.outcome == outcome)
            let evidence = try #require(editor.outcomeReview?.duckDBEvidence)
            let saved = try DuckDBStructureEvidence.decode(evidence.encoded())
            #expect(saved.comparison.receiptVersion == 4)
            await editor.inspectDuckDB(saved)
            let snapshot = try #require(editor.duckDBInspection, Comment(rawValue: editor.error ?? "Missing dictionary observation"))
            let object = try #require(snapshot.objects.first)
            #expect(object.definition?.duckDBEnum == item.draft.duckDBEnum)
            #expect(saved.comparison.label(for: object).contains("does not retain"))
            var reordered = snapshot.request
            reordered.duckDBEnum?.labels.swapAt(1, 2)
            #expect(!snapshot.matches(reordered))
            await workspace.closeTableStructure()
        } catch {
            await workspace.closeTableStructure()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }
}
