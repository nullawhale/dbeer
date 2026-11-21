import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBSchemaComparisonTests {
    private func settings(_ path: String, managed: Bool = false) -> ConnectionSettings {
        .init(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable", engine: .duckdb,
              policy: .init(readOnly: !managed), duckdb: .init(path: path, reviewedWrites: managed))
    }

    @Test func acceptsOnlyTwoOrdinaryFilesAndNegotiatedHelper() async throws {
        struct Fixture: Decodable { var version: Int; var capability: String; var start: BackendCommand }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-schema-comparison-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        let request = try #require(fixture.start.schemaComparison)
        let source = try #require(request.source?.connection)
        #expect(fixture.version == BackendProtocol.version && fixture.capability == DuckDBSchemaComparisonAdmission.capability)
        #expect(request.valid(for: "schema.start"))
        var forged = request
        forged.target?.connection = settings("/fixtures/target.duckdb", managed: true)
        #expect(!forged.valid(for: "schema.start"))
        forged = request
        forged.source?.connection?.duckdbFileIdentity = .init(device: "1", inode: "2")
        #expect(!forged.valid(for: "schema.start"))
        let bundle = SchemaComparisonRequest(source: .init(connection: source), schemas: ["main"])
        #expect(bundle.valid(for: "schema.bundle.start"))

        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        for line in sys.stdin:
            command=json.loads(line)
            reply=dict(requestId=command['requestId'])
            if command['type']=='hello':
                reply.update(type='hello.ack',protocolVersion=6,capabilities=['schemaComparisonV1','duckdbReadOnlyV1'])
            elif command['type']=='shutdown': reply.update(type='shutdown.ack')
            else: raise RuntimeError('unexpected DuckDB comparison request')
            print(json.dumps(reply),flush=True)
            if command['type']=='shutdown': break
        """])
        try await client.start()
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(.compareSchema("start", request)) }
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(.compareSchema("bundle.start", bundle)) }
        _ = await client.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_SCHEMA_SOURCE"] != nil ||
        ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_SCHEMA"] == "1"))
    func normalSchemaComparisonReadsTwoOwnedFilesAndPagesDifferences() async throws {
        let environment = ProcessInfo.processInfo.environment
        let sourcePath = try #require(environment["DBEER_TEST_DUCKDB_SCHEMA_SOURCE"])
        let targetPath = try #require(environment["DBEER_TEST_DUCKDB_SCHEMA_TARGET"])
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let executable = environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let source = SavedConnection(name: "Source file", settings: settings(sourcePath))
        let target = SavedConnection(name: "Target file", settings: settings(targetPath))
        let binding = [source, target].compactMap(SessionMonitorProfileBinding.init)
        let model = SchemaComparisonModel(profiles: [source, target], resolve: { $0.settings(password: "") },
            ownedFactory: { SchemaComparisonHelperBackend(owner: $0, client: BackendClient(executableURL: executable)) },
            current: { profiles in profiles.allSatisfy { profile in binding.contains { $0.matches(profile) } } })
        model.sourceID = source.id; model.targetID = target.id
        model.mappings.schemas = [.init(source: "main", target: "main")]
        do {
            try #require(model.canStart)
            await model.start()
            for _ in 0..<100 where model.phase.isWorking || model.phase == .completed && model.page == nil {
                try await Task.sleep(for: .milliseconds(50))
            }
            try #require(model.phase == .completed && model.summary?.engine == "duckdb", Comment(rawValue: model.error ?? "Comparison did not complete"))
            #expect(model.summary?.complete == true && model.summary?.fullEquality == false && model.summary?.changedObjects == 1)
            #expect(model.page?.differences.isEmpty == false && !model.canGeneratePlan)
        } catch {
            await model.close()
            throw error
        }
        await model.close()
    }
}
