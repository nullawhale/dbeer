import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBOperationSupportTests {
    private struct Fixture: Decodable {
        let capability: String
        let capabilities: [String]
        let report: OperationSupport
    }

    @Test func negotiatedOperationsRequireTheOriginalOwnerAndCannotElevateFlags() throws {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-operation-support-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        let raw = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
        let connect = try JSONSerialization.data(withJSONObject: #require(raw["connect"]))
        var command = try JSONDecoder().decode(BackendCommand.self, from: connect)
        #expect(DuckDBOperationSupport.admits(command))
        var reply = BackendMessage(type: "connect.result", requestId: command.requestId, engine: .duckdb,
            capabilities: fixture.capabilities, sessionId: "owner", transactionStatus: .idle)
        reply.operationSupport = fixture.report
        #expect(fixture.capability == DuckDBOperationSupport.capability)
        #expect(DuckDBOperationSupport.accepts(reply, for: command, advertised: true))
        #expect(!DuckDBOperationSupport.accepts(reply, for: command, advertised: false))
        #expect(!fixture.report.permits("execute", legacyAllowed: false))
        #expect(!fixture.report.permits("gridEditing", legacyAllowed: true))
        var altered = fixture.report
        let apply = try #require(altered.operations.firstIndex { $0.operation == "structure.apply" })
        altered.operations[apply] = .init(operation: "structure.apply", state: .available)
        reply.operationSupport = altered
        #expect(!DuckDBOperationSupport.accepts(reply, for: command, advertised: true))
        reply.operationSupport = nil
        #expect(!DuckDBOperationSupport.accepts(reply, for: command, advertised: true))
        reply.capabilities?.removeAll { $0 == fixture.capability }
        #expect(!DuckDBOperationSupport.accepts(reply, for: command, advertised: true))
        command.duckdbOperationSupport = nil
        #expect(DuckDBOperationSupport.accepts(reply, for: command, advertised: false))
        reply.operationSupport = fixture.report
        #expect(!DuckDBOperationSupport.accepts(reply, for: command, advertised: false))
        command.duckdbOperationSupport = true
        command.connection?.sessionPurpose = DuckDBValueSearchAdmission.purpose
        #expect(!DuckDBOperationSupport.admits(command))
        command.connection?.sessionPurpose = nil
        command.connection?.duckdbLinkOwner = "origin"
        #expect(!DuckDBOperationSupport.admits(command))
    }

    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_WRITE_PATH"] ?? "").isEmpty))
    func liveWorkspaceClearsOperationSupportBetweenNativeOwners() async throws {
        let env = ProcessInfo.processInfo.environment
        let seed = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_WRITE_PATH"]))
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: directory) }
        let client = BackendClient(executableURL: helper)
        try await client.start()
        do {
            for managed in [false, true] {
                let path = directory.appendingPathComponent(managed ? "managed.duckdb" : "readonly.duckdb")
                try FileManager.default.copyItem(at: seed, to: path)
                let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
                    engine: .duckdb, policy: .init(environment: .development, readOnly: !managed),
                    duckdb: .init(path: path.path, reviewedWrites: managed))
                let profile = SavedConnection(name: "Capabilities", settings: settings)
                let library = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
                let runtime = WorkspaceModel(connectionStore: library)
                await runtime.start(sharedHelper: client)
                await runtime.connectSavedConnection(profile.id)
                let report = try #require(runtime.operationSupport)
                #expect(report.engine == .duckdb && report.scope == .session)
                #expect(runtime.capabilities.contains(DuckDBOperationSupport.capability))
                #expect(report.availability("session.monitor")?.state == .available)
                #expect(report.availability("catalog")?.state == .available)
                #expect(report.availability("gridEditing")?.state == (managed ? .requiresMetadata : .unavailable))
                #expect(runtime.supportsGridEditing == managed)
                #expect(report.availability("structure.apply")?.state == .unavailable)
                #expect(report.availability("explain.plan")?.state == (managed ? .unavailable : .available))
                #expect(report.availability(DuckDBQueryParameters.queryCapability)?.state == (managed ? .unavailable : .available))
                #expect(runtime.canBackUpDuckDB == !managed && runtime.canCheckpointDuckDB == managed)
                await runtime.disconnect()
                #expect(runtime.operationSupport == nil)
                await runtime.shutdown()
                let legacy = try await client.request(.connect(settings))
                #expect(legacy.operationSupport == nil && legacy.capabilities?.contains(DuckDBOperationSupport.capability) == false)
                let session = try #require(legacy.sessionId)
                _ = try await client.request(.disconnect(sessionId: session))
            }
        } catch {
            _ = await client.shutdown()
            throw error
        }
        _ = await client.shutdown()
    }
}
