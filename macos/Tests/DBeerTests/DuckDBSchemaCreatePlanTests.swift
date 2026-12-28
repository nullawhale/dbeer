import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBSchemaCreatePlanTests {
    private var root: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func profile(_ url: URL, managed: Bool = false) -> SavedConnection {
        SavedConnection(name: "Plan " + url.lastPathComponent, settings: .init(host: "", port: 0, database: "", user: "",
            password: "", sslMode: "disable", engine: .duckdb, policy: .init(readOnly: !managed),
            duckdb: .init(path: url.path, reviewedWrites: managed)))
    }

    @Test func typedCreatesRequireExactSQLAndEveryDeclaredParent() throws {
        struct Fixture: Decodable { let capability: String; let plan: SynchronizationSQLPlan }
        let url = root.appendingPathComponent("protocol/fixtures/duckdb-schema-create-plan-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let plan = fixture.plan
        try #require(fixture.capability == DuckDBSchemaComparisonAdmission.planCapability && plan.valid)
        #expect(plan.singleDuckDBCreate([plan.steps[0].id])?.target.table == "parent")
        #expect(plan.singleDuckDBCreate([plan.steps[1].id]) == nil)
        #expect(plan.singleDuckDBCreate(Set(plan.steps.map(\.id))) == nil)
        #expect(plan.selectionError(["make-child"]) != nil)
        #expect(plan.selectionError(["make-parent", "make-child"]) == nil)
        var wrong = plan
        wrong.steps[1].sql += " DROP TABLE parent;"
        #expect(!wrong.valid)
        #expect(wrong.singleDuckDBCreate([plan.steps[0].id]) == nil)
        wrong = plan
        wrong.steps[1].dependsOn = []
        wrong.steps[1].duckDBCreate?.after = []
        #expect(!wrong.valid)
        wrong = plan
        wrong.steps[1].duckDBCreate?.target.table = "replacement"
        #expect(!wrong.valid)
        wrong = plan
        wrong.steps[0].duckDBCreate = nil
        #expect(!wrong.valid)
        wrong = plan
        wrong.kind = "data"
        #expect(!wrong.valid)
        wrong = plan
        wrong.engine = "postgresql"
        #expect(!wrong.valid)
        let migration = StructureMigrationDraft(version: 1, objects: plan.steps.compactMap(\.duckDBCreate), repairs: [])
        let file = try MigrationDraftDocument(draft: migration).encoded()
        #expect(try MigrationDraftDocument.decode(file).draft == migration)
        #expect(!file.contains("CREATE TABLE") && !file.contains("modelDigest") && !file.contains("allowDestructive"))
    }

    @Test(arguments: ["wrong target", "wrong profile", "source", "target", "source WAL", "target WAL",
                      "source during approval", "target during approval", "edited before preview", "altered preview"])
    func singleCreateDeclinesDriftThroughFinalConfirmation(_ scenario: String) async throws {
        struct Plan: Decodable { let plan: SynchronizationSQLPlan }
        struct Review: Decodable {
            var baseline: StructureBaseline
            var plan: StructurePlan
        }
        let fixtures = root.appendingPathComponent("protocol/fixtures")
        let plan = try JSONDecoder().decode(Plan.self, from: Data(contentsOf: fixtures.appendingPathComponent("duckdb-schema-create-plan-v1.json"))).plan
        var review = try JSONDecoder().decode(Review.self, from: Data(contentsOf: fixtures.appendingPathComponent("duckdb-reviewed-structure-create-v1.json")))
        let dir = root.appendingPathComponent("build/duckdb-schema-plans/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let source = dir.appendingPathComponent("source.duckdb")
        let target = dir.appendingPathComponent("target.duckdb")
        for file in [source, target] { try Data("fixture".utf8).write(to: file) }
        let left = profile(source), right = profile(target)
        let binding = try #require(DuckDBSchemaPlanBinding(source: left, bundle: nil, target: right))
        let item = try #require(DuckDBComparedTable(plan: plan, selection: [plan.steps[0].id], source: left,
                                                   bundle: nil, target: right, binding: binding))
        #expect(!item.matchesManagedTarget(right) && !item.matchesManagedTarget(profile(source, managed: true)))
        let managed = profile(scenario == "wrong target" ? source : target, managed: true)
        let object = item.object
        review.baseline.target = object.target
        review.plan.target = object.target
        let statement = try #require(DuckDBStructureCreateAdmission.statement(object.draft, target: object.target,
            catalog: review.baseline.duckDBCatalog, supportsTypedCreate: true))
        review.plan.sql = [statement + (scenario == "altered preview" ? "\nSELECT 1;" : "")]
        review.plan.risks = [DuckDBStructureCreateAdmission.risk(object.draft)]
        var calls: [String] = []
        func replaceInput() throws {
            let file = scenario.hasPrefix("source") ? source : target
            let destination = scenario.hasSuffix("WAL") ? URL(fileURLWithPath: file.path + ".wal") : file
            try Data("fixture".utf8).write(to: destination, options: .atomic)
        }
        let editor = TableStructureEditorModel(profile: managed, schema: "main", table: "", create: true,
            duckDBScope: .table, supportsTypedDuckDBCreate: { true },
            connect: { calls.append("connect"); return "owner" }, send: { command in
                calls.append(command.type)
                var response = BackendMessage(type: command.type + ".result", requestId: command.requestId,
                    sessionId: command.sessionId, queryId: command.queryId)
                switch command.type {
                case "structure.load": response.structure = .init(baseline: review.baseline)
                case "structure.preview": response.structure = .init(plan: review.plan)
                default: throw BackendRequestError.invalidCommand
                }
                return response
            }, authorize: { _, _, _ in
                calls.append("authorize")
                if scenario.hasSuffix("during approval") { try replaceInput() }
                return "fresh"
            }, bindingIsCurrent: { true }, confirmPlan: { _, _ in true }, changed: { _ in })
        if ["source", "target"].contains(scenario) { try replaceInput() }
        await editor.loadComparedTable(item, profilesCurrent: { scenario != "wrong profile" })
        if ["wrong target", "wrong profile", "source", "target"].contains(scenario) {
            #expect(calls.isEmpty && editor.baseline == nil && !editor.canApply)
            return
        }
        try #require(editor.canPreview && editor.draft == object.draft && !editor.canOpenDraft && !editor.canSaveDraft)
        if scenario.hasSuffix("WAL") { try replaceInput() }
        if scenario == "edited before preview" { editor.draft.columns[0].name = "changed" }
        await editor.preparePreview()
        if scenario.hasSuffix("during approval") {
            try #require(editor.canApply)
            await editor.apply()
            #expect(calls.last == "authorize" && editor.error != nil)
        }
        #expect(editor.preview == nil && !editor.canApply && editor.outcome == nil && !calls.contains("structure.apply"))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_SCHEMA_PLAN_SOURCE"] != nil),
          arguments: ["live", "bundle", "changed source", "changed target", "changed bundle", "review live", "review bundle", "stale bundle"])
    func compareAndSaveRequiresCurrentReadOnlyInputs(_ scenario: String) async throws {
        let environment = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let directory = root.appendingPathComponent("build/duckdb-schema-plans/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let source = directory.appendingPathComponent("source.duckdb")
        let target = directory.appendingPathComponent("target.duckdb")
        let bundle = directory.appendingPathComponent("schema")
        let migration = directory.appendingPathComponent("create.dbeermigration")
        let sqlURL = directory.appendingPathComponent("plan.sql")
        for (key, destination) in [("SOURCE", source), ("TARGET", target)] {
            let path = try #require(environment["DBEER_TEST_DUCKDB_SCHEMA_PLAN_" + key])
            try FileManager.default.copyItem(at: URL(fileURLWithPath: path), to: destination)
        }
        let before = try [source, target].map { try Data(contentsOf: $0) }
        let left = profile(source), right = profile(target)
        let model = SchemaBundleModel(profile: left, resolve: { profile, _ in profile.settings(password: "") },
            factory: { owner in SchemaBundleHelperBackend(owner: owner, client: BackendClient(executableURL: helper)) })
        var opened: [String] = []
        var prepared: DuckDBComparedTable?
        let comparison = SchemaComparisonModel(profiles: [left, right], resolve: { $0.settings(password: "") },
            openPlan: { sql, profile in
                guard profile.id == right.id, profile.policy.readOnly else { return false }
                opened.append(sql)
                return true
            }, prepareTable: { prepared = $0; return true },
            ownedFactory: { owner in SchemaComparisonHelperBackend(owner: owner, client: BackendClient(executableURL: helper)) })
        do {
            if scenario.hasSuffix("bundle") {
                await model.start()
                let deadline = ContinuousClock.now.advanced(by: .seconds(10))
                while model.isWorking, ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(20)) }
                await model.export(to: bundle)
                try #require(model.exported, Comment(rawValue: model.error ?? "Export failed"))
                await comparison.inspectBundle(at: bundle, target: false)
                try #require(comparison.sourceBundle?.complete == true)
            } else {
                comparison.sourceID = left.id
            }
            comparison.targetID = right.id
            comparison.mappings.schemas = [.init(source: "main", target: "main")]
            try #require(comparison.canStart)
            await comparison.start()
            let deadline = ContinuousClock.now.advanced(by: .seconds(10))
            while comparison.isWorking, ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(20)) }
            let summary = try #require(comparison.summary, Comment(rawValue: comparison.error ?? "Comparison failed"))
            try #require(summary.admitsDuckDBPlan && comparison.canGeneratePlan)
            var incomplete = summary
            incomplete.complete = false
            #expect(!incomplete.admitsDuckDBPlan)
            comparison.mappings.schemas[0].target = "other"
            #expect(!comparison.canGeneratePlan)
            comparison.mappings = summary.mappings
            await comparison.generatePlan()
            let draft = try #require(comparison.planDraft, Comment(rawValue: comparison.error ?? "Plan failed"))
            let sql = try #require(draft.sql)
            let intent = try #require(draft.duckDBMigration)
            try #require(intent.draft.objects.count == 3 && draft.plan.modelDigest == summary.modelDigest)
            #expect(draft.plan.steps.filter(\.manual).count == 1 && !sql.contains("DROP TABLE"))
            let parent = try #require(intent.draft.objects.first { $0.target.table == "zparent" })
            let child = try #require(intent.draft.objects.first { $0.target.table == "achild" })
            #expect(child.after == [parent.id] && opened.isEmpty)
            draft.selected.remove(parent.id)
            #expect(draft.duckDBMigration == nil && draft.sql == nil && !draft.canOpenInEditor)
            draft.selected.insert(parent.id)
            if scenario.hasPrefix("review") || scenario == "stale bundle" {
                draft.selected = [child.id]
                draft.prepareDuckDBTable()
                #expect(prepared == nil && draft.preparedTable == nil)
                draft.selected = [parent.id]
                draft.prepareDuckDBTable()
                #expect(prepared?.object == parent && prepared?.modelDigest == summary.modelDigest)
                #expect(draft.preparedTable == parent.target.table && opened.isEmpty && !draft.saved)
            } else if scenario.hasPrefix("changed") {
                let input = scenario == "changed bundle" ? bundle.appendingPathComponent("capture.json") :
                    (scenario == "changed source" ? source : target)
                try Data(contentsOf: input).write(to: input, options: .atomic)
                draft.saveMigration(to: migration, expectedDocument: intent)
                draft.save(to: sqlURL, expectedSQL: sql)
                #expect(!draft.openInEditor() && opened.isEmpty && !draft.saved && draft.error != nil)
                #expect(!FileManager.default.fileExists(atPath: sqlURL.path) && !FileManager.default.fileExists(atPath: migration.path))
                await comparison.generatePlan()
                #expect(comparison.planDraft == nil && !comparison.canGeneratePlan && comparison.error != nil)
            } else {
                draft.save(to: sqlURL, expectedSQL: sql)
                #expect(try String(contentsOf: sqlURL, encoding: .utf8) == sql)
                draft.saveMigration(to: migration, expectedDocument: intent)
                let portable = try String(contentsOf: migration, encoding: .utf8)
                #expect(try MigrationDraftDocument.decode(portable) == intent)
                #expect(!portable.contains(directory.path) && !portable.contains("CREATE TABLE") && !portable.contains("modelDigest"))
                var connected = false
                let composer = MigrationComposerModel(profile: profile(target, managed: true), initialTarget: parent.target,
                    connect: { connected = true; throw BackendRequestError.invalidCommand },
                    send: { _ in throw BackendRequestError.invalidCommand }, authorize: { _, _, _ in nil },
                    bindingIsCurrent: { true }, supportsTypedDuckDBCreate: { true }, supportsDuckDBCreateGroup: { true },
                    supportsDuckDBMigrationAfter: { true })
                await composer.openDraft(from: migration, expected: composer.portableDraft)
                #expect(composer.canPreview && !composer.canApply && composer.draft == intent.draft && !connected)
                #expect(draft.openInEditor() && opened == [sql] && !draft.isValid)
            }
            let after = try [source, target].map { try Data(contentsOf: $0) }
            #expect(after == before)
        } catch {
            await comparison.close()
            await model.close()
            throw error
        }
        await comparison.close()
        await model.close()
        if scenario.hasPrefix("review") || scenario == "stale bundle" {
            let item = try #require(prepared)
            if scenario == "stale bundle" {
                let capture = bundle.appendingPathComponent("capture.json")
                try Data(contentsOf: capture).write(to: capture, options: .atomic)
            }
            try await reviewSingleTable(item, helper: helper, managed: profile(target, managed: true), stale: scenario == "stale bundle")
            #expect(try Data(contentsOf: source) == before[0])
        }
    }

    private func reviewSingleTable(_ item: DuckDBComparedTable, helper: URL, managed: SavedConnection, stale: Bool) async throws {
        var approve = false
        var confirmations: [OperationConfirmation] = []
        let profiles = [item.source, item.target, managed].compactMap { $0 }
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: profiles, selectedConnectionId: managed.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false, closeDecision: { _ in .discard },
            executionDecision: { confirmations.append($0); return approve }, helperFactory: { BackendClient(executableURL: helper) })
        let node = CatalogNode(profileID: managed.id, name: "main", kind: .schema, schema: "main")
        await workspace.start()
        do {
            workspace.pendingDuckDBTable = item
            #expect(workspace.comparedDuckDBTable(for: node) == nil && workspace.structureEditor == nil)
            await workspace.connectProfile(managed.id)
            try #require(workspace.comparedDuckDBTable(for: node)?.id == item.id)
            await workspace.reviewComparedDuckDBTable(node, expectedID: UUID())
            #expect(workspace.structureEditor == nil && workspace.pendingDuckDBTable?.id == item.id)
            await workspace.reviewComparedDuckDBTable(node, expectedID: item.id)
            let editor = try #require(workspace.structureEditor)
            #expect(editor.preview == nil && !editor.canApply && workspace.pendingDuckDBTable == nil)
            if stale {
                #expect(!editor.canPreview && editor.baseline == nil && editor.error != nil && confirmations.isEmpty)
            } else {
                try #require(editor.canPreview && editor.draft == item.object.draft, Comment(rawValue: editor.error ?? "Draft unavailable"))
                await editor.preparePreview()
                let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "No preview"))
                await editor.apply()
                try #require(confirmations.count == 1 && editor.outcome == nil && editor.canApply)
                approve = true
                await editor.apply()
                let receipt = try #require(editor.outcome, Comment(rawValue: editor.error ?? "No result"))
                #expect(receipt.state == "applied" && receipt.planId == plan.id && receipt.observed?.target.table == item.object.target.table)
                #expect(editor.outcomeReview?.duckDBEvidence?.valid == true && !editor.canApply)
                await editor.checkExecutionStatus()
                #expect(editor.outcome == receipt && editor.error == nil)
                await editor.apply()
                #expect(editor.outcome == receipt)
            }
            await workspace.closeTableStructure()
        } catch {
            await workspace.closeTableStructure()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }
}
