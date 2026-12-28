import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBScalarDataComparisonTests {
    private struct Fixture: Decodable {
        let scalarKeysCapability: String
        let scalarKeysDescribe: BackendCommand
        let scalarKeysStart: BackendCommand
        let scalarKeysDescriptors: DataComparisonDescriptors
        let scalarKeysSummary: DataComparisonSummary
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    @Test func sharedWireRequiresCompleteOrderedKeysAndAnOptedInOwner() async throws {
        let path = repository.appendingPathComponent("protocol/fixtures/duckdb-data-comparison-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: path))
        let admission = DuckDBDataComparisonAdmission.self
        let describe = try #require(fixture.scalarKeysDescribe.dataComparison)
        let start = try #require(fixture.scalarKeysStart.dataComparison)
        let mappings = try #require(start.columns)
        let descriptors = fixture.scalarKeysDescriptors
        #expect(fixture.scalarKeysCapability == admission.scalarKeysCapability)
        #expect(describe.duckDBScalarKeys == true && start.duckDBScalarKeys == true)
        #expect(describe.valid(for: "data.describe") && start.valid(for: "data.start"))
        #expect(descriptors.valid && fixture.scalarKeysSummary.valid)
        #expect(fixture.scalarKeysSummary.keyColumns == mappings.filter(\.key).count)
        #expect(!admission.descriptor(descriptors.source))
        #expect(admission.descriptor(descriptors.source, scalarKeys: true))
        #expect(admission.mappings(mappings, descriptors: descriptors))
        #expect(!admission.mappings(Array(mappings.reversed()), descriptors: descriptors))
        let firstKeyIndex = mappings.firstIndex(where: \.key)
        let firstKey = try #require(firstKeyIndex)
        var partial = mappings
        partial.remove(at: firstKey)
        #expect(!admission.mappings(partial, descriptors: descriptors))
        var mismatched = descriptors
        let firstTargetOrdinal = try #require(mismatched.target.columns.firstIndex { $0.primaryKey == 1 })
        mismatched.target.columns[firstTargetOrdinal].nativeType = "BIGINT"
        mismatched.target.columns[firstTargetOrdinal].typeLabel = "BIGINT"
        #expect(mismatched.valid && !admission.mappings(mappings, descriptors: mismatched))
        var gapped = descriptors.source
        let firstOrdinal = try #require(gapped.columns.firstIndex { $0.primaryKey == 1 })
        gapped.columns[firstOrdinal].primaryKey = 32
        #expect(!admission.descriptor(gapped, scalarKeys: true))
        var legacy = describe
        legacy.duckDBScalarKeys = nil
        var forged = start
        forged.duckDBScalarKeys = nil
        #expect(!forged.valid(for: "data.start"))
        forged.duckDBScalarKeys = false
        #expect(!forged.valid(for: "data.start"))
        #expect(!DataComparisonRequest(jobId: "job", duckDBScalarKeys: true).valid(for: "data.status"))

        let encodedDescriptors = String(decoding: try JSONEncoder().encode(descriptors), as: UTF8.self)
        let older = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        for line in sys.stdin:
            command=json.loads(line)
            reply={'requestId':command['requestId']}
            if command['type']=='hello':
                reply.update(type='hello.ack',protocolVersion=6,capabilities=['dataComparisonV1','duckdbDataComparisonV1','duckdbReadOnlyV1'])
            elif command['type']=='data.describe':
                assert 'duckDBScalarKeys' not in command['dataComparison']
                reply.update(type='data.describe.result',dataComparison={'jobId':'legacy','state':'pending'})
            elif command['type']=='data.status':
                reply.update(type='data.status.result',dataComparison={'jobId':'legacy','state':'completed','descriptors':json.loads(sys.argv[1])})
            elif command['type']=='shutdown': reply.update(type='shutdown.ack')
            else: raise RuntimeError('unnegotiated report')
            print(json.dumps(reply),flush=True)
            if command['type']=='shutdown': break
        """, encodedDescriptors])
        try await older.start()
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await older.request(.compareData("describe", describe))
        }
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await older.request(.compareData("start", start))
        }
        let pending = try await older.request(.compareData("describe", legacy))
        #expect(pending.dataComparison?.jobId == "legacy")
        await #expect(throws: BackendTransportError(.invalidMessage)) {
            try await older.request(.compareData("status", .init(jobId: "legacy")))
        }
        _ = await older.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_SCALAR_DATA_COMPARISON"] == "1"))
    func normalModelAlignsAllSixScalarKeyPartsInDeclaredOrder() async throws {
        let environment = ProcessInfo.processInfo.environment
        let source = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_SCALAR_DATA_SOURCE"]))
        let target = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_SCALAR_DATA_TARGET"]))
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let before = try [Data(contentsOf: source), Data(contentsOf: target)]
        func profile(_ url: URL) -> SavedConnection {
            .init(name: url.lastPathComponent, settings: .init(host: "", port: 0, database: "", user: "", password: "",
                sslMode: "disable", engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: url.path)))
        }
        let left = profile(source), right = profile(target)
        let model = DataComparisonModel(profiles: [left, right], resolve: { profile, _ in profile.settings(password: "") },
            factory: { DataComparisonHelperBackend(executableURL: executable) })
        model.sourceID = left.id
        model.targetID = right.id
        model.sourceTable = .init(schema: "main", name: "samples")
        model.targetTable = model.sourceTable
        do {
            await model.readMetadata()
            for _ in 0..<100 where model.isWorking { try await Task.sleep(for: .milliseconds(50)) }
            try #require(model.canCompare, Comment(rawValue: model.error ?? "Scalar key metadata unavailable"))
            let mappings = model.requestedMappings.filter(\.key)
            #expect(mappings.map(\.source) == ["shard", "flag", "token", "price", "code", "stamp"])
            #expect(mappings.map(\.target) == ["shard", "flag", "token", "price", "masked_code", "sequence"])
            let textKey = try #require(model.mappings.firstIndex { $0.source == "code" })
            model.mappings[textKey].key = false
            #expect(!model.canCompare)
            model.mappings[textKey].key = true
            try #require(model.canCompare)
            await model.compare()
            for _ in 0..<100 where model.isWorking || model.phase == .completed && model.page == nil {
                try await Task.sleep(for: .milliseconds(50))
            }
            let summary = try #require(model.summary, Comment(rawValue: model.error ?? "Missing scalar comparison summary"))
            #expect(summary.keyColumns == 6 && summary.comparison.complete && !model.canGeneratePlan)
            #expect(summary.comparison.equalRows == 1 && summary.comparison.changedRows == 1)
            let row = try #require(model.page?.rows.first { $0.kind == "changed" })
            func cell(_ name: String) throws -> ResultComparisonCell {
                let mapping = try #require(model.capturedMappings.firstIndex { $0.source == name })
                return try #require(row.cells.first { $0.mapping == mapping })
            }
            let payload = try cell("payload")
            #expect(payload.different && payload.left?.preview == "before" && payload.right?.preview == "after")
            #expect(try cell("shard").left?.preview == "-2147483648")
            #expect(try cell("flag").left?.preview == "true")
            #expect(try cell("stamp").left?.preview == "-9223372036854775808")
            #expect(try cell("price").left?.preview == "123456789012345678.12345678901234567890")
            let code = try #require(try cell("code").left)
            await model.inspect(code, title: "Exact code")
            #expect(model.valueChunk?.data == Data("a\0z".utf8))
            let token = try #require(try cell("token").left)
            await model.inspect(token, title: "Exact token", encoding: "base64")
            #expect(model.valueChunk?.data == Data("AID/".utf8))
        } catch {
            await model.close()
            throw error
        }
        await model.close()
        #expect(try [Data(contentsOf: source), Data(contentsOf: target)] == before)
    }
}
