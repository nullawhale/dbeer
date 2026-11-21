import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBTransferSourceTests {
    @Test func duckDBIsOnlyAnOrdinaryReadOnlySourceAndRequiresNegotiation() async throws {
        struct Fixture: Decodable { var version: Int; var capability: String; var describe: BackendCommand }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-transfer-source-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        let request = try #require(fixture.describe.transfer)
        let source = try #require(request.source?.connection)
        let target = try #require(request.target?.connection)
        #expect(fixture.version == BackendProtocol.version && fixture.capability == DuckDBTransferSourceAdmission.capability)
        #expect(request.valid(for: "transfer.describe"))
        var managed = source
        managed.policy.readOnly = false
        managed.duckdb?.reviewedWrites = true
        var forged = request
        forged.source?.connection = managed
        #expect(!forged.valid(for: "transfer.describe"))
        forged = request
        forged.source?.connection.duckdbFileIdentity = .init(device: "1", inode: "2")
        #expect(!forged.valid(for: "transfer.describe"))
        forged = request
        forged.target = request.source
        #expect(!forged.valid(for: "transfer.describe"))

        let selected = SavedConnection(name: "DuckDB fixture", settings: source)
        let reviewedWriter = SavedConnection(name: "Managed fixture", settings: managed)
        let destination = SavedConnection(name: "Server fixture", settings: target)
        let model = DataTransferModel(profiles: [selected, reviewedWriter, destination], resolve: { profile, _ in profile.settings(password: "") },
            current: { _ in true }, authorize: { _, _ in false })
        #expect(model.sourceProfiles.map(\.id) == [selected.id, destination.id])
        #expect(model.targetProfiles.map(\.id) == [reviewedWriter.id, destination.id])
        model.mode = "table"; model.sourceID = selected.id; model.sourceSchema = "main"; model.sourceTable = "reviewed_rows"
        #expect(model.targetProfiles.map(\.id) == [destination.id])
        model.targetID = selected.id; model.targetTable = "new_rows"
        #expect(!model.canDescribe)
        model.targetID = destination.id
        #expect(model.canDescribe)

        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        for line in sys.stdin:
            command=json.loads(line)
            reply=dict(requestId=command['requestId'])
            if command['type']=='hello':
                reply.update(type='hello.ack',protocolVersion=6,capabilities=['dataTransferV1','duckdbReadOnlyV1'])
            elif command['type']=='shutdown': reply.update(type='shutdown.ack')
            else: raise RuntimeError('unexpected unnegotiated transfer')
            print(json.dumps(reply),flush=True)
            if command['type']=='shutdown': break
        """])
        try await client.start()
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(.dataTransfer("describe", request)) }
        _ = await client.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_TRANSFER_SWIFT"] == "1"))
    func signedModelTransfersReviewedValuesToNewPostgresTable() async throws {
        let environment = ProcessInfo.processInfo.environment
        let path = try #require(environment["DBEER_TEST_DUCKDB_TRANSFER_SOURCE"])
        let dsn = try #require(URLComponents(string: environment["DBEER_TEST_DSN"] ?? ""))
        let host = try #require(dsn.host)
        let user = try #require(dsn.user)
        let password = try #require(dsn.password)
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let helper = root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let sourceURL = URL(fileURLWithPath: path)
        let original = try Data(contentsOf: sourceURL)
        let source = SavedConnection(name: "DuckDB transfer fixture", settings: .init(host: "", port: 0, database: "",
            user: "", password: "", sslMode: "disable", engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: path)))
        let settings = ConnectionSettings(host: host, port: dsn.port ?? 5432, database: String(dsn.path.dropFirst()),
            user: user, password: password, sslMode: "disable", engine: .postgresql)
        let target = SavedConnection(name: "PostgreSQL transfer fixture", settings: settings)
        let name = "duckdb_transfer_" + UUID().uuidString.replacingOccurrences(of: "-", with: "").lowercased()
        let model = DataTransferModel(profiles: [source, target], resolve: { profile, _ in
            profile.settings(password: profile.id == target.id ? password : "")
        }, current: { profile in profile == source || profile == target }, authorize: { profile, preview in
            profile.id == target.id && preview.state == "ready" && preview.rowsRead == 1
        }, factory: { DataTransferHelperBackend(executableURL: helper) })
        let verification = WorkspaceModel(helperFactory: { BackendClient(executableURL: helper) })
        do {
            model.mode = "table"
            model.sourceID = source.id
            model.sourceSchema = "main"
            model.sourceTable = "reviewed_rows"
            model.targetID = target.id
            model.targetSchema = "public"
            model.targetTable = name
            await model.describe()
            try #require(model.reply?.state == "described", Comment(rawValue: model.error ?? "The source description failed."))
            #expect(model.columns.map(\.type) == ["integer", "decimal", "binary", "text"])
            await model.preview()
            try #require(model.canApply, Comment(rawValue: model.error ?? "The transfer preview failed."))
            #expect(model.reply?.rowsRead == 1 && model.reply?.tableCreated == false)
            await model.apply()
            try #require(model.reply?.rowsWritten == 1 && model.reply?.tableCreated == true,
                         Comment(rawValue: model.error ?? "The destination write did not complete."))

            await verification.start(startupConnection: .success(settings))
            try #require(verification.connectionState == .connected)
            let observed = await verification.run(sql: "SELECT id::text, amount::text, encode(payload, 'hex'), note FROM public.\(name)")
            #expect(observed?.reply?.rows == [["1", "7.500000000000000000", "00ff", nil]])
            #expect(try Data(contentsOf: sourceURL) == original)
        } catch {
            await model.close()
            await verification.shutdown()
            throw error
        }
        await model.close()
        await verification.shutdown()
    }
}
