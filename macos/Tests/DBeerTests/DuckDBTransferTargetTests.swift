import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBTransferTargetTests {
    private func settings(_ path: String, managed: Bool) -> ConnectionSettings {
        .init(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable", engine: .duckdb,
            policy: .init(environment: .development, readOnly: !managed), duckdb: .init(path: path, reviewedWrites: managed))
    }

    @Test func targetRequiresManagedMainAndItsOwnNegotiation() async throws {
        struct Fixture: Decodable { var version: Int; var capability: String; var preview: BackendCommand }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let bytes = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-transfer-target-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: bytes)
        #expect(fixture.version == BackendProtocol.version && fixture.capability == DuckDBTransferTargetAdmission.capability)
        let good = try #require(fixture.preview.transfer)
        let destination = try #require(good.target)
        #expect(good.valid(for: "transfer.preview"))
        #expect(!destination.validSource)
        var changed = good
        changed.target?.schema = "elsewhere"
        #expect(!changed.valid(for: "transfer.preview"))
        changed = good
        changed.target?.connection = settings("/fixture/destination.duckdb", managed: false)
        #expect(!changed.valid(for: "transfer.preview"))
        changed = good
        changed.columns = [.init(sourceIndex: 0, name: "value", type: "decimal", nullable: true, precision: 39)]
        #expect(!changed.valid(for: "transfer.preview"))

        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        for line in sys.stdin:
            command=json.loads(line)
            reply=dict(requestId=command["requestId"])
            if command["type"]=="hello":
                reply.update(type="hello.ack",protocolVersion=6,capabilities=["dataTransferV1","duckdbTransferSourceV1"])
            elif command["type"]=="shutdown": reply.update(type="shutdown.ack")
            else: raise RuntimeError("DuckDB target request reached an incompatible helper")
            print(json.dumps(reply),flush=True)
            if command["type"]=="shutdown": break
        """])
        try await client.start()
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(.dataTransfer("preview", good)) }
        _ = await client.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_TRANSFER_TARGET"] == "1"))
    func signedModelReviewsCSVAndCreatesExactNativeRows() async throws {
        let helper = URL(fileURLWithPath: try #require(ProcessInfo.processInfo.environment["DBEER_TEST_HELPER"]))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: directory) }
        let target = directory.appendingPathComponent("chosen destination.duckdb")
        let readonly = settings(target.path, managed: false)
        let creator = BackendClient(executableURL: helper)
        do {
            try await creator.start()
            let creation = try await creator.request(.duckDBCreate(readonly))
            try #require(creation.type == "duckdb.create.result")
        } catch {
            _ = await creator.shutdown()
            throw error
        }
        _ = await creator.shutdown()
        let original = try Data(contentsOf: target)
        let profile = SavedConnection(name: "DuckDB destination fixture", settings: settings(target.path, managed: true))
        var approved = false
        let model = DataTransferModel(profiles: [profile], resolve: { profile, _ in profile.settings(password: "") },
            current: { $0 == profile }, authorize: { target, preview in
                approved && target.id == profile.id && preview.state == "ready" && preview.rowsRead == 3
            }, factory: { DataTransferHelperBackend(executableURL: helper, scratchParentURL: directory) })
        let verification = WorkspaceModel(helperFactory: { BackendClient(executableURL: helper) })
        do {
            model.targetID = profile.id
            model.targetTable = "reviewed_csv"
            try #require(model.targetSchema == "main" && model.sourceProfiles.isEmpty)
            let csv = #"""
            id,amount,payload,note
            -9223372036854775808,12345678901234567890123456789.012345678,AP8=,NULL
            0,\N,"",""
            9223372036854775807,-1.12,\N,\N
            """#
            await model.loadCSV(Data(csv.utf8), name: "reviewed.csv")
            await model.describe()
            try #require(model.reply?.state == "described", Comment(rawValue: model.error ?? "No CSV description"))
            let binary = try #require(model.columns.firstIndex { $0.name == "payload" })
            model.columns[binary].type = "binary"
            await model.preview()
            try #require(model.canApply, Comment(rawValue: model.error ?? "No DuckDB destination preview"))
            #expect(model.reply?.sql?.contains("DECIMAL(38,9)") == true)
            await model.apply()
            let unchanged = try Data(contentsOf: target)
            #expect(model.canApply && model.reply?.tableCreated == false && unchanged == original)
            approved = true
            await model.apply()
            try #require(model.reply?.state == "completed", Comment(rawValue: model.error ?? "No verified DuckDB apply receipt"))
            #expect(model.reply?.rowsWritten == 3 && model.reply?.tableCreated == true)

            await model.close()
            await verification.start(startupConnection: .success(readonly))
            try #require(verification.connectionState == .connected)
            let observed = await verification.run(sql: "SELECT id, amount, payload, note FROM main.reviewed_csv ORDER BY id")
            let expected: [[String?]] = [
                ["-9223372036854775808", "12345678901234567890123456789.012345678", "AP8=", "NULL"],
                ["0", nil, "", ""], ["9223372036854775807", "-1.120000000", nil, nil],
            ]
            #expect(observed?.reply?.rows == expected)
        } catch {
            await model.close()
            await verification.shutdown()
            throw error
        }
        await verification.shutdown()
    }
}
