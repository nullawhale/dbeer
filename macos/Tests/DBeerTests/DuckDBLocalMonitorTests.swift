import Foundation
import Testing
@testable import DBeer

/// Protocol and model coverage only. No monitor window is created.
@MainActor
struct DuckDBLocalMonitorTests {
    private struct Fixture: Decodable {
        let capability: String
        let result: BackendMessage
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func fixture() throws -> Fixture {
        let path = repository.appendingPathComponent("protocol/fixtures/duckdb-local-monitor-v1.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: path))
    }

    private func profile(path: String, managed: Bool) -> SavedConnection {
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development, readOnly: !managed),
            duckdb: .init(path: path, reviewedWrites: managed))
        return SavedConnection(name: "Private file label", settings: settings)
    }

    @Test func exactCountersAndAggregateOnlyWireContract() throws {
        let shared = try fixture()
        #expect(shared.capability == DuckDBLocalMonitor.capability)
        try shared.result.validate()
        let snapshot = try #require(shared.result.monitor)
        let metrics = try #require(snapshot.duckdb)
        #expect(snapshot.valid && metrics.fileBytes == 9_007_199_254_740_993)
        #expect(metrics.walPresent && metrics.walBytes == 8_192 && metrics.activeReads == 1)
        #expect(!snapshot.sessionsComplete && !snapshot.waitsComplete)
        var wrong = snapshot
        wrong.engine = .mysql
        #expect(!wrong.valid)
        wrong = snapshot
        wrong.sessions = [.init(id: "1", query: "private", isMonitor: true, queryTruncated: false)]
        #expect(!wrong.valid)
        wrong = snapshot
        wrong.notices = ["private"]
        #expect(!wrong.valid)
        wrong = snapshot
        wrong.sessionsComplete = true
        #expect(!wrong.valid)
        let encoded = try JSONEncoder().encode(snapshot)
        let object = try #require(JSONSerialization.jsonObject(with: encoded) as? [String: Any])
        let original = try #require(object["duckdb"] as? [String: Any])
        let changes: [(String, Any)] = [("walPresent", false), ("activeReads", 4), ("freeBlocks", -1),
                                        ("memoryBytes", 1), ("path", "private"), ("sql", "private")]
        for (field, value) in changes {
            var fields = original
            fields[field] = value
            var invalid = object
            invalid["duckdb"] = fields
            let bytes = try JSONSerialization.data(withJSONObject: invalid)
            let rejected = try? JSONDecoder().decode(SessionMonitorSnapshot.self, from: bytes)
            #expect(rejected?.valid != true)
        }
    }

    @Test func stopAndCloseKeepBorrowedOwnerAndSavedSnapshotAnonymous() async throws {
        let profile = self.profile(path: "/fixture/private-name.duckdb", managed: true)
        let sample = try fixture().result
        var current = true
        var sent: [String] = []
        let model = SessionMonitorModel(profile: profile, connect: { "owner" }, send: { command in
            sent.append(command.type)
            return BackendMessage(type: sample.type, requestId: command.requestId, sessionId: command.sessionId,
                queryId: command.queryId, transactionStatus: .idle, connected: true, monitor: sample.monitor)
        }, bindingIsCurrent: { current })
        await model.refresh()
        #expect(model.snapshot == sample.monitor && !model.isStale)
        let saved = try SavedEvidenceArtifact.capture(model, title: profile.name + " · session diagnostic")
        let encoded = try saved.encoded()
        #expect(!encoded.contains(profile.name) && !encoded.contains("private-name") && saved.profileName == nil)
        var modified = saved
        modified.profileName = profile.name
        #expect(!modified.valid)
        modified = saved
        modified.title = profile.name
        #expect(!modified.valid)
        let offline = try SessionMonitorModel.offline(SavedEvidenceArtifact.decode(encoded))
        await offline.refresh()
        #expect(offline.isOffline && offline.snapshot == sample.monitor)
        await model.stop()
        #expect(model.isStale && !model.autoRefresh)
        current = false
        await model.refresh()
        #expect(model.snapshot == nil)
        await model.close()
        #expect(sent == ["monitor.snapshot"])
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_WRITE_PATH"] != nil))
    func connectedCatalogOwnerIsReusedAndRemainsUsable() async throws {
        let env = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_WRITE_PATH"]))
        let root = repository.appendingPathComponent("build/duckdb-monitor/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: root) }
        for managed in [false, true] {
            let file = root.appendingPathComponent(managed ? "managed.duckdb" : "read-only.duckdb")
            try FileManager.default.copyItem(at: seed, to: file)
            let profile = self.profile(path: file.path, managed: managed)
            let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
                library: .init(connections: [profile], selectedConnectionId: profile.id)),
                credentialStore: MemoryConnectionCredentialStore(), documentStore: MemorySQLDocumentStore(),
                automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: { _ in false },
                helperFactory: { BackendClient(executableURL: executable) })
            await workspace.start()
            do {
                #expect(!workspace.canShowSessionMonitor(profile))
                await workspace.connectProfile(profile.id)
                let owner = try #require(workspace.services[profile.id]?.sessionId)
                let model = try #require(workspace.makeDuckDBLocalMonitor(profile))
                await model.refresh()
                let counters = try #require(model.snapshot?.duckdb, Comment(rawValue: model.notice ?? "No local snapshot"))
                #expect(counters.reviewedWrites == managed && counters.fileBytes > 0 && counters.connections >= 1)
                await model.close()
                #expect(workspace.services[profile.id]?.sessionId == owner)
                let columns = try await workspace.catalog(.init(kind: "columns", schema: "main", object: "managed_rows",
                    objectKind: "table"), profileID: profile.id, connectedSessionID: owner)
                #expect(!columns.catalogRecords.isEmpty)
            } catch {
                await workspace.shutdown()
                throw error
            }
            await workspace.shutdown()
        }
    }
}
