import Foundation
import Testing
@testable import DBeer

struct DuckDBTuningInspectTests {
    private struct Fixture: Decodable {
        let version: Int
        let capability: String
        let command: BackendCommand
        let reply: BackendMessage
    }

    @Test func adviceRequiresOneExactTypedSQLAndScanPredicate() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-tuning-inspect-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        var request = try #require(fixture.command.tuningInspect)
        var advice = try #require(fixture.reply.tuningInspection?.duckDBART)
        for (column, literal) in [("label", "'entry-103'"), ("amount", "103.125000000"), ("payload", "'entry-103'::BLOB")] {
            advice.column = column
            request.source.sql = "SELECT id FROM main.sample WHERE \(column) = \(literal)"
            request.capture.nodes[0].details["Filters"] = "(\(column) = \(literal))"
            #expect(TuningTransportAdmission.matchesDuckDBAdvice(advice, request: request))
            request.capture.nodes[0].details["Filters"] = "(\(column) = \(literal)) OR (id = 0)"
            #expect(!TuningTransportAdmission.matchesDuckDBAdvice(advice, request: request))
            request.capture.nodes[0].details["Filters"] = "(\(column) = \(literal))"
            request.source.sql += " AND id = 103"
            #expect(!TuningTransportAdmission.matchesDuckDBAdvice(advice, request: request))
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_TYPED_TUNING_FILE"] != nil))
    @MainActor
    func workspaceInspectsTypedEqualityAndCombinedFiltersWithoutChangingResults() async throws {
        let env = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_TYPED_TUNING_FILE"]))
        let directory = repository.appendingPathComponent("build/duckdb-tuning/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let database = directory.appendingPathComponent("typed tuning.duckdb")
        try FileManager.default.copyItem(at: seed, to: database)
        let before = try Data(contentsOf: database)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: database.path))
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false, helperFactory: { BackendClient(executableURL: helper) })
        await workspace.start()
        do {
            try #require(await workspace.library.saveConnection(name: "Typed DuckDB tuning", settings: settings))
            let profile = try #require(workspace.library.savedConnections.first)
            for predicate in ["amount = 103.125000000", "label = 'entry-103' AND lookup_key = 515"] {
                let sql = "SELECT id FROM main.sample WHERE " + predicate
                let document = workspace.newDocument(profileID: profile.id, text: sql)
                await workspace.run(document, sql: sql)
                let runtime = try #require(document.runtime)
                let snapshot = try #require(runtime.result)
                let fragment = try #require(SQLExecutionFragment.resolve(text: sql, selection: NSRange(location: 0, length: 0), engine: .duckdb))
                await workspace.explainResolved(document, fragment: fragment, mode: .plan)
                let plan = try #require(document.explainPlan)
                let panel = try #require(workspace.makeTuningPanel(document, plan: plan))
                await panel.inspect(schema: "main", table: "sample")
                let report = try #require(panel.inspection, Comment(rawValue: panel.status))
                let evidence = report.limitations.joined(separator: " ")
                #expect(panel.duckDBInspectionOnly && panel.collectorReason != nil && report.indexes.isEmpty && report.variants.isEmpty)
                #expect(evidence.contains("20000") && !evidence.contains("entry-103"))
                if predicate.hasPrefix("amount") {
                    #expect(report.duckDBART?.column == "amount" && evidence.contains("amount DECIMAL(38,9)"))
                } else {
                    #expect(report.duckDBART == nil && evidence.contains("label VARCHAR, lookup_key INTEGER"))
                }
                await panel.inspect(schema: "main", table: "another_table")
                #expect(panel.inspection == nil && runtime.result == snapshot)
            }
            #expect(try Data(contentsOf: database) == before)
            await workspace.shutdown()
        } catch {
            await workspace.shutdown()
            throw error
        }
    }

    @Test func sharedTuningReceiptIsAdvisoryAndRequiresNegotiatedOwner() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-tuning-inspect-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let request = try #require(fixture.command.tuningInspect)
        let inspection = try #require(fixture.reply.tuningInspection)
        let capabilities: Set<String> = [fixture.capability, DuckDBExplainAdmission.capability]
        #expect(fixture.version == 1 && fixture.capability == TuningInspectRequest.duckDBCapability)
        #expect(TuningTransportAdmission.validOwner(support: request.capture.support, engine: .duckdb, capabilities: capabilities, helperSupports: true))
        #expect(!TuningTransportAdmission.validOwner(support: request.capture.support, engine: .duckdb, capabilities: capabilities, helperSupports: false))
        #expect(!TuningTransportAdmission.validOwner(support: request.capture.support, engine: .duckdb,
            capabilities: [TuningInspectRequest.capability, DuckDBExplainAdmission.capability], helperSupports: true))
        try TuningTransportAdmission.validateCommand(fixture.command, owner: request.capture.support, transaction: .idle)
        try TuningTransportAdmission.validateReply(fixture.reply, command: fixture.command, owner: request.capture.support)
        #expect(inspection.evidenceOrigin == "ownedEstimate" && inspection.duckDBART?.estimatedRows == "1")
        #expect(inspection.indexes.isEmpty && inspection.variants.isEmpty)

        var portable = fixture.command
        portable.tuningInspect?.estimateQueryId = nil
        #expect(throws: BackendRequestError.self) {
            try TuningTransportAdmission.validateCommand(portable, owner: request.capture.support, transaction: .idle)
        }
        var rawPlan = request
        rawPlan.capture.format = "text"
        #expect(!rawPlan.valid)
        var copyPlan = request
        copyPlan.source.duckDBWorkingCopy = true
        #expect(!copyPlan.valid)
        var changed = fixture.reply
        changed.tuningInspection?.duckDBART?.estimatedRows = "2"
        #expect(throws: BackendTransportError.self) {
            try TuningTransportAdmission.validateReply(changed, command: fixture.command, owner: request.capture.support)
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_TUNING_INSPECT"] == "1"))
    @MainActor
    func workspaceInspectsOnlyTheLatestOriginalReadOnlyEstimate() async throws {
        let env = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_TUNING_FILE"]))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: directory) }
        let database = directory.appendingPathComponent("selected database.duckdb")
        try FileManager.default.copyItem(at: seed, to: database)
        let before = try Data(contentsOf: database)

        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: database.path))
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false, helperFactory: { BackendClient(executableURL: helper) })
        await workspace.start()
        do {
            try #require(await workspace.library.saveConnection(name: "DuckDB tuning fixture", settings: settings))
            let profile = try #require(workspace.library.savedConnections.first)
            let sql = "SELECT id FROM main.sample WHERE lookup_key = 515"
            let document = workspace.newDocument(profileID: profile.id, text: sql)
            await workspace.run(document, sql: sql)
            let runtime = try #require(document.runtime)
            let owner = try #require(runtime.sessionId)
            let initial = try #require(runtime.result)
            #expect(initial.rows == [["103"]])
            #expect(runtime.capabilities.contains(TuningInspectRequest.duckDBCapability))

            let fragment = try #require(SQLExecutionFragment.resolve(text: sql, selection: NSRange(location: 0, length: 0), engine: .duckdb))
            await workspace.explainResolved(document, fragment: fragment, mode: .plan)
            let latest = try #require(document.explainPlan)
            let original = try #require(latest.captureQueryID)
            let model = try #require(workspace.makeTuningPanel(document, plan: latest),
                Comment(rawValue: workspace.tuningUnavailableReason(document, plan: latest) ?? "No tuning panel for the owned Estimate."))
            #expect(model.duckDBInspectionOnly && model.collectorReason != nil)
            await model.inspect(schema: "main", table: "sample")
            let inspection = try #require(model.inspection, Comment(rawValue: model.status))
            #expect(inspection.duckDBART?.column == "lookup_key" && inspection.duckDBART?.estimatedRows == "1")
            #expect(inspection.indexes.isEmpty && inspection.variants.isEmpty && model.validation == nil)
            #expect(document.runtime === runtime && runtime.sessionId == owner && runtime.result == initial)

            await workspace.explainResolved(document, fragment: fragment, mode: .plan)
            let repeated = try #require(document.explainPlan)
            #expect(repeated.result == latest.result && repeated.captureQueryID != original)
            #expect(model.currentReason != nil)
            let next = try #require(workspace.makeTuningPanel(document, plan: repeated))
            await next.inspect(schema: "main", table: "sample")
            #expect(next.inspection?.duckDBART == inspection.duckDBART)
            #expect(document.runtime === runtime && runtime.sessionId == owner && runtime.result == initial)
            #expect(try Data(contentsOf: database) == before)
            await workspace.shutdown()
        } catch {
            await workspace.shutdown()
            throw error
        }
    }

    @Test func trialWireRequiresOneExactLookupAndSuccessfulScan() throws {
        let fixtures = repository.appendingPathComponent("protocol/fixtures")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: fixtures.appendingPathComponent("duckdb-tuning-trial-v1.json")))
        let evidence = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: fixtures.appendingPathComponent("duckdb-tuning-inspect-v1.json")))
        let support = try #require(evidence.command.tuningInspect?.capture.support)
        let request = try #require(fixture.command.tuningValidation)
        let inspection = try #require(evidence.reply.tuningInspection)
        let validation = try #require(fixture.reply.tuningValidation)
        let query = try #require(request.duckDBTrial?.estimateQueryId)
        #expect(fixture.capability == DuckDBTuningTrial.capability && validation.valid)
        try TuningTransportAdmission.validateCommand(fixture.command, owner: support, transaction: .idle)
        try TuningTransportAdmission.validateReply(fixture.reply, command: fixture.command, owner: support)
        #expect(DuckDBTuningProposal(inspection: inspection, validation: validation, estimateQueryId: query) != nil)
        #expect(DuckDBTuningProposal(inspection: inspection, validation: validation, estimateQueryId: "other") == nil)
        var edited = fixture.command
        edited.tuningValidation?.duckDBTrial?.column = "lower(lookup_key)"
        #expect(throws: BackendRequestError.self) {
            try TuningTransportAdmission.validateCommand(edited, owner: support, transaction: .idle)
        }
        edited = fixture.command
        edited.tuningValidation?.variant.sql += "; SELECT 1"
        #expect(edited.tuningValidation?.valid == false)
        edited = fixture.command
        edited.authorization = nil
        #expect(throws: BackendRequestError.self) {
            try TuningTransportAdmission.validateCommand(edited, owner: support, transaction: .idle)
        }
        var invalid = fixture.reply
        invalid.tuningValidation?.duckDBTrial?.trial.column = "id"
        #expect(throws: BackendTransportError.self) {
            try TuningTransportAdmission.validateReply(invalid, command: fixture.command, owner: support)
        }
        invalid = fixture.reply
        invalid.tuningValidation?.duckDBTrial?.after = "Sequential Scan"
        #expect(invalid.tuningValidation?.valid == false)
        invalid = fixture.reply
        invalid.tuningValidation?.state = "observedDifferent"
        #expect(invalid.tuningValidation?.valid == false)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_TUNING_TRIAL_FILE"] != nil))
    @MainActor
    func confirmedPrivateTrialProposesFreshARTOnlyAfterExplicitManagedSelection() async throws {
        let env = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_TUNING_TRIAL_FILE"]))
        let directory = repository.appendingPathComponent("build/duckdb-tuning/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("private trial.duckdb")
        try FileManager.default.copyItem(at: seed, to: file)
        let before = try Data(contentsOf: file)
        let read = SavedConnection(name: "Read-only owner", settings: ConnectionSettings(
            host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: file.path)))
        let managed = SavedConnection(name: "Explicit managed target", settings: ConnectionSettings(
            host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true)))
        var confirmations: [OperationConfirmation] = []
        var approve = false
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [read, managed], selectedConnectionId: read.id)),
            credentialStore: MemoryConnectionCredentialStore(), documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard },
            executionDecision: { confirmations.append($0); return approve },
            helperFactory: { BackendClient(executableURL: helper) })
        await workspace.start()
        do {
            let sql = "SELECT id FROM main.sample WHERE lookup_key = 515"
            let document = workspace.newDocument(profileID: read.id, text: sql)
            await workspace.run(document, sql: sql)
            let runtime = try #require(document.runtime)
            let snapshot = try #require(runtime.result)
            let fragment = try #require(SQLExecutionFragment.resolve(text: sql, selection: NSRange(location: 0, length: 0), engine: .duckdb))
            await workspace.explainResolved(document, fragment: fragment, mode: .plan)
            let plan = try #require(document.explainPlan)
            let panel = try #require(workspace.makeTuningPanel(document, plan: plan))
            await panel.inspect(schema: "main", table: "sample")
            try #require(panel.canRunDuckDBTrial, Comment(rawValue: panel.status))
            let count = confirmations.count
            await panel.runDuckDBTrial()
            try #require(confirmations.count == count + 1 && panel.validation == nil && panel.canRunDuckDBTrial)
            #expect(confirmations.last?.generatedPreview?.contains("private copy") == true)
            #expect(confirmations.last?.assessment.decision == "confirm")
            approve = true
            await panel.runDuckDBTrial()
            try #require(panel.canKeepDuckDBProposal, Comment(rawValue: panel.status))
            #expect(confirmations.count == count + 2 && panel.validation?.duckDBTrial?.after == "Index Scan")
            #expect(workspace.duckDBTuningProposal == nil && !panel.canRunDuckDBTrial)
            #expect(runtime.result == snapshot && runtime.policy.readOnly && document.text == sql)
            #expect(try Data(contentsOf: file) == before)
            panel.keepDuckDBProposal()
            let kept = try #require(workspace.duckDBTuningProposal)
            let target = CatalogNode(profileID: managed.id, name: "sample", kind: .object, schema: "main", object: "sample", objectKind: "table")
            #expect(!workspace.canReviewDuckDBTuningProposal(target) && workspace.structureEditor == nil)
            await panel.close()
            try #require(await workspace.disconnectProfile(read.id))
            #expect(workspace.duckDBTuningProposal == kept)
            await workspace.connectProfile(managed.id)
            try #require(workspace.canReviewDuckDBTuningProposal(target))
            await workspace.reviewDuckDBTuningProposal(target)
            let editor = try #require(workspace.structureEditor)
            let baseline = try #require(editor.baseline, Comment(rawValue: editor.error ?? "Missing baseline"))
            try #require(editor.canPreview && editor.preview == nil, Comment(rawValue: editor.error ?? "Missing proposal"))
            #expect(editor.draft == kept.draft(for: baseline) && editor.typedARTColumns == ["lookup_key"])
            #expect(workspace.duckDBTuningProposal == nil && editor.draft.indexes?.first?.definition == nil)
            var changed = baseline
            changed.duckDBARTContentDigest = String(repeating: "0", count: 64)
            #expect(kept.draft(for: changed) == nil)
            changed.duckDBARTContentDigest = nil
            #expect(kept.draft(for: changed) == nil)
            await editor.preparePreview()
            #expect(editor.preview != nil && editor.outcome == nil && confirmations.count == count + 2)
            #expect(try Data(contentsOf: file) == before)
            await workspace.closeTableStructure()
            await workspace.shutdown()
        } catch {
            await workspace.shutdown()
            throw error
        }
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }
}
