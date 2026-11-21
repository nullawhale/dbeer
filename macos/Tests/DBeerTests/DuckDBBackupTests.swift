import Foundation
import Testing
@testable import DBeer

/// Owned files and the normal helper only. This fixture opens no windows.
@MainActor
struct DuckDBBackupTests {
    @Test func selectedDestinationUsesTheOwnerScopedWireCommand() throws {
        for path in ["relative", "//server/db.duckdb", "/", "/bad\0path"] {
            #expect(!DuckDBBackupRequest(path: path).valid)
        }
        let command = BackendCommand.duckDBBackup(sessionId: "owner", queryId: "work",
            request: .init(path: "/private/fixtures/backup.duckdb"))
        let payload = try #require(JSONSerialization.jsonObject(with: JSONEncoder().encode(command)) as? [String: Any])
        #expect(Set(payload.keys) == ["type", "requestId", "sessionId", "queryId", "duckdbBackup"])
        #expect(payload["duckdbBackup"] as? [String: String] == ["path": "/private/fixtures/backup.duckdb"])
        #expect(command.terminalType == "duckdb.backup.result")
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_BACKUP"] == "1"))
    func normalOwnerBacksUpToANewFileAndValidatesTheReopenedCopy() async throws {
        let environment = ProcessInfo.processInfo.environment
        let source = try #require(environment["DBEER_TEST_DUCKDB_CATALOG_PATH"])
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let executable = root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let directory = root.appendingPathComponent("build/duckdb-g2-backup-swift/test-" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let destination = directory.appendingPathComponent("verified-copy.duckdb")
        let original = try Data(contentsOf: URL(fileURLWithPath: source))
        func settings(_ path: String) -> ConnectionSettings {
            .init(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
                  engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: path))
        }
        let runtime = WorkspaceModel(helperFactory: { BackendClient(executableURL: executable) })
        let restored = WorkspaceModel(helperFactory: { BackendClient(executableURL: executable) })
        do {
            await runtime.start(startupConnection: .success(settings(source)))
            try #require(runtime.canBackUpDuckDB, Comment(rawValue: runtime.errorMessage ?? "Owner is unavailable."))
            let owner = runtime.sessionId
            let model = DuckDBBackupModel(source: "Fixture", destination: destination.path, runtime: runtime) {
                runtime.sessionId == owner
            }
            await model.start()
            try #require(model.status == .saved)
            let beforeSecondAttempt = try Data(contentsOf: destination)
            let duplicate = DuckDBBackupModel(source: "Fixture", destination: destination.path, runtime: runtime) { true }
            await duplicate.start()
            if case .failed = duplicate.status {} else { Issue.record("Backup replaced an existing destination.") }
            #expect(try Data(contentsOf: destination) == beforeSecondAttempt)
            #expect(try Data(contentsOf: URL(fileURLWithPath: source)) == original)
            #expect(!FileManager.default.fileExists(atPath: destination.path + ".wal"))

            await restored.start(startupConnection: .success(settings(destination.path)))
            try #require(restored.connectionState == .connected)
            restored.sql = #"SELECT count(*)::BIGINT FROM "g2 fixtures"."g2 Parent""#
            let reply = await restored.run()
            #expect(reply?.reply?.rows == [["250"]])
        } catch {
            await runtime.shutdown()
            await restored.shutdown()
            throw error
        }
        await runtime.shutdown()
        await restored.shutdown()
    }
}
