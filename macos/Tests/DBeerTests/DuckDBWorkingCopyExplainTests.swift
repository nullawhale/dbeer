import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBWorkingCopyExplainTests {
    private struct BoundFixture: Decodable {
        struct Run: Decodable { let explain: ExplainRequest }
        struct Review: Decodable { let operations: [Run] }
        let version: Int
        let capability: String
        let run: Run
        let assessment: Review
        let preview: ExplainPreview
        let result: ExplainResult
    }

    private func boundFixture() throws -> BoundFixture {
        let file = repository.appendingPathComponent("protocol/fixtures/duckdb-working-copy-dml-v2.json")
        return try JSONDecoder().decode(BoundFixture.self, from: Data(contentsOf: file))
    }

    @Test func boundMutationCTERequiresExplicitCapabilityAndExactSlots() throws {
        let fixture = try boundFixture()
        let request = fixture.run.explain
        let parameters = try #require(request.parameters)
        #expect(fixture.version == 2 && fixture.capability == DuckDBExplainAdmission.workingCopyDMLCapability)
        #expect(request == fixture.assessment.operations.first?.explain)
        #expect(request.workingCopyStatement == .updateCTE && fixture.result.duckDBWorkingCopy == .updateCTE)
        #expect(DuckDBExplainAdmission.accepts(request, sessionID: "fixture-owner"))
        #expect(DuckDBExplainAdmission.preparedSQL(request) == fixture.preview.sql)
        #expect(!fixture.preview.sql.contains(":not_sql"))
        let caps: Set<String> = [DuckDBExplainAdmission.workingCopyCapability, DuckDBExplainAdmission.workingCopyCTECapability,
            DuckDBExplainAdmission.workingCopyDMLCapability, DuckDBQueryParameters.queryCapability,
            DuckDBQueryParameters.explainCapability, DuckDBQueryParameters.exactCapability]
        #expect(DuckDBExplainAdmission.canUseWorkingCopy(.updateCTE, capabilities: caps, parameters: parameters))
        for missing in caps {
            #expect(!DuckDBExplainAdmission.canUseWorkingCopy(.updateCTE, capabilities: caps.subtracting([missing]), parameters: parameters))
        }
        var foreign = request
        foreign.context?.targetDocumentId = "other"
        #expect(!foreign.valid)
        let direct = "DELETE FROM main.witness WHERE id=:id"
        let deletion = "WITH changed AS (" + direct + " RETURNING *) SELECT * FROM changed"
        #expect(DuckDBExplainAdmission.workingCopyStatement(direct, parameters: parameters) == .delete)
        #expect(DuckDBExplainAdmission.workingCopyStatement(deletion, parameters: parameters) == .deleteCTE)
        for sql in [
            deletion.replacingOccurrences(of: "WHERE id=:id", with: "USING other WHERE id=:id"),
            deletion.replacingOccurrences(of: "id=:id", with: "id=:absent"),
            deletion.replacingOccurrences(of: "id=:id", with: "id IN (SELECT :id)"),
            deletion.replacingOccurrences(of: "id=:id", with: "id=:id AND id=?"),
            deletion + "; DELETE FROM main.witness", request.sql.replacingOccurrences(of: "FROM changed", with: "FROM other"),
        ] {
            #expect(DuckDBExplainAdmission.workingCopyStatement(sql, parameters: parameters) == nil)
        }
    }

    private struct Fixture: Decodable {
        let version: Int
        let capability: String
        let assessment: BackendCommand
        let run: BackendCommand
        let preview: ExplainPreview
        let result: ExplainResult
    }

    @Test func sharedScopeBindsTheExactSQLAndDMLForm() throws {
        let file = repository.appendingPathComponent("protocol/fixtures/duckdb-working-copy-explain-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
        let request = try #require(fixture.run.explain)
        #expect(fixture.version == 1 && fixture.capability == DuckDBExplainAdmission.workingCopyCapability)
        #expect(request == fixture.assessment.operations?.first?.explain)
        #expect(DuckDBExplainAdmission.accepts(request, sessionID: "fixture-owner"))
        #expect(!DuckDBExplainAdmission.accepts(request, sessionID: "another-owner"))
        #expect(fixture.result.valid && fixture.result.duckDBWorkingCopy == .update)
        #expect(fixture.preview.valid && fixture.preview.duckDBWorkingCopy == .update)
        var assessment = OperationAssessment(decision: "confirm", policy: .init(readOnly: true),
            operations: [.init(kind: "read", statements: [.init(start: 0, end: request.sql.utf8.count,
                kind: "read", reason: "duckdb_working_copy_explain")], explain: fixture.preview)], authorization: "single-use")
        #expect(DuckDBExplainAdmission.accepts(assessment, request: request, owner: fixture.preview.support))
        assessment.operations[0].explain?.duckDBWorkingCopy = .delete
        #expect(!DuckDBExplainAdmission.accepts(assessment, request: request, owner: fixture.preview.support))
        assessment.operations[0].explain = fixture.preview
        assessment.operations[0].explain?.sql += " "
        #expect(!DuckDBExplainAdmission.accepts(assessment, request: request, owner: fixture.preview.support))
        var invalid = request
        invalid.parameters = []
        #expect(!invalid.valid)
        invalid = request
        invalid.duckDBWorkingCopy = false
        #expect(!invalid.valid)
        #expect(DuckDBExplainAdmission.workingCopyStatement("WITH witness AS (SELECT 1) UPDATE t SET b=1") == nil)
        #expect(DuckDBExplainAdmission.workingCopyStatement("/* test */ INSERT INTO t VALUES (1)") == .insert)
        #expect(DuckDBExplainAdmission.workingCopyStatement("DELETE FROM t WHERE b=1") == .delete)
    }

    @Test func sharedInsertCTEFencesCapabilityAndPortableEvidence() throws {
        let file = repository.appendingPathComponent("protocol/fixtures/duckdb-working-copy-explain-cte-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
        let request = try #require(fixture.run.explain)
        let context = try #require(request.context)
        let syntax = try #require(request.workingCopyStatement)
        let base = DuckDBExplainAdmission.workingCopyCapability
        let cte = DuckDBExplainAdmission.workingCopyCTECapability
        #expect(fixture.version == 1 && fixture.capability == cte && syntax == .insertCTE)
        #expect(!DuckDBExplainAdmission.canUseWorkingCopy(syntax, capabilities: [base]))
        #expect(!DuckDBExplainAdmission.canUseWorkingCopy(syntax, capabilities: [cte]))
        #expect(DuckDBExplainAdmission.canUseWorkingCopy(syntax, capabilities: [base, cte]))
        #expect(DuckDBExplainAdmission.canUseWorkingCopy(.insert, capabilities: [base]))
        #expect(request == fixture.assessment.operations?.first?.explain)
        #expect(DuckDBExplainAdmission.accepts(request, sessionID: context.sessionId))
        #expect(!DuckDBExplainAdmission.accepts(request, sessionID: "another-owner"))
        #expect(fixture.preview.valid && fixture.preview.duckDBWorkingCopy == syntax)
        #expect(fixture.result.valid && fixture.result.duckDBWorkingCopy == syntax)
        var assessment = OperationAssessment(decision: "confirm", policy: .init(readOnly: true),
            operations: [.init(kind: "read", statements: [.init(start: 0, end: request.sql.utf8.count,
                kind: "read", reason: "duckdb_working_copy_explain")], explain: fixture.preview)], authorization: "cte-review")
        #expect(DuckDBExplainAdmission.accepts(assessment, request: request, owner: fixture.preview.support))
        assessment.operations[0].explain?.duckDBWorkingCopy = .insert
        #expect(!DuckDBExplainAdmission.accepts(assessment, request: request, owner: fixture.preview.support))

        var artifact = PlanArtifact(id: UUID(), title: "Private CTE Explain", capturedAt: Date(), profileName: nil,
            request: request.portable, result: fixture.result, baselineName: nil)
        #expect(artifact.valid)
        let portable = try PlanArtifact.decode(artifact.encoded())
        #expect(portable.request.context == nil && portable.request.writeIntent == nil)
        #expect(portable.request.workingCopyStatement == syntax && portable.result == fixture.result)
        artifact.result.duckDBWorkingCopy = .insert
        #expect(!artifact.valid)

        for sql in [
            "WITH changed AS (SELECT 1) SELECT * FROM changed",
            request.sql.replacingOccurrences(of: "SELECT * FROM changed", with: "SELECT 1"),
            request.sql.replacingOccurrences(of: "SELECT * FROM changed", with: "SELECT * FROM different"),
            request.sql.replacingOccurrences(of: "(251,", with: "(?,"),
            request.sql.replacingOccurrences(of: "AS (INSERT", with: "AS (WITH nested AS (SELECT 1) INSERT"),
            request.sql.replacingOccurrences(of: ") SELECT *", with: "), extra AS (INSERT INTO main.witness VALUES (252,'extra') RETURNING *) SELECT *"),
        ] {
            #expect(DuckDBExplainAdmission.workingCopyStatement(sql) == nil)
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_WORKING_COPY_EXPLAIN"] == "1"))
    func workspaceActionsReviewBothModesAndKeepOriginalRows() async throws {
        let env = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let fixture = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_WORKING_COPY_FILE"]))
        let directory = repository.appendingPathComponent("build/duckdb-working-copy-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let suiteName = "DBeer.DuckDBWorkingCopy." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suiteName))
        defer {
            defaults.removePersistentDomain(forName: suiteName)
            try? FileManager.default.removeItem(at: directory)
        }
        let source = directory.appendingPathComponent("owned working-copy source.duckdb")
        try FileManager.default.copyItem(at: fixture, to: source)
        let bytes = try Data(contentsOf: source)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: source.path))
        let profile = SavedConnection(name: "DuckDB working-copy fixture", settings: settings)
        let connections = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
        let planStore = PlanArtifactStore(rootURL: directory.appendingPathComponent("plans"))
        let snapshots = ResultSnapshotStore(rootURL: directory.appendingPathComponent("snapshots"))
        let themes = EditorThemeStore(defaults: defaults, directory: directory.appendingPathComponent("themes"))
        var reviews: [OperationConfirmation] = []
        var approved = false
        let bound = try boundFixture()
        let values = try #require(bound.run.explain.parameters)
        let definitions = values.map { SQLParameterDefinition(name: $0.name, type: $0.type) }
        let workspace = ApplicationWorkspace(connectionStore: connections, credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), commandShortcuts: AppShortcutStore(defaults: defaults),
            copySettings: ResultCopySettings(defaults: defaults), editorThemes: themes,
            appearance: AppAppearance(defaults: defaults, editorThemes: themes), sqlFolders: SQLFolderLibrary(automaticallyRefresh: false),
            tableBrowsePresets: TableBrowsePresetStore(fileURL: directory.appendingPathComponent("presets.json")),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            resultSnapshots: ResultSnapshotsModel(store: snapshots), planArtifacts: PlanArtifactsModel(store: planStore),
            investigations: InvestigationLibraryModel(store: MemoryInvestigationStore(), snapshotStore: snapshots, autosaveDelay: nil),
            automaticallyWatchFiles: false, executionDecision: { decision in reviews.append(decision); return approved },
            queryParameterDecision: { requested, selected in
                #expect(requested == definitions && selected.id == profile.id)
                return values
            },
            helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            let read = "SELECT label, count(*) FROM main.witness GROUP BY label ORDER BY label"
            let document = workspace.newDocument(profileID: profile.id, text: read)
            await workspace.run(document, sql: read)
            let runtime = try #require(document.runtime)
            let session = try #require(runtime.sessionId)
            let initial = try #require(runtime.result)
            #expect(initial.rows == [["seed", "250"]])
            let sql = "UPDATE main.witness SET label='copy' WHERE label='seed' RETURNING label"
            document.text = sql
            let context = AppCommandContext(documentID: document.id, focus: .sqlEditor, isWorkspaceWindow: true, hasModal: false)

            let estimateDenied = try #require(workspace.commands.perform(.explainOnWorkingCopy, context: context))
            await estimateDenied.value
            #expect(reviews.count == 1 && reviews.last?.assessment.decision == "allow")
            #expect(document.explainPlan?.result == nil && document.explainPlan?.status.contains("review cancelled") == true)
            #expect(reviews.last?.assessment.operations.first?.explain?.sql == "EXPLAIN (FORMAT JSON)\n" + sql)

            approved = true
            let estimate = try #require(workspace.commands.perform(.explainOnWorkingCopy, context: context))
            await estimate.value
            let plan = try #require(document.explainPlan?.result, Comment(rawValue: document.localError ?? document.explainPlan?.failure?.message ?? "Estimate did not return a plan"))
            #expect(plan.mode == .plan && plan.duckDBWorkingCopy == .update && plan.nodes.allSatisfy { $0.execution == "estimated" })

            let analyze = try #require(workspace.commands.perform(.analyzeOnWorkingCopy, context: context))
            await analyze.value
            let measured = try #require(document.explainPlan)
            let result = try #require(measured.result, Comment(rawValue: document.localError ?? measured.failure?.message ?? "Analyze did not return a plan"))
            #expect(reviews.count == 3 && reviews.last?.assessment.decision == "confirm")
            #expect(reviews.last?.assessment.operations.first?.explain?.sql == "EXPLAIN (ANALYZE, FORMAT JSON)\n" + sql)
            #expect(result.mode == .analyze && result.duckDBWorkingCopy == .update && result.complete)
            #expect(result.nodes.contains { $0.execution == "executed" && $0.metrics["operatorRows"]?.value == "250" })
            #expect(measured.request.context?.sessionId == session && runtime.sessionId == session && runtime.transactionStatus == .idle)
            #expect(document.runtime === runtime && runtime.result == initial)
            let artifact = try PlanArtifact.capture(measured, title: "Working-copy Analyze")
            let reopened = try PlanArtifact.decode(artifact.encoded())
            #expect(reopened.request.context == nil && reopened.request.workingCopyStatement == .update && reopened.result == result)

            document.text = "INSERT INTO main.witness VALUES (1, 'duplicate')"
            let invalid = try #require(workspace.commands.perform(.analyzeOnWorkingCopy, context: context))
            await invalid.value
            #expect(reviews.count == 4 && document.explainPlan?.result == nil)
            #expect(document.explainPlan?.failure?.category == "sql" && document.explainPlan?.failure?.outcomeUnknown == false)
            #expect(document.runtime === runtime && runtime.sessionId == session && runtime.result == initial)

            let cte = "WITH changed AS (INSERT INTO main.witness (id,label) VALUES (251,'copy cte') RETURNING *) SELECT * FROM changed"
            document.text = cte
            #expect(runtime.capabilities.contains(DuckDBExplainAdmission.workingCopyCTECapability))
            let cteEstimate = try #require(workspace.commands.perform(.explainOnWorkingCopy, context: context))
            await cteEstimate.value
            let estimatedCTE = try #require(document.explainPlan?.result)
            #expect(reviews.count == 5 && reviews.last?.assessment.decision == "allow")
            #expect(estimatedCTE.duckDBWorkingCopy == .insertCTE && estimatedCTE.mode == .plan)

            let cteAnalyze = try #require(workspace.commands.perform(.analyzeOnWorkingCopy, context: context))
            await cteAnalyze.value
            let analyzedCTE = try #require(document.explainPlan)
            let nativeCTE = try #require(analyzedCTE.result, Comment(rawValue: document.localError ?? analyzedCTE.failure?.message ?? "CTE Analyze did not return a plan"))
            #expect(reviews.count == 6 && reviews.last?.assessment.decision == "confirm")
            #expect(reviews.last?.assessment.operations.first?.explain?.sql == "EXPLAIN (ANALYZE, FORMAT JSON)\n" + cte)
            #expect(nativeCTE.duckDBWorkingCopy == .insertCTE && nativeCTE.mode == .analyze && nativeCTE.complete)
            #expect(analyzedCTE.request.context?.sessionId == session && runtime.sessionId == session && runtime.transactionStatus == .idle)
            #expect(document.runtime === runtime && runtime.result == initial)
            let cteArtifact = try PlanArtifact.capture(analyzedCTE, title: "Working-copy INSERT CTE")
            let persistedCTE = try PlanArtifact.decode(cteArtifact.encoded())
            #expect(persistedCTE.request.context == nil && persistedCTE.request.workingCopyStatement == .insertCTE)

            document.queryParameters = definitions
            document.text = bound.run.explain.sql
            approved = false
            let cancelledCopy = try #require(workspace.commands.perform(.analyzeOnWorkingCopy, context: context))
            await cancelledCopy.value
            #expect(document.explainPlan?.result == nil && reviews.count == 7)
            #expect(reviews.last?.assessment.operations.first?.explain?.sql == bound.preview.sql)
            approved = true
            let boundCopy = try #require(workspace.commands.perform(.analyzeOnWorkingCopy, context: context))
            await boundCopy.value
            #expect(reviews.count == 8 && reviews.last?.assessment.decision == "confirm")
            #expect(document.explainPlan?.request.parameters == values && document.explainPlan?.result?.duckDBWorkingCopy == .updateCTE)
            #expect(document.explainPlan?.request.context?.sessionId == session && document.runtime === runtime)
            document.text = "WITH changed AS (DELETE FROM main.witness WHERE id=:id RETURNING *) SELECT * FROM changed"
            let boundDelete = try #require(workspace.commands.perform(.explainOnWorkingCopy, context: context))
            await boundDelete.value
            #expect(reviews.count == 9 && reviews.last?.assessment.decision == "allow")
            #expect(document.explainPlan?.result?.duckDBWorkingCopy == .deleteCTE && runtime.transactionStatus == .idle)
            document.queryParameters = []
            document.text = read
            await workspace.run(document, sql: read)
            #expect(document.runtime === runtime && runtime.sessionId == session && runtime.result?.rows == initial.rows)
            #expect(try Data(contentsOf: source) == bytes)
            #expect(!FileManager.default.fileExists(atPath: source.path + ".wal"))
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }
}
