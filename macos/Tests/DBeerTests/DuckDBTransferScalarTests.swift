import Foundation
import Testing
@testable import DBeer

private actor ScalarTransferReceiptBackend: DataTransferBackend {
    enum Scenario: Sendable { case substitutedReview, wrongReceipt, lostCancel, completedCancel }
    private let scenario: Scenario
    private(set) var writes = 0

    init(_ scenario: Scenario) { self.scenario = scenario }

    func begin(_ operation: String, _ request: DataTransferRequest) async throws -> DataTransferReply {
        try await self.request(operation, request)
    }
    func supportsDuckDBScalars() async -> Bool { true }
    func shutdown() async {}
    func request(_ operation: String, _ request: DataTransferRequest) async throws -> DataTransferReply {
        guard request.valid(for: "transfer." + operation) else { throw BackendRequestError.invalidCommand }
        if operation == "apply" { writes += 1 }
        if operation == "cancel", scenario == .lostCancel { throw CancellationError() }
        let state: String
        switch operation {
        case "describe": state = "described"
        case "preview": state = "ready"
        case "apply", "status": state = scenario == .wrongReceipt ? "completed" : "running"
        case "cancel": state = "completed"
        default: state = "closed"
        }
        let changed = scenario == .substitutedReview && state == "ready" || scenario == .wrongReceipt && state == "completed"
        let column = DataTransferColumn(sourceIndex: 0, name: "exact", type: "duckdbUHugeInt", nullable: true)
        let sql = #"CREATE TABLE "destination"."main"."copy" ("exact" UHUGEINT);"#
        return .init(jobId: "scalar-job", state: state, phase: "fixture", columns: [column],
            sql: state == "described" ? nil : changed ? sql + " " : sql,
            planDigest: state == "described" ? nil : String(repeating: "a", count: 64),
            rowsRead: 1, rowsWritten: state == "completed" ? 1 : 0, notices: [],
            tableCreated: state == "completed", outcomeUnknown: false)
    }
}

@MainActor
struct DuckDBTransferScalarTests {
    private struct Fixture: Decodable {
        var version: Int
        var capability: String
        var nativeTypes: [String]
        var previews: [BackendCommand]
    }

    private func fixture() throws -> Fixture {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let bytes = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-transfer-scalars-v1.json"))
        return try JSONDecoder().decode(Fixture.self, from: bytes)
    }

    @Test func exactMappingsRequireTheirOwnCapability() async throws {
        let fixture = try fixture()
        #expect(fixture.version == BackendProtocol.version && fixture.capability == DuckDBTransferScalars.capability)
        let mappings = fixture.previews.flatMap { $0.transfer?.columns ?? [] }
        #expect(mappings.compactMap(\.parquetNativeType) == fixture.nativeTypes)
        #expect(Set(mappings.map(\.type)) == Set(DuckDBTransferScalars.types))
        let integerDecimal = DataTransferColumn(sourceIndex: 0, name: "exact", type: "decimal", nullable: true, precision: 38)
        var explicit = integerDecimal
        explicit.scale = 0
        #expect(DataTransferColumn.sameDuckDBColumns([integerDecimal], [explicit]))
        explicit.scale = 1
        #expect(!DataTransferColumn.sameDuckDBColumns([integerDecimal], [explicit]))
        for command in fixture.previews {
            var payload = try #require(command.transfer)
            #expect(payload.valid(for: "transfer.preview"))
            payload.duckDBScalars = nil
            #expect(!payload.valid(for: "transfer.preview"))
            payload.duckDBScalars = true
            payload.columns?[0].type = "duckdbUUID; DROP TABLE example"
            #expect(!payload.valid(for: "transfer.preview"))
        }
        let apply = DataTransferRequest(jobId: "job", planDigest: String(repeating: "a", count: 64), confirmed: true, duckDBScalars: true)
        #expect(!apply.valid(for: "transfer.apply"))
        let old = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        for line in sys.stdin:
            command=json.loads(line)
            reply=dict(requestId=command["requestId"])
            if command["type"]=="hello":
                reply.update(type="hello.ack",protocolVersion=6,capabilities=["dataTransferV1","duckdbTransferTargetV1"])
            elif command["type"]=="shutdown": reply.update(type="shutdown.ack")
            else: raise RuntimeError("an incompatible helper received an extended transfer")
            print(json.dumps(reply),flush=True)
            if command["type"]=="shutdown": break
        """])
        try await old.start()
        #expect(await old.supportsDuckDBTransferScalars() == false)
        let command = try #require(fixture.previews.first)
        await #expect(throws: BackendRequestError.invalidCommand) { try await old.request(command) }
        _ = await old.shutdown()
    }

    @Test func uncertainAndSubstitutedReceiptsCannotRepeatAWrite() async throws {
        let selected = try #require(try fixture().previews.first?.transfer?.target?.connection)
        let profile = SavedConnection(name: "Reviewed target", settings: selected)
        for scenario in [ScalarTransferReceiptBackend.Scenario.substitutedReview, .wrongReceipt, .lostCancel, .completedCancel] {
            let backend = ScalarTransferReceiptBackend(scenario)
            var decisions = 0
            var changes = 0
            let model = DataTransferModel(profiles: [profile], resolve: { profile, _ in profile.settings(password: "") },
                current: { $0 == profile }, authorize: { _, _ in decisions += 1; return true }, factory: { backend },
                changed: { _ in changes += 1 })
            model.targetID = profile.id
            model.targetTable = "copy"
            await model.loadCSV(Data("exact\n340282366920938463463374607431768211455\n".utf8), name: "exact.csv")
            await model.describe()
            try #require(model.canPreview)
            await model.preview()
            if scenario == .substitutedReview {
                #expect(!model.canApply && model.error != nil)
                await model.apply()
                #expect(await backend.writes == 0)
                await model.close()
                continue
            }
            try #require(model.canApply)
            if scenario == .wrongReceipt {
                await model.apply()
                await model.stop()
                await model.apply()
                await model.close()
            } else {
                let applying = Task { await model.apply() }
                for _ in 0..<300 {
                    if await backend.writes == 1 { break }
                    try await Task.sleep(for: .milliseconds(10))
                }
                await model.close()
                await applying.value
            }
            #expect(model.hasUnknownOutcome == (scenario != .completedCancel))
            #expect(!model.canApply && changes == 1 && decisions == 1)
            #expect(await backend.writes == 1)
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_APPEND_FILE"] != nil))
    func signedCSVPreservesNativeWidthsAndReviewedValues() async throws {
        let env = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_APPEND_FILE"]))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("destination.duckdb")
        try FileManager.default.copyItem(at: seed, to: file)
        for command in try fixture().previews {
            let request = try #require(command.transfer)
            let target = try #require(request.target)
            var settings = target.connection
            settings.duckdb = .init(path: file.path, reviewedWrites: true)
            let profile = SavedConnection(name: "Exact destination", settings: settings)
            var decisions = 0
            let model = DataTransferModel(profiles: [profile], resolve: { profile, _ in profile.settings(password: "") },
                current: { $0 == profile }, authorize: { _, preview in
                    decisions += 1
                    return DataTransferColumn.sameDuckDBColumns(preview.columns, request.columns)
                }, factory: { DataTransferHelperBackend(executableURL: helper, scratchParentURL: directory) })
            do {
                model.targetID = profile.id
                model.targetTable = target.table
                let before = try Data(contentsOf: file)
                let headers = try #require(request.headers)
                let rows = try #require(request.rows)
                let csv = [headers.joined(separator: ",")] + rows.map { row in
                    row.map { $0.value ?? #"\N"# }.joined(separator: ",")
                }
                await model.loadCSV(Data(csv.joined(separator: "\n").utf8), name: "native.csv")
                await model.describe()
                let columns = try #require(request.columns)
                try #require(columns.allSatisfy { model.targetTypes.contains($0.type) })
                model.columns = columns
                await model.preview()
                try #require(model.canApply, Comment(rawValue: model.error ?? "Missing exact preview"))
                #expect(try Data(contentsOf: file) == before)
                await model.apply()
                try #require(model.reply?.state == "completed", Comment(rawValue: model.error ?? "Missing receipt"))
                #expect(model.reply?.rowsWritten == 2 && model.reply?.tableCreated == true)
                await model.apply()
                #expect(!model.canApply && !model.hasUnknownOutcome && decisions == 1)
            } catch {
                await model.close()
                throw error
            }
            await model.close()
        }
    }
}
