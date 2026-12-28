import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBTransferFilePairTests {
    private func selection() throws -> DataTransferRequest {
        struct Fixture: Decodable {
            let version: Int
            let capability: String
            let describe: BackendCommand
        }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let bytes = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-transfer-file-pair-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: bytes)
        try #require(fixture.version == BackendProtocol.version && fixture.capability == DuckDBTransferScalars.filePairCapability)
        return try #require(fixture.describe.transfer)
    }

    @Test func explicitPairRequiresDistinctOwnersAndOrderedMapping() throws {
        let request = try selection()
        #expect(request.valid(for: "transfer.describe"))
        var invalid = request
        invalid.duckDBFilePair = nil
        #expect(!invalid.valid(for: "transfer.describe"))
        invalid = request
        invalid.duckDBScalars = nil
        #expect(!invalid.valid(for: "transfer.describe"))
        let path = try #require(request.source?.connection.duckdb?.path)
        for suffix in ["", ".wal", ".wal.checkpoint"] {
            invalid = request
            invalid.target?.connection.duckdb = .init(path: path + suffix, reviewedWrites: true)
            #expect(!invalid.valid(for: "transfer.describe"))
        }
        var preview = request
        preview.sourceDigest = String(repeating: "a", count: 64)
        var columns = [
            DataTransferColumn(sourceIndex: 0, name: "id", type: "integer", nullable: false, duckDBInteger32: true),
            DataTransferColumn(sourceIndex: 1, name: "stamp", type: "duckdbTimestampNS", nullable: true)
        ]
        preview.columns = columns
        #expect(preview.valid(for: "transfer.preview"))
        preview.columns?.swapAt(0, 1)
        #expect(!preview.valid(for: "transfer.preview"))
        columns[0].duckDBInteger32 = nil
        let target = DuckDBTransferAppend(catalog: "target", table: "example", columns: columns,
            nativeTypes: ["INTEGER", "TIMESTAMP_NS"], primaryKey: [0], rows: 0, digest: String(repeating: "b", count: 64))
        #expect(!DuckDBTransferScalars.matchesFilePair(columns, target: target))
        columns[0].duckDBInteger32 = true
        #expect(DuckDBTransferScalars.matchesFilePair(columns, target: target))
        columns[1].nullable = false
        #expect(!DuckDBTransferScalars.matchesFilePair(columns, target: target))
        let apply = DataTransferRequest(jobId: "job", planDigest: target.digest, confirmed: true, duckDBFilePair: true)
        #expect(!apply.valid(for: "transfer.apply"))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_APPEND_FILE"] != nil))
    func signedFilePairCreateAppendAndStaleRefusal() async throws {
        let env = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_APPEND_FILE"]))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: directory) }
        let source = directory.appendingPathComponent("original.duckdb")
        let destination = directory.appendingPathComponent("destination.duckdb")
        try FileManager.default.copyItem(at: seed, to: source)
        try FileManager.default.copyItem(at: seed, to: destination)
        let original = try Data(contentsOf: source)
        let selection = try selection()
        var read = try #require(selection.source?.connection)
        var write = try #require(selection.target?.connection)
        read.duckdb = .init(path: source.path)
        write.duckdb = .init(path: destination.path, reviewedWrites: true)
        let reader = SavedConnection(name: "Read original", settings: read)
        let writer = SavedConnection(name: "Managed destination", settings: write)
        write.duckdb = .init(path: source.path, reviewedWrites: true)
        let sameFile = SavedConnection(name: "Other profile on original", settings: write)

        for operation in ["create", "append", "stale"] {
            var free = false
            var approvals = 0
            let before = try Data(contentsOf: destination)
            let model = DataTransferModel(profiles: [reader, writer, sameFile], resolve: { profile, _ in profile.settings(password: "") },
                current: { $0 == reader || $0 == writer }, pairAvailable: { _, _ in free },
                authorize: { _, plan in
                    approvals += 1
                    return plan.state == "ready" && plan.rowsRead == 1
                }, factory: { DataTransferHelperBackend(executableURL: helper, scratchParentURL: directory) })
            do {
                model.mode = "table"
                model.sourceID = reader.id
                model.sourceTable = "ledger"
                #expect(model.targetProfiles.isEmpty && !model.canDescribe)
                model.copyBetweenDuckDBFiles = true
                #expect(model.targetProfiles.map(\.id) == [writer.id] && model.targetID == nil)
                model.targetID = writer.id
                model.targetTable = operation == "stale" ? "declined" : "copied_rows"
                model.appendToExisting = operation == "append"
                #expect(!model.canDescribe && !model.canApply && model.reply == nil)
                free = true
                try #require(model.canDescribe)
                await model.describe()
                try #require(model.canPreview, Comment(rawValue: model.error ?? "Missing verified pair"))
                let columns = model.columns
                #expect(columns.count == 5)
                model.columns.swapAt(0, 1)
                #expect(!model.canPreview)
                model.columns = columns
                await model.preview()
                try #require(model.canApply, Comment(rawValue: model.error ?? "Missing file pair preview"))
                #expect(try Data(contentsOf: destination) == before)
                free = false
                await model.apply()
                #expect(approvals == 0 && !model.canApply)
                free = true
                if operation == "stale" {
                    try FileManager.default.setAttributes([.modificationDate: Date(timeIntervalSince1970: 1)], ofItemAtPath: source.path)
                }
                await model.apply()
                if operation == "stale" {
                    #expect(model.reply?.state == "failed" && model.reply?.rowsWritten == 0)
                    #expect(try Data(contentsOf: destination) == before)
                } else {
                    try #require(model.reply?.state == "completed", Comment(rawValue: model.error ?? "Missing file pair receipt"))
                    #expect(model.reply?.tableCreated == (operation == "create") && model.reply?.rowsWritten == 1)
                }
                await model.apply()
                #expect(approvals == 1 && !model.canApply && !model.hasUnknownOutcome)
                #expect(try Data(contentsOf: source) == original)
            } catch {
                await model.close()
                throw error
            }
            await model.close()
        }
    }
}
