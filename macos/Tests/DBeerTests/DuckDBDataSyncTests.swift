import Foundation
import Testing
@testable import DBeer

private actor LostDataReceipt: DataComparisonBackend {
    let helper: DataComparisonHelperBackend
    init(_ executable: URL) { helper = DataComparisonHelperBackend(executableURL: executable) }

    func begin(_ operation: String, _ request: DataComparisonRequest) async throws -> DataComparisonResponse {
        try await helper.begin(operation, request)
    }

    func request(_ operation: String, _ request: DataComparisonRequest) async throws -> DataComparisonResponse {
        let result = try await helper.request(operation, request)
        if operation == "duckdbApply", result.duckDBReview?.outcome == "applied" {
            throw BackendTransportError(.invalidMessage)
        }
        return result
    }

    func shutdown() async { await helper.shutdown() }
}

@MainActor
struct DuckDBDataSyncTests {
    private struct Fixture: Decodable {
        let version: Int
        let capability: String
        let describe: BackendCommand
        let start: BackendCommand
        let preview: BackendCommand
        let apply: BackendCommand
        let previewResult: BackendMessage
        let applyResult: BackendMessage
    }

    @Test func pairedWireRequiresAReviewedDestinationAndExactOriginals() async throws {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let bytes = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-data-sync-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: bytes)
        #expect(fixture.version == BackendProtocol.version && fixture.capability == DuckDBDataComparisonAdmission.extendedCapability)
        for command in [fixture.describe, fixture.start, fixture.preview, fixture.apply] {
            #expect(command.dataComparison?.valid(for: command.type) == true)
        }
        var start = try #require(fixture.start.dataComparison)
        start.duckDBExtended = nil
        #expect(!start.valid(for: "data.start"))
        start = try #require(fixture.start.dataComparison)
        start.target?.connection.policy.readOnly = true
        #expect(!start.valid(for: "data.start"))
        start = try #require(fixture.start.dataComparison)
        start.target?.connection.duckdb = start.source?.connection.duckdb
        #expect(!start.valid(for: "data.start"))
        var apply = try #require(fixture.apply.dataComparison)
        apply.confirmed = false
        #expect(!apply.valid(for: "data.duckdbApply"))
        var result = try #require(fixture.previewResult.dataComparison)
        #expect(result.valid(for: "data.duckdbPreview.result"))
        #expect(!result.valid(for: "data.duckdbApply.result"))
        #expect(fixture.applyResult.dataComparison?.valid(for: "data.duckdbApply.result") == true)
        #expect(result.duckDBReview?.reviewDigest == fixture.apply.dataComparison?.reviewDigest)
        result.duckDBReview?.changes?.changes[0].values?[0].value.value = "é\0NULL"
        #expect(!result.valid(for: "data.duckdbPreview.result"))
        let older = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        for line in sys.stdin:
            c=json.loads(line)
            reply=dict(requestId=c['requestId'])
            if c['type']=='hello':
                reply.update(type='hello.ack',protocolVersion=6,capabilities=['dataComparisonV1','duckdbDataComparisonV1','duckdbDataComparisonScalarKeysV1'])
            elif c['type']=='shutdown': reply.update(type='shutdown.ack')
            else: raise RuntimeError('unnegotiated synchronization')
            print(json.dumps(reply),flush=True)
            if c['type']=='shutdown': break
        """])
        try await older.start()
        for command in [fixture.describe, fixture.start, fixture.preview, fixture.apply] {
            await #expect(throws: BackendRequestError.invalidCommand) { try await older.request(command) }
        }
        _ = await older.shutdown()
    }

    @Test func extendedTypesRequireTheNegotiatedScopeAndExactNumericFlags() {
        let types = ["TINYINT", "SMALLINT", "UTINYINT", "USMALLINT", "UINTEGER", "UBIGINT", "HUGEINT", "UHUGEINT",
                     "UUID", "DATE", "TIME", "TIME_NS", "TIMESTAMP_S", "TIMESTAMP_MS", "TIMESTAMP", "TIMESTAMP_NS"]
        let columns = types.enumerated().map { index, type in
            DataComparisonColumn(index: index, name: "value\(index)", nativeType: type, typeLabel: type,
                primaryKey: index == 8 ? 1 : 0, numeric: index < 8, generated: false, identity: false, nullable: index != 8)
        }
        var descriptor = DataComparisonDescriptor(formatVersion: 1, engine: .duckdb, table: .init(schema: "main", name: "samples"),
            columns: columns, digest: String(repeating: "a", count: 64))
        #expect(descriptor.valid)
        #expect(!DuckDBDataComparisonAdmission.descriptor(descriptor, scalarKeys: true))
        #expect(DuckDBDataComparisonAdmission.descriptor(descriptor, scalarKeys: true, extended: true))
        descriptor.columns[8].numeric = true
        #expect(!descriptor.valid)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_SYNC_SOURCE"] != nil),
          arguments: [false, true])
    func signedCompleteComparisonConfirmsChecksBothFilesAndNeverReplays(loseAcknowledgement: Bool) async throws {
        let env = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let seedA = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_SYNC_SOURCE"]))
        let seedB = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_SYNC_TARGET"]))
        let root = seedA.deletingLastPathComponent().appendingPathComponent(UUID().uuidString)
        let fm = FileManager.default
        try fm.createDirectory(at: root, withIntermediateDirectories: false)
        defer { try? fm.removeItem(at: root) }
        let a = root.appendingPathComponent("left.duckdb")
        let b = root.appendingPathComponent("right.duckdb")
        try fm.copyItem(at: seedA, to: a)
        try fm.copyItem(at: seedB, to: b)
        let beforeA = try Data(contentsOf: a)
        let beforeB = try Data(contentsOf: b)
        func profile(_ url: URL, managed: Bool) -> SavedConnection {
            .init(name: url.lastPathComponent, settings: .init(host: "", port: 0, database: "", user: "", password: "",
                sslMode: "disable", engine: .duckdb, policy: .init(readOnly: !managed),
                duckdb: .init(path: url.path, reviewedWrites: managed)))
        }
        let source = profile(a, managed: false)
        let target = profile(b, managed: true)
        let readOnly = profile(b, managed: false)
        var approvals = 0, updates = 0
        let model = DataComparisonModel(profiles: [source, target, readOnly],
            resolve: { profile, _ in profile.settings(password: "") },
            factory: {
                if loseAcknowledgement { return LostDataReceipt(executable) }
                return DataComparisonHelperBackend(executableURL: executable)
            }, confirmDuckDBSync: { destination, text in
                approvals += 1
                #expect(destination.id == target.id)
                #expect(text.contains("Insert 1, update 1, delete 1"))
                #expect(text.contains("340282366920938463463374607431768211455"))
                #expect(text.contains("base64 \"AP8=\"") && text.contains("\"NULL\""))
                if approvals == 1 { return false }
                if approvals == 2 || approvals == 3 {
                    let path = approvals == 2 ? a.path : b.path
                    do { try fm.setAttributes([.modificationDate: Date(timeIntervalSince1970: 1)], ofItemAtPath: path) }
                    catch { Issue.record("Unable to simulate a stale file") }
                }
                return true
            }, changedDuckDB: { profile in
                #expect(profile.id == target.id)
                updates += 1
            })
        model.sourceID = source.id
        model.sourceTable = .init(schema: "main", name: "items")
        model.targetTable = model.sourceTable
        #expect(!model.profiles.contains(target) && model.targetProfiles.contains(target))
        func compare(_ destination: SavedConnection) async throws {
            await model.reset()
            model.targetID = destination.id
            await model.readMetadata()
            for _ in 0..<120 where model.isWorking { try await Task.sleep(for: .milliseconds(50)) }
            try #require(model.canCompare, Comment(rawValue: model.error ?? "Comparison metadata unavailable"))
            #expect(model.requestedMappings.filter(\.key).map(\.source) == ["part", "stamp"])
            await model.compare()
            for _ in 0..<120 where model.isWorking || model.isLoadingPage { try await Task.sleep(for: .milliseconds(50)) }
            try #require(model.summary?.comparison.complete == true, Comment(rawValue: model.error ?? "Comparison unavailable"))
        }
        do {
            try await compare(readOnly)
            #expect(!model.canSynchronizeDuckDB)
            try await compare(target)
            try #require(model.canSynchronizeDuckDB)
            await model.synchronizeDuckDB()
            try #require(approvals == 1 && model.canSynchronizeDuckDB, Comment(rawValue: model.error ?? "Confirmation was not presented"))
            for attempt in 2...3 {
                if attempt == 3 { try await compare(target) }
                await model.synchronizeDuckDB()
                try #require(model.duckDBSyncOutcome == "conflict" && !model.canSynchronizeDuckDB)
                #expect(try Data(contentsOf: b) == beforeB)
            }
            try await compare(target)
            await model.synchronizeDuckDB()
            #expect(model.duckDBSyncOutcome == (loseAcknowledgement ? "unknown" : "applied"))
            #expect(!model.canSynchronizeDuckDB)
            await model.synchronizeDuckDB()
            #expect(approvals == 4 && updates == 1)
            try await compare(readOnly)
            #expect(model.summary?.comparison.fullEquality == true)
            #expect(try Data(contentsOf: a) == beforeA)
        } catch {
            await model.close()
            throw error
        }
        await model.close()
    }
}
