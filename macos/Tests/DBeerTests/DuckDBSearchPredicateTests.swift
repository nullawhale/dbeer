import Foundation
import Testing
@testable import DBeer

struct DuckDBSearchPredicateTests {
    private struct Sample: Decodable {
        let type: String
        let input: String
        let canonical: String
        let rejected: String
    }

    private var root: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func fields() throws -> [String: Any] {
        let path = root.appendingPathComponent("protocol/fixtures/duckdb-search-predicates-v1.json")
        return try #require(JSONSerialization.jsonObject(with: Data(contentsOf: path)) as? [String: Any])
    }

    private func entry<T: Decodable>(_ key: String, as type: T.Type) throws -> T {
        let metadata = try fields()
        let object = try #require(metadata[key])
        return try JSONDecoder().decode(type, from: JSONSerialization.data(withJSONObject: object))
    }

    // Decode one command at a time. BackendCommand includes the large optional
    // request payloads for all database adapters, even when testing one field.
    private func command(_ key: String) throws -> BackendCommand {
        try entry(key, as: BackendCommand.self)
    }

    @Test func relationSearchRequiresDedicatedOptIn() throws {
        let metadata = try fields()
        #expect(metadata["relationCapability"] as? String == DuckDBValueSearchAdmission.relationCapability)
        let connection = try command("relations").connection
        var settings = try #require(connection)
        #expect(settings.hasValidNativeFields && settings.duckdbSearchRelations == true)
        settings.duckdbSearchPredicates = nil
        #expect(!settings.hasValidNativeFields)
        let capabilities = DuckDBValueSearchAdmission.relationOwnerCapabilities
        #expect(DuckDBValueSearchAdmission.validOwner(Array(capabilities)))
        #expect(!DuckDBValueSearchAdmission.validOwner(Array(capabilities.union(["execute"]))))
    }

    @Test func olderSearchOwnersDoNotFilterViews() throws {
        let view = try command("view")
        #expect(!DuckDBValueSearchAdmission.admits(view, extended: true))
        #expect(!DuckDBValueSearchAdmission.admits(view, relations: true))
        #expect(DuckDBValueSearchAdmission.admits(view, extended: true, relations: true))
    }

    @Test func sharedNativePredicatesRequireOptInAndExactReceipts() throws {
        let metadata = try fields()
        #expect(metadata["capability"] as? String == DuckDBSearchPredicates.capability)
        let connection = try command("search").connection
        var settings = try #require(connection)
        #expect(settings.hasValidNativeFields && settings.duckdbSearchPredicates == true)
        settings.duckdbSearchScalarMatches = nil
        #expect(!settings.hasValidNativeFields)
        for sample in try entry("samples", as: [Sample].self) {
            #expect(DuckDBSearchPredicates.canonical(sample.input, as: sample.type) == sample.canonical)
            #expect(DuckDBSearchPredicates.canonical(sample.rejected, as: sample.type) == nil)
        }
    }

    @Test func exactReceiptRejectsNanosecondDrift() throws {
        let selector = try command("browse").catalog
        let request = try #require(selector)
        let result = try entry("observation", as: BackendMessage.self)
        try result.validate()
        #expect(!DuckDBValueSearchAdmission.authorizesMatch(result, request: request, scalarKeys: true))
        #expect(DuckDBValueSearchAdmission.authorizesMatch(result, request: request, scalarKeys: true, extended: true))
        var drift = request
        drift.filterExpression?.condition?.value = "1969-12-31 23:59:59.999999998"
        #expect(!DuckDBValueSearchAdmission.authorizesMatch(result, request: drift, scalarKeys: true, extended: true))
    }

    @Test(arguments: ["prefix", "interval"])
    func boundsRequireOneColumnAndAnOptedInOwner(_ name: String) throws {
        var request = try command(name)
        let legacy = DuckDBValueSearchAdmission.admits(request)
        let extended = DuckDBValueSearchAdmission.admits(request, extended: true)
        #expect(!legacy && extended)
        request.catalog?.filterExpression?.children?[1].condition?.column = "other"
        let altered = DuckDBValueSearchAdmission.admits(request, extended: true)
        #expect(!altered)
        if name == "prefix" {
            request.catalog?.filterExpression?.children?[1].condition?.column = "id"
            request.catalog?.filterExpression?.children?[1].condition?.value = "z"
            let invalid = DuckDBValueSearchAdmission.admits(request, extended: true)
            #expect(!invalid)
        }
    }

    @Test func rangesKeepExactScaleAndCompareUnicodeBytes() throws {
        #expect(DuckDBSearchPredicates.prefixEnd("a\u{10ffff}") == "b")
        #expect(DuckDBSearchPredicates.prefixEnd("\u{d7ff}") == "\u{e000}")
        #expect(DuckDBSearchPredicates.prefixEnd("e\u{301}")?.utf8.elementsEqual("e\u{302}".utf8) == true)
        #expect(DuckDBSearchPredicates.numberLess("-100.01", "-100.0001"))
        #expect(!DuckDBSearchPredicates.numberLess("-0.00", "0"))
        #expect(DuckDBSearchPredicates.numberLess("9007199254740992.1000", "9007199254740992.1001"))
        for query in [
            DatabaseSearchQuery(text: "20", mode: .interval, valueKind: .number, upperBound: "19"),
            DatabaseSearchQuery(text: "2023-02-29", valueKind: .date),
            DatabaseSearchQuery(text: "2024-02-29 12:00:00+00", valueKind: .timestamp),
            DatabaseSearchQuery(text: "true", mode: .interval, valueKind: .boolean, upperBound: "true"),
            DatabaseSearchQuery(text: "", mode: .prefix)
        ] {
            #expect(throws: DatabaseSearchFailure.self) { try query.validate(engine: .duckdb) }
        }
        let query = DatabaseSearchQuery(text: "2024-02-29", mode: .interval, valueKind: .date, upperBound: "2024-03-01")
        #expect(throws: DatabaseSearchFailure.self) { try query.validate(engine: .postgresql) }
        let filter = try query.predicate(column: "id", nativeType: "DATE", engine: .duckdb, typedSQLite: false)
        #expect(DuckDBSearchPredicates.accepts(filter, columns: [["name": "id", "nativeType": "DATE"]], enabled: true))
        #expect(!DuckDBSearchPredicates.accepts(filter, columns: [["name": "id", "nativeType": "DATE", "generated": "yes"]], enabled: true))
    }

    @MainActor
    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_PREDICATES_FILE"] != nil))
    func selectedTypesOpenCompleteKeysAndReportBoundedRanges() async throws {
        let env = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_PREDICATES_FILE"]))
        let directory = root.appendingPathComponent("build/duckdb-search/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("test.duckdb")
        try FileManager.default.copyItem(at: seed, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: file.path))
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false,
            helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            try #require(await workspace.library.saveConnection(name: "Predicate fixture", settings: settings))
            let profile = try #require(workspace.library.savedConnections.first)
            let model = try #require(workspace.makeDatabaseValueSearch(profile))
            await model.loadTables()
            let exact: [(String, DatabaseSearchQuery, String)] = [
                ("compound", .init(text: "2024-02-29", valueKind: .date), "only"),
                ("flags", .init(text: "false", valueKind: .boolean), "off"),
                ("flags", .init(text: "true", valueKind: .boolean), "on"),
                ("days", .init(text: "2024-02-29", valueKind: .date), "leap"),
                ("clocks", .init(text: "12:34:56.123400", valueKind: .time), "fraction"),
                ("clock_keys", .init(text: "1969-12-31 23:59:59.999999999", valueKind: .timestamp), "before"),
                ("wide", .init(text: "340282366920938463463374607431768211455", valueKind: .number), "last")
            ]
            for (name, query, payload) in exact {
                let table = try #require(model.objects.first(where: { $0.name == name }))
                model.selectedTables = [table.id]
                model.query = query
                await model.search()
                let result = try #require(model.observations.first(where: { $0.column == "id" }))
                try #require(model.canOpenMatch(result), Comment(rawValue: model.error ?? result.notice ?? name))
                let before = Set(workspace.documents.map(\.id))
                await model.openMatch(result)
                let document = try #require(workspace.documents.first(where: { !before.contains($0.id) }),
                    Comment(rawValue: model.error ?? name))
                let row = try #require(document.tableResult?.rows?.first)
                #expect(row.count == 2 && row[0] == payload)
                #expect(document.runtime?.policy.readOnly == true && !model.canOpenMatch(result))
            }
            let observations: [(String, String, DatabaseSearchQuery, Int)] = [
                ("compound", "id", .init(text: "2024-03-01", valueKind: .date), 2),
                ("calendar", "id", .init(text: "2024-02-29", valueKind: .date), 1),
                ("calendar", "id", .init(text: "2024-02-29", mode: .interval, valueKind: .date, upperBound: "2024-03-01"), 3),
                ("labels", "id", .init(text: "a_%", mode: .prefix), 2),
                ("labels", "id", .init(text: "a_%", mode: .contains), 3),
                ("amounts", "id", .init(text: "-3.50", mode: .interval, valueKind: .number, upperBound: "1.25"), 2),
                ("days", "id", .init(text: "2024-02-29", mode: .interval, valueKind: .date, upperBound: "2024-02-29"), 1),
                ("many", "id", .init(text: "0", mode: .interval, valueKind: .number, upperBound: "250"), 200),
                ("many", "enabled", .init(valueKind: .null), 1)
            ]
            for (name, column, query, count) in observations {
                let table = try #require(model.objects.first(where: { $0.name == name }))
                model.selectedTables = [table.id]
                model.query = query
                await model.search()
                let result = try #require(model.observations.first(where: { $0.column == column }))
                #expect(result.returnedRows == count && result.limited == (count == 200))
                #expect(result.duckDBMatch == nil && !model.canOpenMatch(result))
            }
            await workspace.closeDatabaseValueSearch()
            await workspace.shutdown()
            #expect(try Data(contentsOf: file) == Data(contentsOf: seed))
        } catch {
            await workspace.shutdown()
            throw error
        }
    }
}
