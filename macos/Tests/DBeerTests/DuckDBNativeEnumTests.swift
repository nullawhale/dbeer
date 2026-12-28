import Foundation
import Testing
@testable import DBeer

struct DuckDBNativeEnumTests {
    @Test func enumWireLabelsKeepEmptyBytesAndEmbeddedNUL() throws {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/native-result-values-v1.json"))
        struct Fixture: Decodable {
            let valid: [NativeValue]
        }
        let values = try JSONDecoder().decode(Fixture.self, from: data).valid.filter { $0.engine == "duckdb" && $0.nativeType == "ENUM" }
        let label = try #require(values.first(where: { $0.kind == "native" && $0.value?.isEmpty == false }))
        #expect(NativeValuePresentation.text(label).map { Data($0.utf8) } == Data("a\0b".utf8))
        #expect(values.contains { $0.kind == "null" && $0.value == nil })
        #expect(values.contains { $0.kind == "native" && $0.value == "" })
        #expect(values.allSatisfy { $0.typeIdentity == label.typeIdentity })
    }

    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_ENUM_FILE"] ?? "").isEmpty))
    @MainActor
    func ordinaryWorkspaceStreamsExactEnumLabelsOnOriginalOwner() async throws {
        let env = ProcessInfo.processInfo.environment
        let seed = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_ENUM_FILE"]))
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: directory) }
        let path = directory.appendingPathComponent("enum-types.duckdb")
        try FileManager.default.copyItem(at: seed, to: path)
        let before = try Data(contentsOf: path)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: path.path))
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false, helperFactory: { BackendClient(executableURL: helper) })
        await workspace.start()
        do {
            try #require(await workspace.library.saveConnection(name: "Native enum fixture", settings: settings))
            let profile = try #require(workspace.library.savedConnections.first)
            let query = "SELECT label FROM items ORDER BY id"
            let tab = workspace.newDocument(profileID: profile.id, text: query)
            await workspace.run(tab, sql: query)
            let runtime = try #require(tab.runtime)
            let owner = try #require(runtime.sessionId)
            let result = try #require(runtime.result, Comment(rawValue: tab.localError ?? runtime.errorMessage ?? "Native enum read failed."))
            let columns = try #require(result.columns)
            let values = try #require(result.nativeValues)
            let expected: [String?] = [nil, "", "a", "a\0b", "hé\0\\x41"]
            #expect(columns.count == 1 && columns[0].nativeType == "ENUM" && columns[0].typeIdentity?.hasPrefix("duckdb:enum:") == true)
            #expect(result.rows?.map { $0.first ?? nil } == expected)
            #expect(values.map { $0.first?.value.map { Data($0.utf8) } } == expected.map { $0.map { Data($0.utf8) } })
            #expect(values.map { $0.first?.kind } == ["null", "native", "native", "native", "native"])
            #expect(values.allSatisfy { $0.first?.typeIdentity == columns[0].typeIdentity })
            let nested = "SELECT struct_pack(labels := [label, NULL]) AS wrapper FROM items WHERE id = 4"
            tab.text = nested
            await workspace.run(tab, sql: nested)
            let nestedResult = try #require(runtime.result, Comment(rawValue: tab.localError ?? runtime.errorMessage ?? "Nested enum read failed."))
            #expect(nestedResult.columns?.first?.typeIdentity?.hasPrefix("duckdb:enum-tree:") == true)
            let items = try #require(nestedResult.nativeValues?.first?.first?.entries?.first?.value.items)
            try #require(items.count == 2)
            #expect(items[0].kind == "native" && items[0].value.map { Data($0.utf8) } == Data("a\0b".utf8))
            #expect(items[1].kind == "null" && items[1].value == nil && items[1].typeIdentity == items[0].typeIdentity)
            let exact = "SELECT 42 AS alive"
            tab.text = exact
            await workspace.run(tab, sql: exact)
            #expect(runtime.sessionId == owner && runtime.transactionStatus == .idle && runtime.result?.rows == [["42"]])
            await workspace.shutdown()
            #expect(try Data(contentsOf: path) == before)
        } catch {
            await workspace.shutdown()
            throw error
        }
    }
}
