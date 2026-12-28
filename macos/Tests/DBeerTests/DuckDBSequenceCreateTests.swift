import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBSequenceCreateTests {
    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private struct Fixture: Decodable {
        let version: Int
        let purpose, capability, limit, risk, expression, sql: String
        let target: StructureTarget
        let draft: StructureDraft
    }

    private func fixture() throws -> Fixture {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-sequence-create-v1.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    }

    @Test func namesAndColumnIdentityProduceExactlyOneSequenceDefault() throws {
        let item = try fixture()
        #expect(item.version == 1 && item.purpose == DuckDBStructureScope.sequenceCreate.rawValue)
        #expect(item.capability == DuckDBStructureScope.sequenceCreate.capability)
        #expect(item.limit == DuckDBSequenceCreate.limit && item.risk == DuckDBSequenceCreate.risk)
        #expect(item.draft.valid(for: .duckdb) && !item.draft.valid(for: .postgresql))
        #expect(!DuckDBStructureCreateAdmission.validDraft(item.draft, supportsTypedCreate: true))
        #expect(DuckDBSequenceCreate.sql(item.draft, target: item.target, catalog: "reviewed structure") == item.sql)
        #expect(DuckDBSequenceCreate.projectedColumns(item.draft)?[1].defaultExpression == item.expression)
        for value in ["", "Mixed", "main.ticket", "ticket'); DROP TABLE facts; --", String(repeating: "a", count: 64)] {
            var invalid = item.draft
            invalid.duckDBSequence?.name = value
            #expect(!invalid.valid && DuckDBSequenceCreate.sql(invalid, target: item.target, catalog: "file") == nil)
        }
        for name in ["Id", "missing", "qty", "label"] {
            var invalid = item.draft
            invalid.duckDBSequence?.column = name
            #expect(!invalid.valid)
        }
        var invalid = item.draft
        invalid.columns[1].default = .init(kind: "expression", value: "nextval('other')")
        #expect(!invalid.valid)
        let raw = try JSONEncoder().encode(item.draft)
        let changed = String(decoding: raw, as: UTF8.self).replacingOccurrences(of: "\"ticket_id\"", with: "\"ticket_id\",\"sql\":\"ignored\"")
        #expect(throws: (any Error).self) { try JSONDecoder().decode(StructureDraft.self, from: Data(changed.utf8)) }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_STRUCTURE_CREATE"] == "1"))
    func signedSequenceEditorReviewsSavesAndObservesThePair() async throws {
        let item = try fixture()
        let environment = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let original = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_WRITE_PATH"]))
        let bytes = try Data(contentsOf: original)
        let directory = repository.appendingPathComponent("build/duckdb-sequence-create/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("reviewed structure.duckdb")
        let intent = directory.appendingPathComponent("sequence.dbeerstructure")
        try FileManager.default.copyItem(at: original, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "Sequence and table", settings: settings)
        var decisions: [OperationConfirmation] = []
        var approved = false
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard },
            executionDecision: { decisions.append($0); return approved }, helperFactory: { BackendClient(executableURL: helper) })
        let main = CatalogNode(profileID: profile.id, name: "main", kind: .schema, schema: "main")
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            try #require(workspace.canCreateDuckDBSequenceTable(main))
            let session = try #require(workspace.services[profile.id]?.sessionId)
            await workspace.openTableStructure(main, create: true, duckDBEdit: .sequenceCreate)
            let composer = try #require(workspace.structureEditor)
            composer.table = item.target.table
            await composer.load()
            try #require(composer.baseline?.limitations == [item.limit] && composer.typedDuckDBCreateAvailable,
                         Comment(rawValue: composer.error ?? "Missing sequence owner"))
            #expect(!composer.canPreview)
            composer.draft = item.draft
            try #require(composer.canSaveDraft && composer.canPreview)
            await composer.saveDraft(to: intent, expectedDocument: composer.portableDraft, expectedVersion: nil)
            let saved = try String(contentsOf: intent, encoding: .utf8)
            #expect(!saved.contains(file.path) && !saved.contains("nextval(") && !saved.contains("CREATE SEQUENCE"))
            await workspace.closeTableStructure()
            await workspace.openTableStructure(main, create: true, duckDBEdit: .sequenceCreate)
            let editor = try #require(workspace.structureEditor)
            await editor.openDraft(from: intent, expectedDocument: editor.portableDraft, replaceReviewed: false)
            try #require(editor.baseline == nil && editor.draft == item.draft && !editor.canApply,
                         Comment(rawValue: editor.error ?? "The saved draft did not reopen"))
            await editor.load()
            try #require(editor.canPreview, Comment(rawValue: editor.error ?? "Missing fresh baseline"))
            await editor.preparePreview()
            let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "Missing sequence preview"))
            #expect(plan.sql == [item.sql] && plan.risks == [item.risk])
            let script = directory.appendingPathComponent("sequence.sql")
            await editor.exportSQL(to: script, expectedPlan: plan, expectedVersion: nil)
            try #require(editor.error == nil, Comment(rawValue: editor.error ?? "Missing exact transaction"))
            let manual = try String(contentsOf: script, encoding: .utf8)
            #expect(manual.hasSuffix("BEGIN TRANSACTION;\n" + item.sql + "\nCOMMIT;\n"))
            editor.draft.duckDBSequence?.name = "revised"
            #expect(!editor.canApply)
            editor.draft = item.draft
            await editor.preparePreview()
            await editor.apply()
            try #require(decisions.count == 1 && editor.outcome == nil && editor.canApply)
            #expect(decisions.first?.generatedPreview?.contains(item.sql) == true)
            approved = true
            await editor.apply()
            let outcome = try #require(editor.outcome, Comment(rawValue: editor.error ?? "Missing reviewed outcome"))
            #expect(editor.exportablePlan == nil)
            try #require(outcome.state == "applied" && outcome.observed?.columns[1].defaultExpression == item.expression)
            await editor.apply()
            await editor.checkExecutionStatus()
            #expect(editor.error == nil && editor.outcome == outcome && decisions.count == 2)
            let evidence = try #require(editor.outcomeReview?.duckDBEvidence)
            await editor.inspectDuckDB(evidence)
            let snapshot = try #require(editor.duckDBInspection, Comment(rawValue: editor.error ?? "Missing sequence observation"))
            #expect(evidence.comparison.planned?.matches(snapshot.objects[0].definition) == true)
            #expect(editor.outcome == outcome && workspace.services[profile.id]?.sessionId == session)
            await workspace.closeTableStructure()
        } catch {
            await workspace.closeTableStructure()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: original) == bytes)
    }
}
