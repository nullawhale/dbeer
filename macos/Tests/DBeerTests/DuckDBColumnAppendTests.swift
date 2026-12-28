import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBColumnAppendTests {
    private struct Fixture: Decodable {
        let version: Int
        let capability: String
        let connection: BackendCommand
        let preview: BackendCommand
        let baseline: StructureBaseline
        let plan: StructurePlan
        let outcome: StructureOutcome
        let unknown: StructureOutcome
    }

    @Test func fixtureRequiresOneExactScopedAppendAndStableTableLineage() throws {
        let file = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-column-append-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
        let scope = DuckDBStructureScope.columnAppend
        let draft = try #require(fixture.preview.structure?.draft)
        let observed = try #require(fixture.outcome.observed)
        #expect(fixture.version == 1 && scope.capability == fixture.capability)
        #expect(fixture.connection.connection?.sessionPurpose == scope.rawValue)
        #expect(fixture.baseline.valid && observed.valid && fixture.unknown.valid)
        #expect(scope.admitsLoad(fixture.baseline) && !scope.admitsLoad(observed))
        #expect(scope.matchesPlan(fixture.plan, draft, fixture.baseline))
        #expect(scope.observes(observed, target: fixture.plan.target, draft: draft, original: fixture.baseline))
        #expect(scope.observes(observed, target: fixture.plan.target, draft: draft))
        var differentType = draft
        differentType.columns[0].type = .init(kind: "real")
        #expect(!scope.validDraft(differentType, for: fixture.baseline))
        differentType.columns[0].type = .init(kind: "numeric", precision: 39, scale: 38)
        #expect(!scope.validDraft(differentType, for: fixture.baseline))
        differentType.columns[0].type = .init(kind: "text")
        #expect(!scope.matchesPlan(fixture.plan, differentType, fixture.baseline))
        #expect(!scope.observes(observed, target: fixture.plan.target, draft: differentType, original: fixture.baseline))
        var moved = observed
        moved.duckDBColumnAppendTableIdentity = String(repeating: "b", count: 64)
        #expect(moved.valid && !scope.observes(moved, target: fixture.plan.target, draft: draft, original: fixture.baseline))
        var order = observed
        order.columns.reverse()
        #expect(!scope.observes(order, target: fixture.plan.target, draft: draft, original: fixture.baseline))
        var mixed = fixture.baseline
        mixed.duckDBARTIndexTableIdentity = fixture.baseline.duckDBColumnAppendTableIdentity
        #expect(!mixed.valid)
        var alteredSQL = fixture.plan
        alteredSQL.sql[0] += " "
        #expect(!scope.matchesPlan(alteredSQL, draft, fixture.baseline))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_COLUMN_APPEND"] == "1"))
    func workspaceReviewsAppendAndKeepsOriginalRowsWithNewNulls() async throws {
        let environment = ProcessInfo.processInfo.environment
        let original = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_WRITE_PATH"]))
        let originalBytes = try Data(contentsOf: original)
        let helper = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let directory = repository.appendingPathComponent("build/duckdb-column-append-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("owned column append.duckdb")
        try FileManager.default.copyItem(at: original, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "Column append fixture", settings: settings)
        var decisions = 0
        var approved = false
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(library: .init(
            connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard },
            executionDecision: { _ in decisions += 1; return approved },
            helperFactory: { BackendClient(executableURL: helper) })
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            let session = try #require(workspace.services[profile.id]?.sessionId)
            let table = CatalogNode(profileID: profile.id, name: "managed_rows", kind: .object,
                schema: "main", object: "managed_rows", objectKind: "table")
            let rows = try #require(await workspace.openData(table))
            let initial = try #require(rows.tableResult)
            #expect(initial.rows == [["1", "7"], ["2", nil]] && rows.grid?.canEdit == true)
            try #require(workspace.canAppendDuckDBColumn(table))
            await workspace.openTableStructure(table, create: false, duckDBEdit: .columnAppend)
            let editor = try #require(workspace.structureEditor)
            let baseline = try #require(editor.baseline, Comment(rawValue: editor.error ?? "No append baseline"))
            #expect(editor.isDuckDBColumnAppend && editor.canOpenDraft && !editor.canSaveDraft && !editor.canPreview)
            editor.setDuckDBAppendedColumnName("VALUE")
            #expect(!editor.canPreview)
            editor.setDuckDBAppendedColumn(name: "", type: .init(kind: "numeric", precision: 38, scale: 38))
            editor.setDuckDBAppendedColumnName(#"future"value"#)
            try #require(editor.canPreview)
            let fileURL = directory.appendingPathComponent("append.dbeerstructure")
            try #require(editor.canSaveDraft)
            await editor.saveDraft(to: fileURL, expectedDocument: editor.portableDraft, expectedVersion: nil)
            editor.discard()
            await editor.openDraft(from: fileURL, expectedDocument: editor.portableDraft, replaceReviewed: false)
            try #require(editor.hasPendingDuckDBDraft && !editor.canPreview && !editor.canApply)
            await editor.load()
            try #require(editor.canPreview && editor.baseline?.id != baseline.id)
            await editor.preparePreview()
            let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "No append preview"))
            #expect(plan.sql == [#"ALTER TABLE "owned column append"."main"."managed_rows" ADD COLUMN "future""value" DECIMAL(38,38);"#])
            await editor.apply()
            #expect(decisions == 1 && editor.outcome == nil && editor.preview == plan)
            #expect(rows.tableResult?.rows == initial.rows && rows.grid?.canEdit == true)

            approved = true
            await editor.apply()
            let outcome = try #require(editor.outcome, Comment(rawValue: editor.error ?? "No append receipt"))
            #expect(decisions == 2 && outcome.state == "applied")
            #expect(outcome.observed?.columns.map(\.nativeType) == ["BIGINT", "BIGINT", "DECIMAL(38,38)"])
            #expect(outcome.observed?.duckDBColumnAppendTableIdentity == baseline.duckDBColumnAppendTableIdentity)
            #expect(rows.grid?.resultIsStale == true)
            await editor.checkExecutionStatus()
            #expect(editor.outcome == outcome && editor.error == nil)
            await workspace.closeTableStructure()
            await workspace.run(rows)
            let appended = try #require(rows.tableResult, Comment(rawValue: rows.tableFailure?.message ?? "No appended rows"))
            #expect(appended.rows == [["1", "7", nil], ["2", nil, nil]])
            #expect(appended.columns?.map(\.nativeType) == ["BIGINT", "BIGINT", "DECIMAL(38,38)"])
            #expect(appended.columns?.last?.name == #"future"value"#)
            #expect(appended.nativeValues?.allSatisfy { $0.last?.kind == "null" } == true)
            #expect(rows.grid?.canEdit == true && workspace.services[profile.id]?.sessionId == session)
        } catch {
            await workspace.closeTableStructure()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: original) == originalBytes)
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }
}
