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
        struct Fixture: Decodable {
            var version: Int
            var capability: String
            var booleanCapability: String
            var booleanColumn: DataTransferColumn
            var preview: BackendCommand
            var appendCapability: String
            var appendPreview: BackendCommand
            var appendTarget: DuckDBTransferAppend
        }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let bytes = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-transfer-target-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: bytes)
        #expect(fixture.version == BackendProtocol.version && fixture.capability == DuckDBTransferTargetAdmission.capability)
        let good = try #require(fixture.preview.transfer)
        let append = try #require(fixture.appendPreview.transfer)
        let target = fixture.appendTarget
        #expect(fixture.appendCapability == DuckDBTransferTargetAdmission.appendCapability)
        #expect(append.valid(for: "transfer.preview") && append.targetDigest == target.digest)
        #expect(target.matches(append.columns ?? []))
        #expect(target.statement == #"INSERT INTO "destination"."main"."ledger" ("id", "amount") VALUES (CAST(? AS INTEGER), CAST(? AS DECIMAL(38,9)));"#)
        var unbound = append
        unbound.targetDigest = nil
        #expect(!unbound.valid(for: "transfer.preview"))
        var missing = append
        missing.duckDBAppend = nil
        #expect(!missing.valid(for: "transfer.preview"))
        var incompatible = target
        incompatible.nativeTypes[0] = "DOUBLE"
        #expect(!incompatible.valid)
        incompatible = target
        incompatible.columns[0].nullable = true
        #expect(!incompatible.valid)
        incompatible = target
        incompatible.columns[1].scale = 8
        #expect(!incompatible.valid && !target.matches(incompatible.columns))
        let changedApply = DataTransferRequest(jobId: "job", planDigest: target.digest, confirmed: true, duckDBAppend: true)
        #expect(!changedApply.valid(for: "transfer.apply"))
        let destination = try #require(good.target)
        #expect(good.valid(for: "transfer.preview"))
        #expect(fixture.booleanCapability == DuckDBTransferTargetAdmission.booleanCapability)
        var boolean = good
        boolean.columns = [fixture.booleanColumn]
        boolean.rows = [[.init(kind: "text", value: "false")], [.null]]
        #expect(boolean.valid(for: "transfer.preview"))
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

        func legacyClient(_ capability: String) -> BackendClient {
            BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
            import json,sys
            for line in sys.stdin:
                command=json.loads(line)
                reply=dict(requestId=command["requestId"])
                if command["type"]=="hello":
                    reply.update(type="hello.ack",protocolVersion=6,capabilities=["dataTransferV1","\(capability)"])
                elif command["type"]=="shutdown": reply.update(type="shutdown.ack")
                else: raise RuntimeError("DuckDB target request reached an incompatible helper")
                print(json.dumps(reply),flush=True)
                if command["type"]=="shutdown": break
            """])
        }
        let client = legacyClient(DuckDBTransferSourceAdmission.capability)
        try await client.start()
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(.dataTransfer("preview", good)) }
        _ = await client.shutdown()

        let legacy = legacyClient(DuckDBTransferTargetAdmission.capability)
        try await legacy.start()
        #expect(await legacy.supportsDuckDBTransferBooleanTarget() == false)
        await #expect(throws: BackendRequestError.invalidCommand) { try await legacy.request(.dataTransfer("preview", boolean)) }
        await #expect(throws: BackendRequestError.invalidCommand) { try await legacy.request(.dataTransfer("preview", append)) }
        _ = await legacy.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_APPEND_FILE"] != nil))
    func signedModelAppendsOnlyToTheReviewedDestination() async throws {
        let environment = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let original = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_APPEND_FILE"]))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("existing destination.duckdb")
        try FileManager.default.copyItem(at: original, to: file)
        let bytes = try Data(contentsOf: file)
        let profile = SavedConnection(name: "Append destination", settings: settings(file.path, managed: true))
        var approved = false
        var decisions = 0
        var changes = 0
        let model = DataTransferModel(profiles: [profile], resolve: { profile, _ in profile.settings(password: "") },
            current: { $0 == profile }, authorize: { target, preview in
                decisions += 1
                return approved && target.id == profile.id && preview.state == "ready" && preview.rowsRead == 2 &&
                    preview.duckDBAppend?.rows == 1 && preview.sql?.hasPrefix("INSERT INTO ") == true
            }, factory: { DataTransferHelperBackend(executableURL: helper, scratchParentURL: directory) },
            changed: { _ in changes += 1 })
        let verification = WorkspaceModel(helperFactory: { BackendClient(executableURL: helper) })
        do {
            model.targetID = profile.id
            model.targetTable = "ledger"
            #expect(!model.appendToExisting)
            model.appendToExisting = true
            await model.loadCSV(Data("id,amount,payload,note,active\n1,0,AP8=,conflict,true".utf8), name: "conflict.csv")
            await model.describe()
            try #require(model.canPreview, Comment(rawValue: model.error ?? "No existing target description"))
            await model.preview()
            #expect(model.reply?.state == "failed" && !model.canApply && decisions == 0)
            let csv = #"""
            renamed,active,payload,amount,id
            NULL,true,AP8=,12345678901234567890123456789.012345678,-2147483648
            "",\N,"",-0.000000001,2147483647
            """#
            await model.loadCSV(Data(csv.utf8), name: "append.csv")
            await model.describe()
            let destination = try #require(model.appendTarget, Comment(rawValue: model.error ?? "Missing destination metadata"))
            #expect(destination.primaryKey == [0] && destination.rows == 1 && destination.nativeTypes.first == "INTEGER")
            #expect(model.columns.map(\.sourceIndex) == [4, 3, 2, -1, 1] && !model.canPreview)
            model.mapAppendColumn(3, to: 4)
            #expect(!model.canPreview)
            model.mapAppendColumn(3, to: 0)
            try #require(model.canPreview)
            await model.preview()
            try #require(model.canApply, Comment(rawValue: model.error ?? "Append preview unavailable"))
            #expect(model.reply?.sql == destination.statement)
            model.mapAppendColumn(3, to: -1)
            #expect(!model.canApply && !model.canPreview)
            model.mapAppendColumn(3, to: 0)
            await model.preview()
            await model.apply()
            #expect(model.canApply && decisions == 1 && changes == 0)
            #expect(try Data(contentsOf: file) == bytes)
            approved = true
            await model.apply()
            try #require(model.reply?.state == "completed", Comment(rawValue: model.error ?? "Append receipt unavailable"))
            #expect(model.reply?.tableCreated == false && model.reply?.rowsWritten == 2 && !model.canApply)
            await model.apply()
            #expect(decisions == 2 && changes == 1 && !model.hasUnknownOutcome)
            await model.close()
            await verification.start(startupConnection: .success(settings(file.path, managed: false)))
            try #require(verification.connectionState == .connected)
            let result = await verification.run(sql: "SELECT id, amount, payload, note, active FROM main.ledger ORDER BY id")
            let expected: [[String?]] = [
                ["-2147483648", "12345678901234567890123456789.012345678", "AP8=", "NULL", "true"],
                ["1", "1.250000000", "AQ==", "original", "true"], ["2147483647", "-0.000000001", "", "", nil]
            ]
            #expect(result?.reply?.rows == expected)
        } catch {
            await model.close()
            await verification.shutdown()
            throw error
        }
        await verification.shutdown()
        #expect(try Data(contentsOf: original) == bytes)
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
            id,amount,payload,note,active
            -9223372036854775808,12345678901234567890123456789.012345678,AP8=,NULL,true
            0,\N,"","",false
            9223372036854775807,-1.12,\N,\N,\N
            """#
            await model.loadCSV(Data(csv.utf8), name: "reviewed.csv")
            await model.describe()
            try #require(model.reply?.state == "described", Comment(rawValue: model.error ?? "No CSV description"))
            let binary = try #require(model.columns.firstIndex { $0.name == "payload" })
            model.columns[binary].type = "binary"
            let boolean = try #require(model.columns.firstIndex { $0.name == "active" })
            try #require(model.targetTypes.contains("boolean") && model.columns[boolean].type == "text")
            model.columns[boolean].type = "boolean"
            await model.preview()
            try #require(model.canApply, Comment(rawValue: model.error ?? "No DuckDB destination preview"))
            #expect(model.reply?.sql?.contains("DECIMAL(38,9)") == true)
            #expect(model.reply?.sql?.contains(#""active" BOOLEAN"#) == true)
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
            let observed = await verification.run(sql: "SELECT id, amount, payload, note, active FROM main.reviewed_csv ORDER BY id")
            let expected: [[String?]] = [
                ["-9223372036854775808", "12345678901234567890123456789.012345678", "AP8=", "NULL", "true"],
                ["0", nil, "", "", "false"], ["9223372036854775807", "-1.120000000", nil, nil, nil],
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
