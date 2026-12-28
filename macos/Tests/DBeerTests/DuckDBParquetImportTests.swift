import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBParquetImportTests {
    private var root: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private struct Fixture: Decodable {
        let version: Int
        let capability: String
        let describe: BackendCommand
        let preview: BackendCommand
    }

    @Test func sharedParquetTransferRequiresAFileAndDedicatedCapability() async throws {
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-transfer-parquet-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        #expect(fixture.version == BackendProtocol.version && fixture.capability == DuckDBTransferTargetAdmission.parquetCapability)
        let describe = try #require(fixture.describe.transfer)
        let preview = try #require(fixture.preview.transfer)
        #expect(describe.valid(for: "transfer.describe") && preview.valid(for: "transfer.preview"))
        #expect(describe.duckDBParquet?.valid == true && describe.duckDBParquet == preview.duckDBParquet)
        #expect(preview.columns?.first?.parquetNativeType == "INTEGER")
        var changed = preview
        changed.sourceDigest = nil
        #expect(!changed.valid(for: "transfer.preview"))
        changed = preview
        changed.rows = []
        #expect(!changed.valid(for: "transfer.preview"))
        changed = preview
        changed.mode = "csv"
        #expect(!changed.valid(for: "transfer.preview"))
        changed = preview
        changed.duckDBParquet = nil
        #expect(!changed.valid(for: "transfer.preview"))
        changed = preview
        changed.columns?[1].duckDBInteger32 = true
        #expect(!changed.valid(for: "transfer.preview"))
        let script = """
        import json,sys
        for line in sys.stdin:
            command=json.loads(line)
            reply=dict(requestId=command["requestId"])
            if command["type"]=="hello":
                reply.update(type="hello.ack",protocolVersion=6,capabilities=["dataTransferV1","duckdbTransferTargetV1","duckdbTransferAppendV1"])
            elif command["type"]=="shutdown": reply.update(type="shutdown.ack")
            else: raise RuntimeError("legacy owner received a Parquet import")
            print(json.dumps(reply),flush=True)
            if command["type"]=="shutdown": break
        """
        let legacy = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", script])
        try await legacy.start()
        await #expect(throws: BackendRequestError.invalidCommand) { try await legacy.request(.dataTransfer("describe", describe)) }
        _ = await legacy.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_PARQUET_IMPORT"] != nil))
    func signedModelCreatesThenAppendsOnlyTheSelectedParquetRows() async throws {
        try await transfer(append: false)
        try await transfer(append: true)
    }

    private func transfer(append: Bool) async throws {
        let env = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_APPEND_FILE"]))
        let input = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_PARQUET_IMPORT"]))
        let directory = root.appendingPathComponent("build/duckdb-parquet-import/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let source = directory.appendingPathComponent("selected '[file]'.parquet")
        let database = directory.appendingPathComponent("chosen destination.duckdb")
        try FileManager.default.copyItem(at: input, to: source)
        try FileManager.default.copyItem(at: seed, to: database)
        let original = try Data(contentsOf: database)
        func settings(_ managed: Bool) -> ConnectionSettings {
            .init(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable", engine: .duckdb,
                policy: .init(environment: .development, readOnly: !managed), duckdb: .init(path: database.path, reviewedWrites: managed))
        }
        let profile = SavedConnection(name: "Parquet destination", settings: settings(true))
        var confirmed = false
        var approvals = 0
        var changes = 0
        let model = DataTransferModel(profiles: [profile], resolve: { profile, _ in profile.settings(password: "") },
            current: { $0 == profile }, authorize: { target, review in
                approvals += 1
                return confirmed && target.id == profile.id && review.state == "ready" && review.rowsRead == 123 &&
                    (review.duckDBAppend != nil) == append && review.sql?.contains("INTEGER") == true
            }, factory: { DataTransferHelperBackend(executableURL: helper, scratchParentURL: directory) },
            changed: { _ in changes += 1 })
        let verification = WorkspaceModel(helperFactory: { BackendClient(executableURL: helper) })
        let table = append ? "ledger" : "imported"
        do {
            model.mode = "parquet"
            model.targetID = profile.id
            model.targetTable = table
            model.appendToExisting = append
            #expect(!model.canDescribe && !model.canApply)
            model.loadParquet(source)
            try #require(model.canDescribe && !model.canPreview)
            await model.describe()
            try #require(model.canPreview, Comment(rawValue: model.error ?? "Parquet description unavailable"))
            #expect(model.headers == ["id", "amount", "payload", "note", "active"])
            #expect(model.reply?.rowsRead == 123 && model.reply?.columns?.first?.parquetNativeType == "INTEGER")
            await model.preview()
            try #require(model.canApply, Comment(rawValue: model.error ?? "Parquet preview unavailable"))
            await model.apply()
            #expect(approvals == 1 && model.canApply && changes == 0)
            confirmed = true
            if !append {
                try FileManager.default.setAttributes([.modificationDate: Date(timeIntervalSince1970: 12)], ofItemAtPath: source.path)
                await model.apply()
                #expect(!model.hasUnknownOutcome && !model.canApply && model.reply?.state == "failed" && changes == 0)
                #expect(try Data(contentsOf: database) == original)
                await model.describe()
                await model.preview()
                try #require(model.canApply, Comment(rawValue: model.error ?? "A fresh Parquet review was unavailable"))
            }
            await model.apply()
            try #require(model.reply?.state == "completed", Comment(rawValue: model.error ?? model.reply?.message ?? "Parquet import failed"))
            #expect(!model.canApply && model.reply?.tableCreated == !append && model.reply?.rowsWritten == 123 && changes == 1)
            await model.apply()
            #expect(approvals == (append ? 2 : 3) && changes == 1)
            await model.close()
            await verification.start(startupConnection: .success(settings(false)))
            try #require(verification.connectionState == .connected)
            let sample = await verification.run(sql: "SELECT id, amount, payload, note, active FROM main.\(table) WHERE id BETWEEN 2 AND 4 ORDER BY id")
            let expected: [[String?]] = [
                ["2", "12345678901234567890123456789.012345600", "AP8=", "NULL", "true"],
                ["3", "12345678901234567890123456789.012345600", "", "", "false"],
                ["4", "12345678901234567890123456789.012345600", nil, nil, nil]
            ]
            #expect(sample?.reply?.rows == expected)
            let count = await verification.run(sql: "SELECT count(*) FROM main.\(table)")
            #expect(count?.reply?.rows == [[append ? "124" : "123"]])
            #expect(try Data(contentsOf: input) == Data(contentsOf: source))
        } catch {
            await model.close()
            await verification.shutdown()
            throw error
        }
        await verification.shutdown()
    }
}
