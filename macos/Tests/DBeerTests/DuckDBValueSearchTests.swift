import Foundation
import Testing
@testable import DBeer

struct DuckDBValueSearchTests {
    @Test func dedicatedSearchSchemaPreservesExactBinaryEvidence() throws {
        struct Fixture: Decodable {
            let version: Int
            let capability: String
            let connect: BackendCommand
            let browse: BackendCommand
            let result: BackendMessage
        }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let path = root.appendingPathComponent("protocol/fixtures/duckdb-value-search-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: path))
        let settings = try #require(fixture.connect.connection)
        #expect(fixture.capability == DuckDBValueSearchAdmission.capability)
        #expect(settings.sessionPurpose == DuckDBValueSearchAdmission.purpose && settings.hasValidNativeFields)
        #expect(DuckDBValueSearchAdmission.admits(fixture.browse))
        var untyped = fixture.browse
        untyped.resultValues = nil
        #expect(!DuckDBValueSearchAdmission.admits(untyped))
        #expect(!DuckDBValueSearchAdmission.admits(.execute(sessionId: "owner", sql: "SELECT 1")))
        let bindings = [QueryParameterBinding(name: "input", type: .integer, value: "42")]
        #expect(!DuckDBValueSearchAdmission.admits(.execute(sessionId: "owner", sql: "SELECT :input", parameters: bindings)))
        #expect(!DuckDBValueSearchAdmission.admits(.assess(sessionId: "owner",
            operations: [.init(type: "execute", sql: "SELECT :input", parameters: bindings)])))
        let predicate = try #require(fixture.browse.catalog?.filterExpression)
        #expect(DuckDBValueSearchAdmission.count(fixture.result, column: "payload", nativeType: "BLOB", predicate: predicate) == 1)
        var altered = fixture.result
        altered.nativeValues = [[.init(kind: "binary", value: "AP4=")]]
        #expect(DuckDBValueSearchAdmission.count(altered, column: "payload", nativeType: "BLOB", predicate: predicate) == nil)
        altered.nativeValues = fixture.result.nativeValues
        altered.rowCount = 3
        #expect(DuckDBValueSearchAdmission.count(altered, column: "payload", nativeType: "BLOB", predicate: predicate) == nil)
        altered.truncated = true
        #expect(DuckDBValueSearchAdmission.count(altered, column: "payload", nativeType: "BLOB", predicate: predicate) == 1)
    }

    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_VALUE_SEARCH_FILE"] ?? "").isEmpty))
    @MainActor
    func duckDBWorkspaceSearchReportsExactAndBoundedObservations() async throws {
        let env = ProcessInfo.processInfo.environment
        let source = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_VALUE_SEARCH_FILE"]))
        let executable = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("search.duckdb")
        try FileManager.default.copyItem(at: source, to: file)
        let original = try Data(contentsOf: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "",
            sslMode: "disable", engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: file.path))
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false,
            helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            try #require(await workspace.library.saveConnection(name: "DuckDB search fixture", settings: settings))
            let profile = try #require(workspace.library.savedConnections.first)
            let model = try #require(workspace.makeDatabaseValueSearch(profile))
            #expect(model.schema == "main")
            await model.loadTables()
            try #require(model.error == nil)
            let table = try #require(model.objects.first { $0.name == "choices" })
            let abundant = try #require(model.objects.first { $0.name == "abundant" })
            #expect(model.objects.allSatisfy { $0.kind == "table" })
            model.selectedTables = [table.id]
            for (query, column) in [
                (DatabaseSearchQuery(text: "NULL", columnKinds: [.text]), "v"),
                (DatabaseSearchQuery(valueKind: .null, columnKinds: [.text]), "v"),
                (DatabaseSearchQuery(text: "", columnKinds: [.text]), "v"),
                (DatabaseSearchQuery(text: "AP8=", valueKind: .binary, columnKinds: [.binary]), "b"),
                (DatabaseSearchQuery(text: "-9223372036854775808", valueKind: .number, columnKinds: [.number]), "id"),
                (DatabaseSearchQuery(text: "12345678901234567890123456789.012345678", valueKind: .number, columnKinds: [.number]), "amount"),
            ] {
                model.query = query
                await model.search()
                let found = model.observations.first { $0.column == column }
                let observation = try #require(found, Comment(rawValue: model.error ?? "The expected column was not inspected."))
                try #require(observation.hasMatches, Comment(rawValue: observation.notice ?? "The expected value did not match."))
                #expect(observation.returnedRows == 1 && !observation.limited)
                let documentCount = workspace.documents.count
                await model.openMatch(observation)
                #expect(!model.canOpenMatches && workspace.documents.count == documentCount)
            }
            model.query = .init(text: "absent fixture text", columnKinds: [.text])
            await model.search()
            let noMatch = try #require(model.observations.first { $0.column == "v" })
            #expect(noMatch.state == .checked && !noMatch.hasMatches && !noMatch.limited)
            model.selectedTables = [abundant.id]
            model.query = .init(text: "7", valueKind: .number, columnKinds: [.number])
            await model.search()
            let bounded = try #require(model.observations.first { $0.column == "id" && $0.hasMatches })
            #expect(bounded.returnedRows == 200 && bounded.limited)
            await workspace.closeDatabaseValueSearch()
            await workspace.shutdown()
            let current = try Data(contentsOf: file)
            #expect(current == original)
        } catch {
            await workspace.shutdown()
            throw error
        }
    }
}
