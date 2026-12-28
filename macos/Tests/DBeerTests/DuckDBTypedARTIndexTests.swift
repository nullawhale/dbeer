import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBTypedARTIndexTests {
    private struct Scenario: Decodable {
        let baseline: StructureBaseline
        let draft: StructureDraft
        let plan: StructurePlan
        let observed: StructureBaseline
    }
    private struct Fixture: Decodable {
        let version: Int
        let capability: String?
        let create: Scenario
        let drop: Scenario
    }
    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func fixtures(expressions: Bool = false) throws -> Fixture {
        let name = expressions ? "art-expression" : "typed-art-index"
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-\(name)-v1.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    }

    @Test func sharedInventoryRequiresTheOriginalTableAndEveryRetainedIndex() throws {
        let fixture = try fixtures()
        #expect(fixture.version == 1)
        for (scope, scenario) in [(DuckDBStructureScope.artIndex, fixture.create), (.artIndexDrop, fixture.drop)] {
            let base = scenario.baseline
            let draft = scenario.draft
            #expect(base.valid && scope.admitsLoad(base) && scope.validDraft(draft, for: base))
            #expect(scenario.plan.valid && scope.matchesPlan(scenario.plan, draft, base))
            #expect(scope.observes(scenario.observed, target: base.target, draft: draft, original: base))
            var legacy = base
            legacy.limitations = [scope == .artIndex ? DuckDBARTIndexAdmission.uniqueAvailable : DuckDBARTIndexAdmission.dropLimitation]
            #expect(!scope.admitsLoad(legacy) && !scope.validDraft(draft, for: legacy))
            legacy.limitations = ["unknown"]
            #expect(!scope.admitsLoad(legacy))
            var plan = scenario.plan
            plan.risks.removeLast()
            #expect(!scope.matchesPlan(plan, draft, base))
            var changed = scenario.observed
            changed.indexes?.removeLast()
            #expect(!scope.observes(changed, target: base.target, draft: draft, original: base))
            changed = scenario.observed
            changed.keys?[0].columns.reverse()
            #expect(!scope.observes(changed, target: base.target, draft: draft, original: base))
            changed = scenario.observed
            changed.duckDBARTIndexTableIdentity = String(repeating: "f", count: 64)
            #expect(!scope.observes(changed, target: base.target, draft: draft, original: base))
        }
    }

    @Test func exactOrderUniquenessAndNameAreBoundToOneSelectedIndex() throws {
        let fixture = try fixtures()
        let scope = DuckDBStructureScope.artIndex
        let base = fixture.create.baseline
        var edit = fixture.create.draft
        edit.indexes?[0].columns = ["label", "amount"]
        #expect(scope.validDraft(edit, for: base) && !scope.matchesPlan(fixture.create.plan, edit, base))
        #expect(!scope.observes(fixture.create.observed, target: base.target, draft: edit, original: base))
        edit.indexes?[0].columns = ["amount", "amount"]
        #expect(!scope.validDraft(edit, for: base))
        edit.indexes?[0].columns = ["missing"]
        #expect(!scope.validDraft(edit, for: base))
        edit = fixture.create.draft
        edit.indexes?[0].name = "BY_LABEL"
        #expect(!scope.validDraft(edit, for: base))
        edit = fixture.create.draft
        edit.indexes?[0].unique = nil
        var plan = fixture.create.plan
        plan.sql[0] = plan.sql[0].replacingOccurrences(of: "CREATE UNIQUE INDEX", with: "CREATE INDEX")
        plan.risks.removeLast()
        #expect(scope.matchesPlan(plan, edit, base))
        var observed = fixture.create.observed
        #expect(!scope.observes(observed, target: base.target, draft: edit, original: base))
        observed.indexes?[0].unique = false
        #expect(scope.observes(observed, target: base.target, draft: edit, original: base))
        let peer = DuckDBARTIndexAdmission.dropDraft(name: "by_label")
        let drop = DuckDBStructureScope.artIndexDrop
        #expect(drop.validDraft(peer, for: fixture.drop.baseline))
        #expect(!drop.matchesPlan(fixture.drop.plan, peer, fixture.drop.baseline))
        #expect(!drop.observes(fixture.drop.observed, target: base.target, draft: peer, original: fixture.drop.baseline))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_TYPED_ART_FILE"] != nil))
    func workspaceCreatesThenDropsOneOrderedUniqueIndex() async throws {
        try await createAndDropOrderedIndex(computed: false)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_TYPED_ART_FILE"] != nil))
    func workspaceCreatesThenDropsOneComputedUniqueIndex() async throws {
        try await createAndDropOrderedIndex(computed: true)
    }

    private func createAndDropOrderedIndex(computed: Bool) async throws {
        let env = ProcessInfo.processInfo.environment
        let original = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_TYPED_ART_FILE"]))
        let originalBytes = try Data(contentsOf: original)
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let directory = repository.appendingPathComponent("build/duckdb-art-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let source = directory.appendingPathComponent("ordered art.duckdb")
        try FileManager.default.copyItem(at: original, to: source)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development, readOnly: false), duckdb: .init(path: source.path, reviewedWrites: true))
        let profile = SavedConnection(name: "Ordered ART fixture", settings: settings)
        var confirmed = false
        var decisions = 0
        var latest: OperationConfirmation?
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(library: .init(
            connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard },
            executionDecision: { review in latest = review; decisions += 1; return confirmed },
            helperFactory: { BackendClient(executableURL: helper) })
        do {
            await workspace.start()
            await workspace.connectProfile(profile.id)
            let session = try #require(workspace.services[profile.id]?.sessionId)
            await workspace.loadSchemas(profile.id)
            let schema = try #require(workspace.catalogRoots[profile.id]?.first { $0.schema == "main" })
            await workspace.expand(schema)
            let group = try #require(schema.children?.first { $0.objectKind == "table" })
            await workspace.expand(group)
            let table = try #require(group.children?.first { $0.name == "ordered_items" })
            await workspace.openTableStructure(table, create: false, duckDBEdit: .artIndex)
            let editor = try #require(workspace.structureEditor)
            let baseline = try #require(editor.baseline, Comment(rawValue: editor.error ?? "No ordered ART baseline"))
            #expect(editor.usesTypedDuckDBART && editor.typedARTColumns.isEmpty && !editor.canPreview)
            #expect(baseline.keys?.first?.columns == ["shard", "id"])
            #expect(baseline.indexes?.map(\.name) == ["by_blob", "z_last"])
            editor.setDuckDBARTIndexName(#"By"Value"#)
            editor.setDuckDBARTIndexUnique(true)
            #expect(!editor.canPreview)
            editor.setTypedARTColumn(#"part"no"#, selected: true)
            editor.setTypedARTColumn("amount", selected: true)
            await editor.preparePreview()
            #expect(editor.preview != nil)
            if computed {
                #expect(editor.duckDBARTExpressionsAvailable)
                editor.setTypedARTFunction(.lower, for: "amount")
                #expect(editor.preview != nil && editor.typedARTFunction(for: "amount") == nil)
                editor.setTypedARTFunction(.upper, for: #"part"no"#)
                #expect(editor.preview == nil && editor.draft.authoringVersion == 3)
                editor.setTypedARTFunction(nil, for: #"part"no"#)
                #expect(editor.draft.authoringVersion == nil && editor.draft.indexes?.first?.definition == nil)
                editor.setTypedARTFunction(.lower, for: #"part"no"#)
                editor.setDuckDBARTIndexUnique(false)
                editor.setDuckDBARTIndexUnique(true)
            }
            editor.moveTypedARTColumn(1, by: -1)
            #expect(editor.preview == nil && editor.typedARTColumns == ["amount", #"part"no"#])
            await editor.preparePreview()
            let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "No ordered ART preview"))
            if computed {
                #expect(plan.sql == [#"CREATE UNIQUE INDEX "By""Value" ON "ordered art"."main"."ordered_items" USING ART ("amount", (system.main.lower("part""no")));"#])
                #expect(editor.canSaveDraft && plan.destructive == true)
                #expect(editor.typedARTFunction(for: #"part"no"#) == .lower)
            } else {
                #expect(plan.sql == [#"CREATE UNIQUE INDEX "By""Value" ON "ordered art"."main"."ordered_items" USING ART ("amount", "part""no");"#])
            }
            await editor.apply()
            #expect(decisions == 1 && editor.outcome == nil && editor.preview == plan)
            #expect(latest?.generatedPreview?.contains(DuckDBARTIndexAdmission.typedUniqueRisk) == true)
            if computed {
                #expect(latest?.generatedPreview?.contains(DuckDBARTIndexAdmission.expressionRisk) == true)
                #expect(latest?.assessment.operations.first?.kind == "destructive")
            }
            confirmed = true
            await editor.apply()
            let outcome = try #require(editor.outcome, Comment(rawValue: editor.error ?? "No ordered ART receipt"))
            let observed = try #require(outcome.observed, Comment(rawValue: outcome.refreshError ?? "No observed indexes"))
            #expect(decisions == 2 && outcome.state == "applied")
            #expect(observed.indexes?.map(\.name) == [#"By"Value"#, "by_blob", "z_last"])
            #expect(observed.indexes?.first?.columns == ["amount", #"part"no"#])
            #expect(observed.indexes?.first?.unique == true)
            if computed {
                #expect(observed.indexes?.first?.displayARTTerms == ["amount", #"lower(part"no)"#])
                #expect(observed.indexes?.first?.definition == editor.draft.indexes?.first?.definition)
            }
            #expect(observed.duckDBARTIndexTableIdentity == baseline.duckDBARTIndexTableIdentity)
            await editor.checkExecutionStatus()
            #expect(editor.outcome == outcome && editor.error == nil)
            await workspace.closeTableStructure()

            confirmed = false
            await workspace.openTableStructure(table, create: false, duckDBEdit: .artIndexDrop)
            let removal = try #require(workspace.structureEditor)
            let indexed = try #require(removal.baseline, Comment(rawValue: removal.error ?? "No indexed table"))
            #expect(removal.usesTypedDuckDBART && !removal.canPreview && indexed.indexes == observed.indexes)
            removal.selectTypedARTRemoval("z_last")
            #expect(removal.duckDBARTIndexToRemove == "z_last")
            removal.selectTypedARTRemoval(#"By"Value"#)
            await removal.preparePreview()
            let drop = try #require(removal.preview, Comment(rawValue: removal.error ?? "No ordered ART removal preview"))
            #expect(drop.sql == [#"DROP INDEX "ordered art"."main"."By""Value";"#] && drop.destructive == true)
            await removal.apply()
            #expect(decisions == 3 && removal.outcome == nil && removal.preview == drop)
            #expect(latest?.assessment.operations.first?.kind == "destructive")
            #expect(latest?.generatedPreview?.contains(DuckDBARTIndexAdmission.typedUniqueDropRisk) == true)
            if computed { #expect(latest?.generatedPreview?.contains(DuckDBARTIndexAdmission.expressionDropRisk) == true) }
            confirmed = true
            await removal.apply()
            let removed = try #require(removal.outcome, Comment(rawValue: removal.error ?? "No ordered ART removal receipt"))
            #expect(decisions == 4 && removed.state == "applied" && removed.observed?.indexes == baseline.indexes)
            #expect(removed.observed?.columns == baseline.columns && removed.observed?.keys == baseline.keys)
            await removal.checkExecutionStatus()
            #expect(removal.outcome == removed && removal.error == nil)
            #expect(workspace.services[profile.id]?.sessionId == session)
            await workspace.closeTableStructure()
        } catch {
            await workspace.closeTableStructure()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: original) == originalBytes)
    }
}

extension DuckDBTypedARTIndexTests {
    @Test func computedKeysAreBoundToTypesOrderRisksAndReceipt() throws {
        let fixture = try fixtures(expressions: true)
        #expect(fixture.capability == DuckDBARTIndexAdmission.expressionCapability && fixture.version == 1)
        for (scope, scenario) in [(DuckDBStructureScope.artIndex, fixture.create), (.artIndexDrop, fixture.drop)] {
            let base = scenario.baseline
            let draft = scenario.draft
            #expect(base.valid && scope.admitsLoad(base) && scope.validDraft(draft, for: base))
            #expect(scenario.plan.valid && scope.matchesPlan(scenario.plan, draft, base))
            #expect(scope.observes(scenario.observed, target: base.target, draft: draft, original: base))
            var plan = scenario.plan
            plan.destructive = false
            #expect(!scope.matchesPlan(plan, draft, base))
            plan = scenario.plan
            plan.risks.remove(at: 1)
            #expect(!scope.matchesPlan(plan, draft, base))
            let comparison = try #require(DuckDBInspectionComparison(baseline: base, draft: draft, scope: scope))
            #expect(comparison.planned?.matches(.init(columns: base.columns, keys: base.keys ?? [], indexes: scenario.observed.indexes ?? [])) == true)
        }
        let scenario = fixture.create
        let scope = DuckDBStructureScope.artIndex
        var observed = scenario.observed
        observed.indexes?[0].definition?.terms[1].options?[0].value = "upper"
        #expect(observed.valid)
        #expect(!scope.observes(observed, target: scenario.baseline.target, draft: scenario.draft, original: scenario.baseline))
        observed.indexes?[0].columns.reverse()
        #expect(!observed.valid)
        var plan = scenario.plan
        plan.sql[0] = plan.sql[0].replacingOccurrences(of: "system.main.", with: "")
        #expect(!scope.matchesPlan(plan, scenario.draft, scenario.baseline))
        let revision = String(repeating: "1", count: 64)
        func admitsSaved(_ draft: StructureDraft) throws -> Bool {
            let binding = try #require(DuckDBStructureDraftBinding(scope: scope, revision: revision,
                                                                   baseline: scenario.baseline, draft: draft))
            return binding.admits(target: scenario.baseline.target, draft: draft)
        }
        #expect(try admitsSaved(scenario.draft))
        for bad in ["lower); DROP INDEX by_label; --", "system.main.lower", "reverse", "LOWER", ""] {
            var draft = scenario.draft
            draft.indexes?[0].definition?.terms[1].options?[0].value = bad
            #expect(!scope.validDraft(draft, for: scenario.baseline))
            #expect(try !admitsSaved(draft))
        }
        var draft = scenario.draft
        draft.indexes?[0].definition?.terms[1] = .init(expression: "lower(label)")
        #expect(try !admitsSaved(draft))
        #expect(!scope.validDraft(draft, for: scenario.baseline))
        draft = scenario.draft
        draft.indexes?[0].definition?.terms[1].options?[0].value = "year"
        #expect(!scope.validDraft(draft, for: scenario.baseline))
        var temporal = scenario.baseline
        temporal.columns[2].nativeType = "TIMESTAMP_NS"
        #expect(scope.validDraft(draft, for: temporal))
        temporal.columns[2].nativeType = "TIMESTAMP WITH TIME ZONE"
        #expect(!scope.validDraft(draft, for: temporal))
        draft = scenario.draft
        draft.indexes?[0].definition?.terms[0].descending = false
        #expect(try !admitsSaved(draft))
        draft = scenario.draft
        draft.indexes?[0].definition?.predicate = "true"
        #expect(try !admitsSaved(draft))
    }

    @Test func missingExpressionCapabilityDisablesImportedAndEditedFunctions() async throws {
        let scenario = try fixtures(expressions: true).create
        let directory = repository.appendingPathComponent("build/duckdb-art-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("identity.duckdb")
        try Data("local identity".utf8).write(to: file)
        let profile = SavedConnection(name: "ART compatibility", settings: .init(host: "", port: 0, database: "", user: "",
            password: "", sslMode: "disable", engine: .duckdb, policy: .init(environment: .development),
            duckdb: .init(path: file.path, reviewedWrites: true)))
        var commands: [String] = []
        let model = TableStructureEditorModel(profile: profile, schema: "main", table: scenario.baseline.target.table,
            create: false, duckDBScope: .artIndex, connect: { "owner" }, send: { command in
                commands.append(command.type)
                var result = BackendMessage(type: "structure.load.result", requestId: command.requestId,
                                            sessionId: command.sessionId, queryId: command.queryId)
                result.structure = .init(baseline: scenario.baseline)
                return result
            }, authorize: { _, _, _ in nil }, bindingIsCurrent: { true }, changed: { _ in })
        await model.load()
        #expect(!model.duckDBARTExpressionsAvailable)
        model.setDuckDBARTIndexName("plain")
        model.setTypedARTColumn("label", selected: true)
        model.setTypedARTFunction(.lower, for: "label")
        #expect(model.canPreview && model.typedARTFunction(for: "label") == nil)
        model.draft = scenario.draft
        #expect(!model.canPreview)
        await model.preparePreview()
        #expect(commands == ["structure.load"] && model.preview == nil)
    }
}
