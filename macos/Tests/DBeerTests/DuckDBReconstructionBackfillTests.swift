import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBReconstructionBackfillTests {
    private struct Fixture: Decodable {
        struct Literal: Decodable {
            let kind: String
            let precision: Int?
            let scale: Int?
            let value: String
            let expression: String
            let source: String?
        }
        let baseline: StructureBaseline
        let backfillPreview: BackendCommand
        let backfillPlan: StructurePlan
        let backfillOutcome: StructureOutcome
        let backfillUnknown: StructureOutcome
        let backfillLiterals: [Literal]
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    @Test func sharedBackfillBindsOnlyCanonicalLiteralsAndExactAppendedObservation() throws {
        let file = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-reconstruction-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
        let scope = DuckDBStructureScope.reconstruction
        let admission = DuckDBReconstructionAdmission.self
        let baseline = fixture.baseline
        let draft = try #require(fixture.backfillPreview.structure?.draft)
        let plan = fixture.backfillPlan
        let observed = try #require(fixture.backfillOutcome.observed)
        #expect(draft.valid && scope.validDraft(draft, for: baseline))
        #expect(plan.valid && scope.matchesPlan(plan, draft, baseline))
        #expect(scope.observes(observed, target: baseline.target, draft: draft, original: baseline))
        #expect(fixture.backfillUnknown.valid && fixture.backfillUnknown.observed == nil)
        for literal in fixture.backfillLiterals {
            let type = StructureDataType(kind: literal.kind, precision: literal.precision, scale: literal.scale)
            let typed = admission.backfillDraft(name: "required", type: type, value: literal.value, source: literal.source)
            #expect(typed.backfills?.first?.expression == literal.expression)
            #expect(admission.backfillValue(typed)?.utf8.elementsEqual(literal.value.utf8) == true)
            #expect(scope.validDraft(typed, for: baseline))
        }

        for source in ["\u{0301}qty", "a\\b\"label", "col\", with delimiter"] {
            let typed = admission.backfillDraft(name: "required", value: "7", source: source)
            let parsed = try #require(admission.parsedBackfill(typed))
            #expect(parsed.source?.utf8.elementsEqual(source.utf8) == true)
            #expect(parsed.value == "7")
        }
        let invalid = ["NULL", "(SELECT 'value')", "CAST('6' AS VARCHAR)",
                       "system.main.decode(system.main.from_hex('FF'))",
                       "system.main.decode(system.main.from_hex('C3A9'))"]
        for expression in invalid {
            var replacement = draft
            replacement.backfills?[0].expression = expression
            #expect(!scope.validDraft(replacement, for: baseline))
        }
        var reordered = draft
        reordered.columnOrder = baseline.columns.map(\.name) + [draft.columns[0].name]
        #expect(!scope.validDraft(reordered, for: baseline))
        #expect(!scope.validDraft(admission.backfillDraft(name: "ID", value: "7"), for: baseline))
        #expect(!scope.validDraft(admission.backfillDraft(name: "value", type: .init(kind: "text"),
                                                       value: String(repeating: "a", count: 4096)), for: baseline))
        var wrong = observed
        wrong.columns[wrong.columns.count - 1].nullable = true
        #expect(!scope.observes(wrong, target: baseline.target, draft: draft, original: baseline))
        wrong = observed
        wrong.duckDBReconstructionTableIdentity = baseline.duckDBReconstructionTableIdentity
        #expect(!scope.observes(wrong, target: baseline.target, draft: draft, original: baseline))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_RECONSTRUCTION"] == "1"))
    func catalogBackfillsRequiredExactTextAndEmptyBinaryWithoutDefaults() async throws {
        let environment = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let fixture = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_COMPOSITE_GRID_FILE"]))
        let directory = repository.appendingPathComponent("build/duckdb-reconstruction-backfill/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("reviewed backfill.duckdb")
        try FileManager.default.copyItem(at: fixture, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "DuckDB backfill fixture", settings: settings)
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false, closeDecision: { _ in .discard },
            executionDecision: { _ in true }, helperFactory: { BackendClient(executableURL: executable) })
        let name = "composite_rows"
        let node = CatalogNode(profileID: profile.id, name: name, kind: .object, schema: "main", object: name, objectKind: "table")
        let expression = "system.main.decode(system.main.from_hex('6100c3a92762'))"
        let exact = "a\0é'b"
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            try await backfill(workspace, node: node, name: #"required"note"#, type: .text, value: exact, expression: expression)
            try await backfill(workspace, node: node, name: "empty blob", type: .blob, value: "",
                               expression: "system.main.from_base64('')")
            try await backfill(workspace, node: node, name: "from qty", type: .integer, value: "-1",
                               expression: #"COALESCE("qty", CAST('-1' AS INTEGER))"#, source: "qty")
            let document = try #require(await workspace.openData(node))
            let grid = try #require(document.grid, Comment(rawValue: document.localError ?? "Missing backfilled grid"))
            #expect(grid.canEdit && grid.duckDBKeyColumns == [2, 0])
            let rows = grid.rows.compactMap(\.original)
            let expectedText = ChangeValue(kind: "text", value: exact)
            let expectedBlob = ChangeValue(kind: "binary", value: "")
            #expect(rows.count == 2 && rows.allSatisfy { Array($0.dropFirst(3).prefix(2)) == [expectedText, expectedBlob] })
            #expect(rows.map { $0.last?.value } == ["11", "22"])
            let old = rows.map { $0.prefix(3).map(\.value) }
            #expect(old == [["same", "11", "1"], ["same", "22", "2"]])
            let columns = try await workspace.catalog(.init(kind: "columns", schema: "main", object: name, objectKind: "table"), profileID: profile.id)
            let appended = Array(columns.catalogRecords.suffix(3))
            #expect(appended.map { $0["nullable"] } == ["false", "false", "false"])
            #expect(appended.allSatisfy { $0["default"] == nil || $0["default"] == "" })
        } catch {
            await workspace.closeTableStructure()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    private func backfill(_ workspace: ApplicationWorkspace, node: CatalogNode, name: String, type: DuckDBAppendColumnType,
                          value: String, expression: String, source: String? = nil) async throws {
        await workspace.openTableStructure(node, create: false, duckDBEdit: .reconstruction)
        let editor = try #require(workspace.structureEditor)
        let baseline = try #require(editor.baseline, Comment(rawValue: editor.error ?? "Missing backfill baseline"))
        try #require(editor.duckDBBackfillAvailable)
        editor.setDuckDBReconstruction(true)
        editor.setDuckDBBackfill(true)
        editor.setDuckDBBackfill(name: name, type: type.initialType, value: nil)
        #expect(!editor.canPreview && editor.duckDBBackfillValue == nil)
        editor.setDuckDBBackfillSource(source)
        editor.setDuckDBBackfill(name: name, type: type.initialType, value: value)
        #expect(editor.duckDBBackfillSource == source)
        #expect(editor.draft.columnOrder == nil && editor.duckDBBackfillValue == value)
        await editor.preparePreview()
        let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "Missing reviewed backfill"))
        #expect(plan.sql[0].contains(expression) && plan.sql[0].contains(" NOT NULL") && !plan.sql[0].contains(" DEFAULT "))
        await editor.apply()
        let outcome = try #require(editor.outcome, Comment(rawValue: editor.error ?? "Missing backfill acknowledgement"))
        let observed = try #require(outcome.observed, Comment(rawValue: outcome.refreshError ?? "Missing backfill observation"))
        #expect(outcome.state == "applied" && outcome.steps.count == 1)
        #expect(observed.columns.map(\.name) == baseline.columns.map(\.name) + [name])
        #expect(observed.duckDBReconstructionTableIdentity != baseline.duckDBReconstructionTableIdentity)
        await editor.checkExecutionStatus()
        #expect(editor.error == nil && editor.outcome == outcome)
        await workspace.closeTableStructure()
    }
}
