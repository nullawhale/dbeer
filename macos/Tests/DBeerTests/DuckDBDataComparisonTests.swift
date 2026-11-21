import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBDataComparisonTests {
    private func settings(_ path: String, writable: Bool = false) -> ConnectionSettings {
        .init(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable", engine: .duckdb,
              policy: .init(readOnly: !writable), duckdb: .init(path: path, reviewedWrites: writable))
    }

    private var root: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    @Test func pairedWireRequiresNegotiatedReadOnlyScope() async throws {
        struct Fixture: Decodable { var version: Int; var capability: String; var describe: BackendCommand; var start: BackendCommand }
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-data-comparison-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        let descriptor = try #require(fixture.describe.dataComparison)
        let request = try #require(fixture.start.dataComparison)
        #expect(fixture.version == BackendProtocol.version && fixture.capability == DuckDBDataComparisonAdmission.capability)
        #expect(descriptor.valid(for: "data.describe"))
        #expect(request.valid(for: "data.start"))
        var forged = request
        forged.target?.connection = settings("/synthetic/target.duckdb", writable: true)
        #expect(!forged.valid(for: "data.start"))
        forged = request
        forged.source?.connection.duckdbFileIdentity = .init(device: "1", inode: "2")
        #expect(!forged.valid(for: "data.start"))
        forged = request
        forged.source?.filters = [.init(column: "value", operator: "isNull")]
        #expect(!forged.valid(for: "data.start"))
        forged = request
        forged.columns?[1].key = true
        #expect(!forged.valid(for: "data.start"))

        let unsupported = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        for line in sys.stdin:
            command=json.loads(line)
            reply=dict(requestId=command['requestId'])
            if command['type']=='hello':
                reply.update(type='hello.ack',protocolVersion=6,capabilities=['dataComparisonV1','duckdbReadOnlyV1'])
            elif command['type']=='shutdown': reply.update(type='shutdown.ack')
            else: raise RuntimeError('unnegotiated native report')
            print(json.dumps(reply),flush=True)
            if command['type']=='shutdown': break
        """])
        try await unsupported.start()
        await #expect(throws: BackendRequestError.invalidCommand) { try await unsupported.request(.compareData("describe", descriptor)) }
        await #expect(throws: BackendRequestError.invalidCommand) { try await unsupported.request(.compareData("start", request)) }
        _ = await unsupported.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_DATA_COMPARISON"] == "1"))
    func normalModelReadsTwoFilesAndRetainsExactPartialReport() async throws {
        let environment = ProcessInfo.processInfo.environment
        let sourcePath = try #require(environment["DBEER_TEST_DUCKDB_DATA_SOURCE"])
        let targetPath = try #require(environment["DBEER_TEST_DUCKDB_DATA_TARGET"])
        let sourceURL = URL(fileURLWithPath: sourcePath)
        let targetURL = URL(fileURLWithPath: targetPath)
        let beforeSource = try Data(contentsOf: sourceURL)
        let beforeTarget = try Data(contentsOf: targetURL)
        let executable = environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let source = SavedConnection(name: "Source DuckDB", settings: settings(sourcePath))
        let target = SavedConnection(name: "Target DuckDB", settings: settings(targetPath))
        let writable = SavedConnection(name: "Managed DuckDB", settings: settings(sourcePath, writable: true))
        let model = DataComparisonModel(profiles: [source, target, writable], resolve: { profile, _ in profile.settings(password: "") },
            factory: { DataComparisonHelperBackend(executableURL: executable) })
        model.sourceID = source.id
        model.targetID = target.id
        model.sourceTable = .init(schema: "main", name: "items")
        model.targetTable = .init(schema: "main", name: "items")
        model.sourceLimit = 1
        model.targetLimit = 1
        do {
            #expect(model.profiles.map(\.id) == [source.id, target.id])
            try #require(model.canDescribe)
            await model.readMetadata()
            for _ in 0..<100 where model.isWorking {
                try await Task.sleep(for: .milliseconds(50))
            }
            try #require(model.canCompare, Comment(rawValue: model.error ?? "Native metadata unavailable"))
            #expect(model.requestedMappings.filter(\.key) == [.init(source: "key_col", target: "key_col", key: true)])
            await model.compare()
            for _ in 0..<100 where model.isWorking || model.phase == .completed && model.page == nil {
                try await Task.sleep(for: .milliseconds(50))
            }
            let summary = try #require(model.summary, Comment(rawValue: model.error ?? "Native report unavailable"))
            #expect(!summary.comparison.complete && !summary.comparison.fullEquality && !model.canGeneratePlan)
            #expect(summary.source.storedRows == 1 && summary.source.observedAtLeast == 2 && summary.target.observedAtLeast == 2)
            #expect(summary.source.partialReasons == ["readLimit"] && summary.target.rendering == DuckDBDataComparisonAdmission.rendering)
            let row = try #require(model.page?.rows.first { $0.kind == "changed" })
            #expect(row.cells.map(\.left?.preview) == ["-9223372036854775808", "12345678901234567890.123456789012345678", "AAD/", "NULL"])
            let blob = try #require(row.cells.first { $0.mapping == 2 }?.left)
            await model.inspect(blob, title: "bytes", encoding: "base64")
            #expect(model.valueChunk?.data == Data("AAD/".utf8))
        } catch {
            await model.close()
            throw error
        }
        await model.close()
        #expect(try Data(contentsOf: sourceURL) == beforeSource)
        #expect(try Data(contentsOf: targetURL) == beforeTarget)
    }
}
