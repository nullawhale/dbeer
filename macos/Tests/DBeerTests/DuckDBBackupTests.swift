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

    @Test(arguments: ["paired", "no-hello", "no-owner", "missing-start", "managed", "agent"])
    func logicalBackupRequiresTheNegotiatedOrdinaryOwner(scope: String) async throws {
        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", #"""
        import json,sys
        scope=sys.argv[1]
        for line in sys.stdin:
            command=json.loads(line)
            kind=command['type']
            reply=dict(requestId=command['requestId'])
            if kind=='hello':
                caps=['duckdbReadOnlyV1','duckdbReviewedWriteV1','duckdbAgentFileIdentityV1']
                if scope!='no-hello': caps.append('duckdbLogicalBackupV1')
                reply.update(type='hello.ack',protocolVersion=6,capabilities=caps)
            elif kind=='connect':
                caps=['duckdbReviewedWriteV1','gridEditing'] if scope=='managed' else ['duckdbReadOnlyV1']
                if scope=='agent': caps.append('duckdbAgentFileIdentityV1')
                if scope not in ('no-hello','no-owner'): caps.append('duckdbLogicalBackupV1')
                reply.update(type='connect.result',sessionId='owner',engine='duckdb',transactionStatus='idle',capabilities=caps)
            elif kind=='duckdb.logicalBackup' and scope in ('paired','missing-start'):
                assert set(command)=={'type','requestId','sessionId','queryId','duckdbLogicalBackup'}
                assert command['duckdbLogicalBackup']=={'path':'/private/fixtures/logical-copy'}
                reply.update(sessionId='owner',queryId=command['queryId'])
                if scope=='paired': print(json.dumps(dict(reply,type='query.started')),flush=True)
                reply.update(type='duckdb.logicalBackup.result',connected=True,transactionStatus='idle')
            elif kind=='shutdown':
                reply.update(type='shutdown.ack')
            else: raise RuntimeError('unadmitted logical backup request')
            print(json.dumps(reply),flush=True)
            if kind=='shutdown': break
        """#, scope])
        try await client.start()
        let managed = scope == "managed"
        var settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: !managed), duckdb: .init(path: "/private/fixtures/db.duckdb", reviewedWrites: managed))
        if scope == "agent" { settings.duckdbFileIdentity = .init(device: "1", inode: "2") }
        let profile = settings
        let invalid = BackendTransportError(.invalidMessage)
        if managed || scope == "agent" {
            await #expect(throws: invalid) { try await client.request(.connect(profile)) }
        } else {
            _ = try await client.request(.connect(profile))
            let command = BackendCommand.duckDBBackup(sessionId: "owner", queryId: "export",
                request: .init(path: "/private/fixtures/logical-copy"), kind: .logical)
            switch scope {
            case "paired":
                let reply = try await client.request(command)
                #expect(reply.type == command.terminalType && reply.connected == true)
            case "missing-start":
                await #expect(throws: BackendTransportError.self) { try await client.request(command) }
            default:
                await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(command) }
            }
        }
        _ = await client.shutdown()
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

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_LOGICAL_BACKUP"] == "1"))
    func normalOwnerPublishesTheVerifiedLogicalBackupWithoutOverwriting() async throws {
        let source = try #require(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_LOGICAL_PATH"])
        let sourceURL = URL(fileURLWithPath: source)
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let executable = root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let directory = root.appendingPathComponent("build/duckdb-logical-swift/test-" + UUID().uuidString)
        let files = FileManager.default
        try files.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? files.removeItem(at: directory) }
        let destination = directory.appendingPathComponent("chosen logical copy")
        let original = try Data(contentsOf: sourceURL)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: source))
        let runtime = WorkspaceModel(helperFactory: { BackendClient(executableURL: executable) })
        do {
            await runtime.start(startupConnection: .success(settings))
            try #require(runtime.canBackUpDuckDB(.logical), Comment(rawValue: runtime.errorMessage ?? "Logical backup is unavailable."))
            let owner = try #require(runtime.sessionId)
            let model = DuckDBBackupModel(source: "Fixture", destination: destination.path, runtime: runtime, kind: .logical) {
                runtime.sessionId == owner
            }
            await model.start()
            try #require(model.status == .saved, Comment(rawValue: String(describing: model.status)))
            let expected = ["demo.parquet", "empty.parquet", "load.sql", "manifest.json", "schema.sql"]
            #expect(try files.contentsOfDirectory(atPath: destination.path).sorted() == expected)
            let manifestFile = destination.appendingPathComponent("manifest.json")
            let published = try Data(contentsOf: manifestFile)
            let manifest = try #require(JSONSerialization.jsonObject(with: published) as? [String: Any])
            #expect(manifest["format"] as? String == "dbeer-duckdb-parquet" && manifest["formatVersion"] as? Int == 1)
            let tables = try #require(manifest["tables"] as? [[String: Any]])
            #expect(tables.compactMap { $0["name"] as? String } == ["demo", "empty"])
            #expect(tables.compactMap { $0["rowCount"] as? Int } == [2, 0])

            let duplicate = DuckDBBackupModel(source: "Fixture", destination: destination.path, runtime: runtime, kind: .logical) { true }
            await duplicate.start()
            if case .failed = duplicate.status {} else { Issue.record("Logical backup replaced an existing directory.") }
            #expect(try Data(contentsOf: manifestFile) == published && Data(contentsOf: sourceURL) == original)
            let read = await runtime.run(sql: "SELECT count(*)::BIGINT FROM demo")
            #expect(read?.reply?.rows == [["2"]] && runtime.sessionId == owner)
        } catch {
            await runtime.shutdown()
            throw error
        }
        await runtime.shutdown()
    }
}
