import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBStructureInspectionTests {
    private struct Wire: Decodable {
        let capability: String
        let metadataCapability: String
        let metadata: DuckDBInspectionResult
        let viewsCapability: String
        let views: DuckDBInspectionResult
        let command: BackendCommand
        let reply: BackendMessage
    }
    private struct Group: Decodable {
        let plan: StructureMigrationPlan
        let outcome: StructureMigrationOutcome
        let unknown: StructureMigrationOutcome
    }
    private var root: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func directory() throws -> URL {
        let directory = root.appendingPathComponent("build/duckdb-inspection/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        return directory
    }

    private func profile(_ database: URL) -> SavedConnection {
        SavedConnection(name: "Private profile", settings: .init(host: "", port: 0, database: "", user: "", password: "",
            sslMode: "disable", engine: .duckdb, policy: .init(environment: .development),
            duckdb: .init(path: database.path, reviewedWrites: true)))
    }

    @Test func inspectionHasOnlyTheExactOrderedObservation() throws {
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-structure-inspection-v1.json"))
        let wire = try JSONDecoder().decode(Wire.self, from: data)
        #expect(wire.capability == DuckDBInspection.capability && wire.command.structure?.valid(for: wire.command.type) == true)
        let reply = try #require(wire.reply.structure?.migration)
        try MigrationTransportAdmission.validate(reply, command: wire.command)
        let observation = try #require(reply.duckDBInspection)
        let r = observation.request
        #expect(!observation.matches(.init(planId: r.planId, executionId: r.executionId, device: r.device,
                                          inode: r.inode, tables: Array(r.tables.reversed()))))
        #expect(!DuckDBInspection(planId: "p", executionId: "e", device: "01", inode: "2", tables: ["A"]).valid)
        #expect(!DuckDBInspection(planId: "p", executionId: "e", device: "1", inode: "2", tables: ["A", "a"]).valid)
        #expect(!DuckDBInspectedObject(name: "first", state: "absent", definition: observation.objects[0].definition).valid)
        #expect(!DuckDBInspectedObject(name: "first", state: "applied", definition: nil).valid)
        var wrong = wire.command
        wrong.structure?.migration?.duckDBInspection = nil
        #expect(throws: BackendTransportError.self) { try MigrationTransportAdmission.validate(reply, command: wrong) }
        #expect(!reply.valid(for: "structure.migration.status.result"))
    }

    @Test func reportsPreserveCommentsBothRenameNamesAndPlannedAbsence() throws {
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-structure-inspection-v1.json"))
        let wire = try JSONDecoder().decode(Wire.self, from: data)
        #expect(wire.metadataCapability == DuckDBReconstructionAdmission.metadataCapability)
        let current = wire.metadata
        var legacy = current.request
        legacy.includeMetadata = nil
        #expect(!DuckDBInspectionResult(request: legacy, objects: current.objects).matches(legacy))
        let definition = try #require(current.objects.last?.definition)
        var different = definition
        different.duckDBComments = .init(table: "Inventory", columns: [nil, nil])
        #expect(!definition.matches(different))
        different.duckDBComments = .init(table: "Inventory", columns: [nil])
        #expect(!different.valid(table: "renamed"))
        let digest = String(repeating: "a", count: 64)
        var base = StructureBaseline(id: String(repeating: "b", count: 48),
            target: .init(schema: "main", table: "original", create: false), engine: "duckdb", fingerprint: digest,
            columns: definition.columns, limitations: [DuckDBTableActions.limitation, "Reviewed 1 row."],
            keys: definition.keys, indexes: [], dependencyProof: false, duckDBCatalog: "fixture",
            duckDBReconstructionTableIdentity: digest, duckDBComments: definition.duckDBComments)
        let unknown = StructureOutcome(executionId: current.request.executionId, planId: current.request.planId,
            state: "outcomeUnknown", steps: [.init(state: "unknown")])
        for draft in [DuckDBTableActions.drop, DuckDBTableActions.rename("renamed")] {
            let shape = try #require(DuckDBInspectionComparison(baseline: base, draft: draft, scope: .tableActions))
            let report = try #require(DuckDBStructureEvidence(owner: digest, operation: DuckDBStructureScope.tableActions.rawValue,
                digest: digest, comparison: shape, outcome: unknown))
            let restored = try DuckDBStructureEvidence.decode(report.encoded())
            #expect(restored == report && restored.comparison.needsMetadata)
            #expect(restored.comparisons.map(\.table) == (draft.dropTable ? ["original"] : current.request.tables))
            #expect(restored.comparison.label(for: current.objects[0]) == "Absent, as planned")
            if !draft.dropTable {
                #expect(restored.comparisons.last?.label(for: current.objects[1]) == "Matches the planned definition")
            }
            #expect(restored.outcome.state == "outcomeUnknown" && !restored.outcome.droppedTarget)
            let receipt = StructureOutcome(executionId: unknown.executionId, planId: unknown.planId,
                state: "applied", steps: [.init(state: "applied")], droppedTarget: draft.dropTable)
            let resolved = try #require(restored.replacingOutcome(receipt))
            #expect(try DuckDBStructureEvidence.decode(resolved.encoded()).outcome == receipt)
            #expect(DuckDBStructureEvidence(owner: digest, operation: DuckDBStructureScope.reconstruction.rawValue,
                digest: digest, comparison: shape, outcome: unknown) == nil)
        }
        base.limitations = [DuckDBReconstructionAdmission.limitation]
        let reorder = DuckDBReconstructionAdmission.draft(columnOrder: ["memo", "id"])
        let result = try #require(DuckDBInspectionComparison(baseline: base, draft: reorder, scope: .reconstruction))
        #expect(result.planned?.duckDBComments == DuckDBTableComments(table: "Inventory", columns: ["", nil]))
    }

    @Test func projectedViewsBindDraftAndReceiptAcrossOwners() throws {
        struct Source: Decodable {
            let baseline: StructureBaseline
            let draft: StructureDraft
        }
        let fixtures = root.appendingPathComponent("protocol/fixtures")
        let wire = try JSONDecoder().decode(Wire.self, from: Data(contentsOf: fixtures.appendingPathComponent("duckdb-structure-inspection-v1.json")))
        let source = try JSONDecoder().decode(Source.self, from: Data(contentsOf: fixtures.appendingPathComponent("duckdb-reconstruction-views-v1.json")))
        let request = wire.views.request
        let observed = try #require(wire.views.objects.first)
        let projection = try #require(observed.definition?.duckDBViews?.first)
        #expect(wire.viewsCapability == DuckDBInspection.viewsCapability && request.includeViews == true && request.valid)
        let scope = DuckDBStructureScope.reconstruction
        let shape = try #require(DuckDBInspectionComparison(baseline: source.baseline, draft: source.draft, scope: scope))
        let digest = String(repeating: "f", count: 64)
        let unknown = StructureOutcome(executionId: request.executionId, planId: request.planId,
            state: "outcomeUnknown", steps: [.init(state: "unknown")])
        let report = try #require(DuckDBStructureEvidence(owner: digest, operation: scope.rawValue,
            digest: digest, comparison: shape, outcome: unknown))
        let saved = try report.encoded()
        #expect(saved.contains("\"version\":3") && !saved.contains("SELECT") && !saved.contains("allowDestructive"))
        let restored = try DuckDBStructureEvidence.decode(saved)
        #expect(restored == report && restored.comparison.needsViews && restored.comparison.needsMetadata)
        #expect(restored.comparison.label(for: observed) == "Matches the planned definition")
        #expect(restored.outcome.state == "outcomeUnknown")
        #expect(DuckDBStructureEvidence(owner: digest, operation: DuckDBStructureScope.artIndex.rawValue,
            digest: digest, comparison: shape, outcome: unknown) == nil)
        #expect(throws: (any Error).self) { try DuckDBStructureEvidence.decode(saved.replacingOccurrences(of: "id_view", with: "changed")) }
        var old = request
        old.includeViews = nil
        #expect(!DuckDBInspectionResult(request: old, objects: [observed]).matches(old))
        var wrong = request
        wrong.includeMetadata = nil
        #expect(!wrong.valid)
        wrong = request
        wrong.includeViews = false
        #expect(!wrong.valid)
        var definition = try #require(observed.definition)
        definition.duckDBViews = nil
        let missing = DuckDBInspectedObject(name: observed.name, state: "table", definition: definition)
        #expect(!DuckDBInspectionResult(request: request, objects: [missing]).matches(request))
        let changed = DuckDBReconstructionView(name: projection.name, table: projection.table, columns: projection.columns, definitionDigest: digest)
        for inventory in [[], [changed]] {
            definition.duckDBViews = inventory
            let current = DuckDBInspectedObject(name: observed.name, state: "table", definition: definition)
            #expect(DuckDBInspectionResult(request: request, objects: [current]).matches(request))
            #expect(restored.comparison.label(for: current) == "Definition differs")
        }
        definition.duckDBViews = [projection, projection]
        #expect(!definition.valid(table: observed.name))

        let dir = try directory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let file = dir.appendingPathComponent("database.duckdb")
        try Data("fixture".utf8).write(to: file)
        let selected = profile(file)
        let revision = try #require(DuckDBStructureDraftBinding.fileRevision(selected))
        let binding = try #require(DuckDBStructureDraftBinding(scope: scope, revision: revision, baseline: source.baseline, draft: source.draft))
        let document = StructureDraftDocument(engine: .duckdb, target: source.baseline.target, draft: source.draft, duckDBBinding: binding)
        var reloaded = source.baseline
        reloaded.duckDBReconstructionTableIdentity = digest
        reloaded.fingerprint = digest
        try binding.verify(scope, profile: selected, document: document, baseline: reloaded, supportsTypedCreate: true)
        let alternatives: [[DuckDBReconstructionView]?] = [[changed], nil]
        for views in alternatives {
            reloaded.duckDBViews = views
            #expect(throws: StructureDraftFileError.self) {
                try binding.verify(scope, profile: selected, document: document, baseline: reloaded, supportsTypedCreate: true)
            }
        }
    }

    @Test func retainedReceiptsDeduplicateOnlyForTheOriginalProfileAndPlan() throws {
        struct Append: Decodable {
            let plan: StructurePlan
            let preview: BackendCommand
            let outcome: StructureOutcome
            let unknown: StructureOutcome
        }
        let directory = root.appendingPathComponent("protocol/fixtures")
        let group = try JSONDecoder().decode(Group.self, from: Data(contentsOf: directory.appendingPathComponent("duckdb-atomic-create-migration-v1.json")))
        let append = try JSONDecoder().decode(Append.self, from: Data(contentsOf: directory.appendingPathComponent("duckdb-reviewed-column-append-v1.json")))
        let draft = try #require(append.preview.structure?.draft)
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(),
            credentialStore: MemoryConnectionCredentialStore(), automaticallyWatchFiles: false)
        let first = UUID(), second = UUID()
        for id in [first, second, first] {
            workspace.recordMigrationOutcome(id, report: .init(plan: group.plan, outcome: group.unknown))
            workspace.recordStructureOutcome(id, schema: "main", table: append.plan.target.table,
                review: .init(outcome: append.unknown, plan: append.plan, draft: draft))
        }
        var changedGroup = group.plan
        changedGroup.id = "different-plan"
        workspace.recordMigrationOutcome(first, report: .init(plan: changedGroup, outcome: group.outcome))
        var changed = append.plan
        changed.id = "different-plan"
        workspace.recordStructureOutcome(first, schema: "main", table: append.plan.target.table,
            review: .init(outcome: append.outcome, plan: changed, draft: draft))
        #expect(workspace.migrationOutcomeReports.map(\.profileID) == [first, second])
        #expect(workspace.structureOutcomeReports.map(\.profileID) == [first, second])
        #expect(workspace.migrationOutcomeReports.allSatisfy { $0.report.outcome == group.unknown })
        #expect(workspace.structureOutcomeReports.allSatisfy { $0.outcome == append.unknown })
        workspace.recordMigrationOutcome(first, report: .init(plan: group.plan, outcome: group.outcome))
        workspace.recordStructureOutcome(first, schema: "main", table: append.plan.target.table,
            review: .init(outcome: append.outcome, plan: append.plan, draft: draft))
        #expect(workspace.migrationOutcomeReports.map(\.report.outcome.state) == ["applied", "outcomeUnknown"])
        #expect(workspace.structureOutcomeReports.map(\.outcome.state) == ["applied", "outcomeUnknown"])
    }

    @Test(arguments: ["retained", "closed", "retirement-failed", "wrong-profile", "replaced"])
    func lostReplyCannotBeRecoveredFromMatchingDefinitions(_ scenario: String) async throws {
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-atomic-create-migration-v1.json"))
        let group = try JSONDecoder().decode(Group.self, from: data)
        let dir = try directory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let file = dir.appendingPathComponent("local.duckdb")
        let url = dir.appendingPathComponent("local.dbeermigrationreport")
        try Data("file".utf8).write(to: file)
        let profile = profile(file)
        var commands: [String] = []
        var execution = group.outcome
        var ownerCount = 0
        var closed = false
        var statusReplies = 0
        var changes: [MigrationExecutionDocument] = []
        func make(_ selected: SavedConnection) -> MigrationComposerModel {
            MigrationComposerModel(profile: selected, initialTarget: .init(schema: "main", table: "", create: true), connect: {
                ownerCount += 1
                return "owner-\(ownerCount)"
            }, send: { command in
                commands.append(command.type)
                var result = BackendMessage(type: command.type + ".result", requestId: command.requestId,
                                            sessionId: command.sessionId, queryId: command.queryId)
                result.connected = true
                result.transactionStatus = .idle
                switch command.type {
                case "structure.migration.preview":
                    result.structure = .init(migration: .init(plan: group.plan, draft: group.plan.draft))
                case "structure.migration.apply":
                    execution.executionId = try #require(command.structure?.migration?.apply?.executionId)
                    throw BackendTransportError(.invalidMessage, outcomeUnknown: true)
                case "structure.migration.status":
                    statusReplies += 1
                    var receipt = statusReplies == 1 ? execution : group.unknown
                    receipt.executionId = execution.executionId
                    result.structure = .init(migration: .init(draft: group.plan.draft, outcome: receipt))
                case "structure.migration.reconcile":
                    let request = try #require(command.structure?.migration?.duckDBInspection)
                    let document = try #require(changes.first)
                    let comparisons = try #require(document.comparisons)
                    let objects = comparisons.map { DuckDBInspectedObject(name: $0.table, state: "table", definition: $0.planned) }
                    result.structure = .init(migration: .init(duckDBInspection: .init(request: request, objects: objects)))
                default: throw BackendTransportError(.notReady)
                }
                return result
            }, authorize: { _, _, _ in "grant" }, bindingIsCurrent: { true }, helperIsClosed: { closed },
            changed: { changes.append($0) })
        }
        let composer = make(profile)
        composer.draft = group.plan.draft
        await composer.preparePreview()
        try #require(composer.canApply, Comment(rawValue: composer.error ?? "No preview"))
        await composer.apply()
        let report = try #require(composer.report)
        try #require(report.valid && report.version == 2 && report.outcome.state == "outcomeUnknown")
        #expect(composer.exportablePlan == nil)
        let saved = try report.encoded()
        #expect(!saved.contains(file.path) && !saved.contains(profile.id.uuidString) && !saved.contains("grant"))
        #expect(throws: (any Error).self) { try MigrationExecutionDocument.decode(saved.replacingOccurrences(of: report.id, with: "changed")) }
        await composer.saveReport(to: url, expected: report, version: nil)
        await composer.openReport(from: url)
        #expect(composer.history.isEmpty)
        if scenario == "retained" {
            await composer.checkStatus()
            #expect(composer.report?.outcome == execution && composer.report?.valid == true)
            await composer.checkStatus()
            #expect(composer.error != nil && composer.report?.outcome == execution)
        } else if scenario == "retirement-failed" {
            await composer.inspect(report)
            #expect(composer.error != nil && composer.canCheckStatus && ownerCount == 1)
        } else if scenario == "closed" {
            closed = true
            await composer.inspect(report)
            #expect(composer.duckDBInspection?.objects.count == 2 && ownerCount == 2)
            #expect(!composer.canCheckStatus && composer.report == report && changes == [report])
        } else {
            if scenario == "replaced" { try Data("file".utf8).write(to: file, options: .atomic) }
            let reopened = make(scenario == "wrong-profile" ? self.profile(file) : profile)
            await reopened.openReport(from: url)
            try #require(reopened.history == [report])
            await reopened.inspect(report)
            #expect(reopened.error != nil && reopened.duckDBInspection == nil && ownerCount == 1)
        }
        #expect(commands.filter { $0 == "structure.migration.apply" }.count == 1)
        #expect(!composer.canApply && !composer.canPreview && composer.reconciliationRequired)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_STRUCTURE_CREATE"] == "1"),
          arguments: ["retained", "lost"])
    func freshHelperInspectsStandaloneEvidenceWithoutReplay(_ scenario: String) async throws {
        let environment = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_WRITE_PATH"]))
        let dir = try directory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let file = dir.appendingPathComponent("private.duckdb")
        let url = dir.appendingPathComponent("report.dbeerstructurereport")
        try FileManager.default.copyItem(at: seed, to: file)
        let profile = profile(file)
        var commands: [String] = []
        for reopening in [false, true] {
            let client = BackendClient(executableURL: helper)
            let editor = TableStructureEditorModel(profile: profile, schema: "main", table: "managed_rows", create: false,
                duckDBScope: .columnAppend, connect: {
                    var settings = profile.settings(password: "")
                    settings.sessionPurpose = DuckDBStructureScope.columnAppend.rawValue
                    let response = try await client.request(.connect(settings))
                    return try #require(response.sessionId)
                }, send: { command in
                    commands.append(command.type)
                    let result = try await client.request(command)
                    if command.type == "structure.apply" { throw BackendTransportError(.invalidMessage, outcomeUnknown: true) }
                    return result
                }, authorize: { action, _, session in
                    let assessment = try await client.request(.assess(sessionId: session, operations: [.init(type: "structure.apply", structure: action)]))
                    return assessment.assessment?.authorization
                }, bindingIsCurrent: { true }, confirmPlan: { _, _ in true }, changed: { _ in })
            do {
                if reopening {
                    await editor.openDuckDBReport(from: url)
                    try #require(editor.duckDBReports.count == 1, Comment(rawValue: editor.error ?? "Missing evidence"))
                    #expect(editor.baseline == nil && editor.preview == nil && !editor.canApply && !editor.canCheckExecutionStatus)
                }
                try await client.start()
                if !reopening {
                    await editor.load()
                    editor.draft = DuckDBColumnAppendAdmission.draft(name: "price", type: .init(kind: "numeric", precision: 18, scale: 2))
                    await editor.preparePreview()
                    try #require(editor.canApply, Comment(rawValue: editor.error ?? "Missing preview"))
                    await editor.apply()
                    try #require(editor.outcome?.state == "outcomeUnknown")
                    if scenario == "retained" {
                        await editor.checkExecutionStatus()
                        try #require(editor.outcome?.state == "applied", Comment(rawValue: editor.error ?? "Missing retained status"))
                    }
                    let report = try #require(editor.duckDBReports.first)
                    await editor.saveDuckDBReport(to: url, expected: report, version: nil)
                    let saved = try String(contentsOf: url, encoding: .utf8)
                    for key in ["password", "sessionId", "authorization", "allowDestructive", "ALTER TABLE", file.path, profile.id.uuidString] {
                        #expect(!saved.contains(key))
                    }
                    #expect(throws: (any Error).self) { try DuckDBStructureEvidence.decode(saved.replacingOccurrences(of: "price", with: "wrong")) }
                } else {
                    let report = try #require(editor.duckDBReports.first)
                    let before = commands.count
                    await editor.inspectDuckDB(report)
                    let snapshot = try #require(editor.duckDBInspection, Comment(rawValue: editor.error ?? "Missing inspection"))
                    #expect(commands.dropFirst(before).elementsEqual(["structure.migration.reconcile"]))
                    #expect(report.comparison.planned?.matches(snapshot.objects.first?.definition) == true)
                    #expect(report.outcome.state == (scenario == "retained" ? "applied" : "outcomeUnknown"))
                    #expect(editor.duckDBReports == [report] && editor.outcome == nil && editor.preview == nil)
                }
                try #require(await editor.close())
            } catch {
                _ = await client.shutdown()
                throw error
            }
            _ = await client.shutdown()
        }
        #expect(commands.filter { $0 == "structure.apply" }.count == 1)
    }
}
