import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBTableActionsTests {
    private struct Scenario: Decodable {
        let draft: StructureDraft
        let plan: StructurePlan
        let outcome: StructureOutcome
    }
    private struct Fixture: Decodable {
        let version: Int
        let capability: String
        let purpose: String
        let baseline: StructureBaseline
        let rename: Scenario
        let drop: Scenario
    }
    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func fixture() throws -> Fixture {
        let file = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-table-actions-v1.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
    }

    @Test func singleActionScopeBindsNamesCountsAndCompleteMetadata() throws {
        let data = try fixture()
        let scope = DuckDBStructureScope.tableActions
        let base = data.baseline
        #expect(data.version == 1 && data.capability == scope.capability && data.purpose == scope.rawValue)
        #expect(base.valid && scope.admitsLoad(base) && !DuckDBStructureScope.reconstruction.admitsLoad(base))
        #expect(!scope.validDraft(DuckDBReconstructionAdmission.draft(), for: base))
        #expect(!scope.validDraft(DuckDBTableActions.rename("ACTION_ITEMS"), for: base))
        for scenario in [data.rename, data.drop] {
            let draft = scenario.draft
            let plan = scenario.plan
            #expect(scope.validDraft(draft, for: base) && scope.matchesPlan(plan, draft, base))
            #expect(DuckDBTableActions.matchesReceipt(scenario.outcome, plan: plan, draft: draft, original: base))
            var changed = plan
            changed.destructive = false
            #expect(!scope.matchesPlan(changed, draft, base))
            changed = plan
            changed.risks.removeFirst()
            #expect(!scope.matchesPlan(changed, draft, base))
            changed = plan
            changed.sql[0] = "DROP TABLE action_items CASCADE;"
            #expect(!scope.matchesPlan(changed, draft, base))
            var forged = draft
            forged.allowDestructive = nil
            #expect(!scope.validDraft(forged, for: base))
            forged = draft
            forged.indexes = [.init(action: "drop", name: "extra")]
            #expect(!scope.validDraft(forged, for: base))
            var count = base
            count.limitations[1] = "Reviewed 1001 rows."
            #expect(!scope.admitsLoad(count))
            count.limitations[1] = "Reviewed 3 rows."
            #expect(!scope.matchesPlan(plan, draft, count))
            var unknown = scenario.outcome
            unknown.state = "outcomeUnknown"
            unknown.steps = [.init(state: "unknown")]
            #expect(!DuckDBTableActions.matchesReceipt(unknown, plan: plan, draft: draft, original: base))
            unknown.droppedTarget = false
            unknown.observed = nil
            unknown.refreshError = "Inspect the original file."
            #expect(DuckDBTableActions.matchesReceipt(unknown, plan: plan, draft: draft, original: base))
        }
        var observed = try #require(data.rename.outcome.observed)
        observed.duckDBComments = nil
        #expect(!scope.observes(observed, target: base.target, draft: data.rename.draft, original: base))
        observed = try #require(data.rename.outcome.observed)
        observed.duckDBReconstructionTableIdentity = String(repeating: "5", count: 64)
        #expect(!scope.observes(observed, target: base.target, draft: data.rename.draft, original: base))
        observed = try #require(data.rename.outcome.observed)
        observed.target.table = "replacement"
        #expect(!scope.observes(observed, target: base.target, draft: data.rename.draft, original: base))
        var removed = data.drop.outcome
        removed.droppedTarget = false
        #expect(!DuckDBTableActions.matchesReceipt(removed, plan: data.drop.plan, draft: data.drop.draft, original: base))
        var indexed = base
        indexed.indexes = [.init(name: "label_idx", columns: ["label"], unique: false, supported: false)]
        #expect(scope.validDraft(data.drop.draft, for: indexed))
        #expect(!scope.validDraft(data.rename.draft, for: indexed))
        #expect(!scope.matchesPlan(data.drop.plan, data.drop.draft, indexed))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_TABLE_ACTIONS_FILE"] != nil))
    func signedEditorRenamesAnnotatedTableThenRemovesIndexedTable() async throws {
        let environment = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_TABLE_ACTIONS_FILE"]))
        let original = try Data(contentsOf: seed)
        let directory = repository.appendingPathComponent("build/duckdb-table-actions/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("reviewed structure.duckdb")
        try FileManager.default.copyItem(at: seed, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "Table actions", settings: settings)
        var confirmations: [OperationConfirmation] = []
        var approve = false
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard },
            executionDecision: { confirmations.append($0); return approve },
            helperFactory: { BackendClient(executableURL: helper) })
        func node(_ name: String) -> CatalogNode {
            CatalogNode(profileID: profile.id, name: name, kind: .object, schema: "main", object: name, objectKind: "table")
        }
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            let session = try #require(workspace.services[profile.id]?.sessionId)
            for name in ["action_items", "action_queue"] {
                let drop = name == "action_queue"
                let target = node(name)
                try #require(workspace.canChangeDuckDBTable(target))
                await workspace.openTableStructure(target, create: false, duckDBEdit: .tableActions)
                let editor = try #require(workspace.structureEditor)
                let base = try #require(editor.baseline, Comment(rawValue: editor.error ?? "Missing complete metadata"))
                try #require(editor.isDuckDBTableAction && !editor.canPreview)
                if drop {
                    #expect(!editor.canRenameDuckDBTable && base.indexes?.first?.definition != nil)
                    editor.setDuckDBTableRename("denied")
                    #expect(!editor.canPreview)
                    editor.setDuckDBTableRemoval(true)
                } else {
                    #expect(editor.canRenameDuckDBTable && base.duckDBComments?.table == "Reviewed objects")
                    #expect(base.columns[2].duckDBGeneratedExpression != nil && base.columns[1].defaultExpression != nil)
                    editor.setDuckDBTableRename("ACTION_ITEMS")
                    #expect(!editor.canPreview)
                    editor.setDuckDBTableRename(#"new"items"#)
                }
                try #require(editor.canPreview && editor.canSaveDraft)
                await editor.preparePreview()
                let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "Missing reviewed plan"))
                #expect(plan.destructive == true && plan.droppedTarget == drop)
                #expect(plan.risks.first == (drop ? "Reviewed 3 rows." : "Reviewed 2 rows."))
                if drop {
                    #expect(plan.sql == [#"DROP TABLE "reviewed structure"."main"."action_queue" RESTRICT;"#])
                    #expect(plan.risks.contains(DuckDBTableActions.indexesRisk))
                } else {
                    #expect(plan.sql == [#"ALTER TABLE "reviewed structure"."main"."action_items" RENAME TO "new""items";"#])
                }
                let previous = confirmations.count
                approve = false
                await editor.apply()
                try #require(confirmations.count == previous + 1 && editor.outcome == nil && editor.preview == plan)
                #expect(confirmations.last?.assessment.operations.first?.kind == "destructive")
                #expect(confirmations.last?.generatedPreview?.contains(plan.sql[0]) == true)
                approve = true
                await editor.apply()
                let result = try #require(editor.outcome, Comment(rawValue: editor.error ?? "Missing table receipt"))
                #expect(confirmations.count == previous + 2 && result.state == "applied" && result.refreshError == nil)
                #expect(!editor.canApply && result.droppedTarget == drop)
                if drop {
                    #expect(result.observed == nil && editor.targetWasDropped)
                } else {
                    let observed = try #require(result.observed)
                    #expect(observed.target.table == #"new"items"# && observed.duckDBComments == base.duckDBComments)
                    #expect(observed.columns == base.columns && observed.keys == base.keys)
                    #expect(observed.duckDBReconstructionTableIdentity == base.duckDBReconstructionTableIdentity)
                }
                await editor.apply()
                await editor.checkExecutionStatus()
                #expect(editor.error == nil && editor.outcome == result && confirmations.count == previous + 2)
                await workspace.closeTableStructure()
            }
            #expect(workspace.services[profile.id]?.sessionId == session)
            let document = try #require(await workspace.openData(node(#"new"items"#)))
            let grid = try #require(document.grid)
            #expect(grid.rows.count == 2 && grid.columns.count == 4)
            #expect(grid.rows.contains { $0.values[2].value == "A" })
        } catch {
            await workspace.closeTableStructure()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: seed) == original)
    }
}
