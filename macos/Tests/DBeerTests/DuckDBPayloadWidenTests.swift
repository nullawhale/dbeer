import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBPayloadWidenTests {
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

    @Test func fixtureRequiresOneExactScopedConversionAndStableTableLineage() throws {
        let file = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-payload-widen-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
        let scope = DuckDBStructureScope.payloadWiden
        let draft = try #require(fixture.preview.structure?.draft)
        let observed = try #require(fixture.outcome.observed)
        #expect(fixture.version == 1 && scope.capability == fixture.capability)
        #expect(fixture.connection.connection?.sessionPurpose == scope.rawValue)
        #expect(fixture.baseline.valid && observed.valid && fixture.unknown.valid)
        #expect(scope.admitsLoad(fixture.baseline) && !scope.admitsLoad(observed))
        #expect(scope.matchesPlan(fixture.plan, draft, fixture.baseline))
        #expect(scope.observes(observed, target: fixture.plan.target, draft: draft, original: fixture.baseline))
        var differentType = draft
        differentType.changes?[0].type?.scale = 1
        #expect(!scope.validDraft(differentType, for: fixture.baseline))
        var moved = observed
        moved.duckDBPayloadWidenTableIdentity = String(repeating: "b", count: 64)
        #expect(moved.valid && !scope.observes(moved, target: fixture.plan.target, draft: draft, original: fixture.baseline))
        var order = observed
        order.columns.reverse()
        #expect(!scope.observes(order, target: fixture.plan.target, draft: draft, original: fixture.baseline))
        var mixed = fixture.baseline
        mixed.duckDBARTIndexTableIdentity = fixture.baseline.duckDBPayloadWidenTableIdentity
        #expect(!mixed.valid)
        var alteredSQL = fixture.plan
        alteredSQL.sql[0] += " "
        #expect(!scope.matchesPlan(alteredSQL, draft, fixture.baseline))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_PAYLOAD_WIDEN"] == "1"))
    func workspaceReviewsWideningAndReadsIdenticalValuesWithTheNewNativeType() async throws {
        let environment = ProcessInfo.processInfo.environment
        let original = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_WRITE_PATH"]))
        let originalBytes = try Data(contentsOf: original)
        let helper = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let directory = repository.appendingPathComponent("build/duckdb-payload-widen-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("owned payload widening.duckdb")
        try FileManager.default.copyItem(at: original, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "Payload widening fixture", settings: settings)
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
            try #require(workspace.canWidenDuckDBPayload(table))
            await workspace.openTableStructure(table, create: false, duckDBEdit: .payloadWiden)
            let editor = try #require(workspace.structureEditor)
            let baseline = try #require(editor.baseline, Comment(rawValue: editor.error ?? "No widening baseline"))
            #expect(editor.duckDBPayloadColumn == "value" && editor.canOpenDraft && !editor.canSaveDraft && !editor.canPreview)
            editor.setDuckDBPayloadWiden(true)
            await editor.preparePreview()
            let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "No widening preview"))
            #expect(plan.sql == [#"ALTER TABLE "owned payload widening"."main"."managed_rows" ALTER COLUMN "value" TYPE DECIMAL(38,0) USING CAST("value" AS DECIMAL(38,0));"#])
            await editor.apply()
            #expect(decisions == 1 && editor.outcome == nil && editor.preview == plan)
            #expect(rows.tableResult?.rows == initial.rows && rows.grid?.canEdit == true)

            approved = true
            await editor.apply()
            let outcome = try #require(editor.outcome, Comment(rawValue: editor.error ?? "No widening receipt"))
            #expect(decisions == 2 && outcome.state == "applied")
            #expect(outcome.observed?.columns.map(\.nativeType) == ["BIGINT", "DECIMAL(38,0)"])
            #expect(outcome.observed?.duckDBPayloadWidenTableIdentity == baseline.duckDBPayloadWidenTableIdentity)
            await editor.checkExecutionStatus()
            #expect(editor.outcome == outcome && editor.error == nil)
            await workspace.closeTableStructure()
            await workspace.run(rows)
            let widened = try #require(rows.tableResult, Comment(rawValue: rows.tableFailure?.message ?? "No widened rows"))
            #expect(widened.rows == initial.rows && widened.columns?.map(\.nativeType) == ["BIGINT", "DECIMAL(38,0)"])
            #expect(widened.nativeValues?.first?[1].kind == "decimal")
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
