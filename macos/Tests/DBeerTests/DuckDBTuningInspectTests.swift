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

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }
}
