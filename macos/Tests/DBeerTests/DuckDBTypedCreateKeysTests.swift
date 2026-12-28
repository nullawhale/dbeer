import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBTypedCreateKeysTests {
    private struct Fixture: Decodable {
        let baseline: StructureBaseline
        let compositePreview: BackendCommand
        let compositePlan: StructurePlan
        let compositeOutcome: StructureOutcome
        let keyOnlyPreview: BackendCommand
        let keyOnlyPlan: StructurePlan
        let keyOnlyOutcome: StructureOutcome
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    @Test func typedCreateFixtureRequiresExactScalarTypesAndOrderedKey() throws {
        let file = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-structure-create-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
        let admission = DuckDBStructureCreateAdmission.self
        for (request, plan, outcome) in [(fixture.compositePreview, fixture.compositePlan, fixture.compositeOutcome),
                                         (fixture.keyOnlyPreview, fixture.keyOnlyPlan, fixture.keyOnlyOutcome)] {
            let draft = try #require(request.structure?.draft)
            var observed = try #require(outcome.observed)
            #expect(!admission.validDraft(draft))
            #expect(admission.validDraft(draft, supportsTypedCreate: true))
            #expect(plan.valid && admission.matchesPlan(plan, draft, fixture.baseline))
            #expect(outcome.valid && admission.observes(observed, target: plan.target, draft: draft))
            var wrong = draft
            wrong.keys?[0].columns?[0] = "unknown column"
            #expect(!admission.validDraft(wrong, supportsTypedCreate: true))
            wrong = draft
            let first = try #require(wrong.keys?.first?.columns?.first)
            wrong.keys?[0].columns?.append(first)
            #expect(!admission.validDraft(wrong, supportsTypedCreate: true))
            observed.columns[0].nullable.toggle()
            #expect(!admission.observes(observed, target: plan.target, draft: draft))
        }
        let draft = try #require(fixture.compositePreview.structure?.draft)
        var reorderedKeys = try #require(fixture.compositeOutcome.observed)
        reorderedKeys.keys?[0].columns.reverse()
        #expect(reorderedKeys.valid && !admission.observes(reorderedKeys, target: fixture.compositePlan.target, draft: draft))
        var wrong = draft
        wrong.keys?[0].columns?.reverse()
        #expect(admission.validDraft(wrong, supportsTypedCreate: true))
        #expect(!admission.matchesPlan(fixture.compositePlan, wrong, fixture.baseline))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_STRUCTURE_CREATE"] == "1"))
    func catalogEditorPersistsOrderedCompositeKeyAndOpensEditableGrid() async throws {
        let environment = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let directory = repository.appendingPathComponent("build/duckdb-typed-create-keys/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("reviewed typed keys.duckdb")
        let clean = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: file.path))
        let creator = BackendClient(executableURL: executable)
        do {
            try await creator.start()
            _ = try await creator.request(.duckDBCreate(clean))
        } catch {
            _ = await creator.shutdown()
            throw error
        }
        _ = await creator.shutdown()
        var settings = clean
        settings.policy = .init(environment: .development)
        settings.duckdb?.reviewedWrites = true
        let profile = SavedConnection(name: "DuckDB typed key authoring fixture", settings: settings)
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false, closeDecision: { _ in .discard },
            executionDecision: { _ in true }, helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            let schema = CatalogNode(profileID: profile.id, name: "main", kind: .schema, schema: "main")
            await workspace.openTableStructure(schema, create: true)
            let editor = try #require(workspace.structureEditor)
            editor.table = "typed keys"
            await editor.load()
            let baseline = try #require(editor.baseline, Comment(rawValue: editor.error ?? "Missing CREATE baseline"))
            try #require(editor.typedDuckDBCreateAvailable)
            editor.setDuckDBCreateColumnName("code", at: 0)
            editor.setDuckDBCreateColumnType(.init(kind: "text"), at: 0)
            editor.setDuckDBCreateColumnName("payload", at: 1)
            editor.setDuckDBCreateColumnType(.init(kind: "blob"), at: 1)
            editor.addDuckDBCreateColumn()
            editor.setDuckDBCreateColumnName("shard", at: 2)
            editor.setDuckDBCreateColumnType(.init(kind: "integer"), at: 2)
            editor.setDuckDBCreatePrimaryKey(true, at: 2)
            editor.moveDuckDBCreatePrimaryKey(at: 1, by: -1)
            editor.setDuckDBCreateColumnName("code", at: 2)
            #expect(!editor.canPreview && editor.duckDBCreatePrimaryKeyColumns == [2, 0])
            editor.setDuckDBCreateColumnName("shard", at: 2)
            editor.setDuckDBCreatePrimaryKey(false, at: 0)
            #expect(editor.draft.columns[0].nullable && editor.duckDBCreatePrimaryKeyColumns == [2])
            editor.setDuckDBCreatePrimaryKey(true, at: 0)
            #expect(editor.canPreview && editor.draft.keys?.first?.columns == ["shard", "code"])
            await editor.preparePreview()
            let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "Missing typed CREATE preview"))
            #expect(plan.sql == [#"CREATE TABLE "reviewed typed keys"."main"."typed keys" ("code" VARCHAR NOT NULL, "payload" BLOB, "shard" INTEGER NOT NULL, PRIMARY KEY ("shard", "code"));"#])
            #expect(DuckDBStructureCreateAdmission.matchesPlan(plan, editor.draft, baseline))
            await editor.apply()
            let outcome = try #require(editor.outcome, Comment(rawValue: editor.error ?? "Missing typed CREATE acknowledgement"))
            let observed = try #require(outcome.observed, Comment(rawValue: outcome.refreshError ?? "Missing typed CREATE observation"))
            #expect(outcome.state == "applied" && observed.keys?.first?.columns == ["shard", "code"])
            #expect(observed.columns.map(\.nativeType) == ["VARCHAR", "BLOB", "INTEGER"])
            await editor.checkExecutionStatus()
            #expect(editor.error == nil && editor.outcome == outcome)
            await workspace.closeTableStructure()

            let node = CatalogNode(profileID: profile.id, name: "typed keys", kind: .object, schema: "main",
                object: "typed keys", objectKind: "table")
            let document = try #require(await workspace.openData(node))
            let grid = try #require(document.grid)
            try #require(grid.canEdit && grid.duckDBKeyColumns == [2, 0],
                         Comment(rawValue: grid.readOnlyReason ?? "Missing editable native composite key"))
            let row: [ChangeValue] = [.init(kind: "text", value: "zero\0suffix"), .null, .init(kind: "text", value: "7")]
            try #require(grid.insertDuckDBRow(values: row))
            await workspace.previewGrid(document)
            try #require(await workspace.applyGrid(document), Comment(rawValue: grid.error ?? "Missing composite INSERT receipt"))
            #expect(document.grid?.rows.first?.original == row)
        } catch {
            await workspace.closeTableStructure()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }
}
