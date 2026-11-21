import Foundation
import Testing
@testable import DBeer

struct DuckDBFreshSampleTests {
    @Test func sharedCommandRequiresPairedScopeAndExactSingleColumn() throws {
        struct Fixture: Decodable {
            let version: Int
            let capability: String
            let command: BackendCommand
        }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let path = root.appendingPathComponent("protocol/fixtures/duckdb-fresh-sample-v1.json")
        let bytes = try Data(contentsOf: path)
        let fixture = try JSONDecoder().decode(Fixture.self, from: bytes)
        let request = try #require(fixture.command.catalog)
        #expect(fixture.version == BackendProtocol.version)
        #expect(fixture.capability == DuckDBCatalogAdmission.sampleCapability)
        #expect(fixture.command.resultValues == NativeValue.format && fixture.command.stream == nil && fixture.command.sql == nil)
        #expect(request.duckDBProfileSample == .init(sourceQueryId: "original-browse", column: "exact\"dec", rowLimit: 2))
        let capabilities = DuckDBCatalogAdmission.sampleCapabilities
        #expect(DuckDBCatalogAdmission.admits(request, capabilities: capabilities))
        #expect(!DuckDBCatalogAdmission.admits(request, capabilities: capabilities.subtracting([fixture.capability])))
        let mixed = String(decoding: bytes, as: UTF8.self).replacingOccurrences(of: "\"rowLimit\": 2", with: "\"rowLimit\": 2, \"extra\": false")
        #expect(throws: (any Error).self) { try JSONDecoder().decode(Fixture.self, from: Data(mixed.utf8)) }
        var view = request
        view.objectKind = "view"
        #expect(!DuckDBCatalogAdmission.admits(view, capabilities: capabilities))
    }

    @Test @MainActor func stopCancelsOnlyTheBorrowedQueryAndWaitsForItsTerminal() async throws {
        var sent: [BackendCommand] = []
        var held: CheckedContinuation<BackendMessage, any Error>?
        let column = ResultColumn(index: 0, name: "id", engine: .duckdb, nativeType: "BIGINT")
        let model = GridProfileServerModel(table: .init(schema: "main", name: "items", kind: "table"),
            column: column, engine: .duckdb, duckDBSourceQueryID: "browse", connect: { "original" },
            send: { command in
                sent.append(command)
                if command.type == "catalog" {
                    return try await withCheckedThrowingContinuation { held = $0 }
                }
                return BackendMessage(type: "cancel.ack", requestId: command.requestId, sessionId: command.sessionId, queryId: command.queryId)
            }, isCurrent: { true })
        let capture = Task { await model.capture() }
        for _ in 0..<200 where held == nil { await Task.yield() }
        let sample = try #require(sent.first)
        let continuation = try #require(held)
        #expect(sample.catalog?.duckDBProfileSample?.sourceQueryId == "browse")
        await model.stop()
        #expect(model.isBusy && sent.count == 2)
        #expect(sent.last?.type == "cancel" && sent.last?.sessionId == "original" && sent.last?.queryId == sample.queryId)
        continuation.resume(throwing: CancellationError())
        await capture.value
        await model.close()
        #expect(model.isClosed && model.report == nil && sent.count == 2)
    }

    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_VALUE_SEARCH_FILE"] ?? "").isEmpty))
    @MainActor
    func workspaceSamplesExactDuckDBValuesOnTheOriginalTableOwner() async throws {
        let environment = ProcessInfo.processInfo.environment
        let source = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_VALUE_SEARCH_FILE"]))
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("sample.duckdb")
        try FileManager.default.copyItem(at: source, to: file)
        let original = try Data(contentsOf: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: file.path))
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false, helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            try #require(await workspace.library.saveConnection(name: "Fresh sample fixture", settings: settings))
            let profile = try #require(workspace.library.savedConnections.first)
            await workspace.connectProfile(profile.id)
            let table = CatalogNode(profileID: profile.id, name: "choices", kind: .object,
                schema: "main", object: "choices", objectKind: "table")
            let document = try #require(await workspace.openData(table))
            let grid = try #require(document.grid)
            let connection = try #require(document.runtime?.sessionId)
            let browse = try #require(document.tableResult?.queryId)
            let amount = try #require(grid.columns.first(where: { $0.name == "amount" }))
            let bytes = try #require(grid.columns.first(where: { $0.name == "b" }))

            let decimals = try workspace.makeGridProfileServer(document: document, grid: grid, column: amount)
            await decimals.capture()
            let decimalReport = try #require(decimals.report, Comment(rawValue: decimals.notice ?? "DuckDB decimal sample failed."))
            #expect(decimalReport.rowCount == 4 && decimalReport.nullCount == 2 && !decimalReport.scope.partial)
            #expect(decimalReport.columns.first?.sum == "12345678901234567890123456789.012345679")
            #expect(decimalReport.scope.notice.contains("original DuckDB connection"))
            await decimals.close()

            let binary = try workspace.makeGridProfileServer(document: document, grid: grid, column: bytes)
            await binary.capture()
            let binaryReport = try #require(binary.report, Comment(rawValue: binary.notice ?? "DuckDB binary sample failed."))
            #expect(binaryReport.rowCount == 4 && binaryReport.nullCount == 1 && !binaryReport.scope.partial)
            #expect(Set(binaryReport.columns.first?.frequencies.map(\.label) ?? []) == ["AP8=", "AP4=", "Empty binary (0 bytes)", "SQL NULL"])
            #expect(document.runtime?.sessionId == connection && document.runtime?.transactionStatus == .idle)
            #expect(document.tableResult?.queryId == browse && document.grid === grid)
            await workspace.run(document)
            #expect(!binary.canStartAction && document.runtime?.sessionId == connection)
            await binary.close()
            await workspace.shutdown()
            #expect(try Data(contentsOf: file) == original)
        } catch {
            await workspace.shutdown()
            throw error
        }
    }
}
