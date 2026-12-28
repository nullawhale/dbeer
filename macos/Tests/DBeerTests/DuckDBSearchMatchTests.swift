import Foundation
import Testing
@testable import DBeer

struct DuckDBSearchMatchTests {
    private struct Fixture: Decodable {
        let version: Int
        let capability: String
        let search: BackendCommand
        let reopen: BackendCommand
        let browse: BackendCommand
        let observation: BackendMessage
    }

    private func loadFixture(_ name: String) throws -> Fixture {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let path = root.appendingPathComponent("protocol/fixtures/\(name).json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: path))
    }

    @Test func originalExactKeyReceiptRequiresClosedTransientScope() throws {
        let fixture = try loadFixture("duckdb-search-match-open-v1")
        #expect(fixture.version == BackendProtocol.version && fixture.capability == DuckDBValueSearchAdmission.reopenCapability)
        let browse = try #require(fixture.browse.catalog)
        let settings = try #require(fixture.search.connection)
        var reopen = try #require(fixture.reopen.connection)
        #expect(settings.hasValidNativeFields && settings.duckdbSearchMatches == true)
        #expect(reopen.hasValidNativeFields && reopen.sessionPurpose == nil && reopen.duckdbSearchMatchOpen == fixture.observation.duckdbSearchMatch)
        try fixture.observation.validate()
        #expect(DuckDBValueSearchAdmission.authorizesMatch(fixture.observation, request: browse))
        var changed = fixture.observation
        changed.nativeValues = [[.init(kind: "integer", value: "7")]]
        #expect(!DuckDBValueSearchAdmission.authorizesMatch(changed, request: browse))
        changed = fixture.observation
        changed.truncated = true
        #expect(!DuckDBValueSearchAdmission.authorizesMatch(changed, request: browse))
        reopen.policy.readOnly = false
        #expect(!reopen.hasValidNativeFields)
    }

    @Test func scalarReceiptsRequireExplicitSupportAndOriginalTypedValue() throws {
        let fixture = try loadFixture("duckdb-search-scalar-matches-v1")
        #expect(fixture.version == BackendProtocol.version && fixture.capability == DuckDBValueSearchAdmission.scalarCapability)
        var source = try #require(fixture.search.connection)
        #expect(source.hasValidNativeFields && source.duckdbSearchScalarMatches == true)
        source.duckdbSearchMatches = nil
        #expect(!source.hasValidNativeFields)
        var target = try #require(fixture.reopen.connection)
        #expect(target.hasValidNativeFields && target.duckdbSearchMatchOpen == fixture.observation.duckdbSearchMatch)
        target.duckdbSearchScalarMatches = true
        #expect(!target.hasValidNativeFields)
        let capabilities = DuckDBValueSearchAdmission.scalarOwnerCapabilities
        #expect(DuckDBValueSearchAdmission.validOwner(Array(capabilities)))
        #expect(!DuckDBValueSearchAdmission.validOwner(Array(capabilities.subtracting([DuckDBValueSearchAdmission.reopenCapability]))))
        let selector = try #require(fixture.browse.catalog)
        let filter = try #require(selector.filterExpression?.condition)
        let result = fixture.observation
        try result.validate()
        #expect(!DuckDBValueSearchAdmission.authorizesMatch(result, request: selector))
        #expect(DuckDBValueSearchAdmission.authorizesMatch(result, request: selector, scalarKeys: true))
        var other = selector
        other.filterExpression?.condition?.value = "12345678901234567890123456789.012345601"
        #expect(!DuckDBValueSearchAdmission.authorizesMatch(result, request: other, scalarKeys: true))
        var reopened = result
        reopened.duckdbSearchMatch = nil
        #expect(DuckDBValueSearchAdmission.retainsMatch(reopened, filter: filter, nativeType: "DECIMAL(38,9)"))
        #expect(!DuckDBValueSearchAdmission.retainsMatch(reopened, filter: filter, nativeType: "DECIMAL(37,9)"))
        reopened.truncated = true
        #expect(!DuckDBValueSearchAdmission.retainsMatch(reopened, filter: filter, nativeType: "DECIMAL(38,9)"))
    }

    @Test func exactTextReceiptDoesNotFoldUnicodeOrAllowContains() throws {
        let fixture = try loadFixture("duckdb-search-scalar-matches-v1")
        var selector = try #require(fixture.browse.catalog)
        selector.filterExpression?.condition?.value = "é"
        let filter = try #require(selector.filterExpression?.condition)
        var result = fixture.observation
        result.columns = [.init(index: 0, name: "id", engine: .duckdb, nativeType: "VARCHAR")]
        result.rows = [["é"]]
        result.nativeValues = [[.init(kind: "text", value: "é")]]
        #expect(DuckDBValueSearchAdmission.authorizesMatch(result, request: selector, scalarKeys: true))
        selector.filterExpression?.condition?.operator = "contains"
        #expect(!DuckDBValueSearchAdmission.authorizesMatch(result, request: selector, scalarKeys: true))
        result.duckdbSearchMatch = nil
        result.rows = [["e\u{301}"]]
        result.nativeValues = [[.init(kind: "text", value: "e\u{301}")]]
        #expect(!DuckDBValueSearchAdmission.retainsMatch(result, filter: filter, nativeType: "VARCHAR"))
    }

    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_SCALAR_SEARCH_FILE"] ?? "").isEmpty))
    @MainActor
    func typedSearchOpensOnlyTheExactOriginalRowInAReadOnlyTab() async throws {
        let environment = ProcessInfo.processInfo.environment
        let seed = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_SCALAR_SEARCH_FILE"]))
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let file = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString + ".duckdb")
        try FileManager.default.copyItem(at: seed, to: file)
        defer { try? FileManager.default.removeItem(at: file) }
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: file.path))
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false,
            helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            try #require(await workspace.library.saveConnection(name: "Scalar search", settings: settings))
            let profile = try #require(workspace.library.savedConnections.first)
            let model = try #require(workspace.makeDatabaseValueSearch(profile))
            await model.loadTables()
            let cases: [(String, DatabaseSearchQuery, String)] = [
                ("decimal_keys", .init(text: "12345678901234567890123456789.0123456", valueKind: .number), "exact"),
                ("small_keys", .init(text: "-32768", valueKind: .number), "exact"),
                ("binary_keys", .init(text: "AP8=", valueKind: .binary), "exact"),
                ("binary_keys", .init(text: "", valueKind: .binary), "empty"),
                ("uuid_keys", .init(text: "d3f0e2b9-c780-41fb-997d-a1aea7d6234c"), "exact"),
                ("text_keys", .init(text: "é"), "exact"),
                ("text_keys", .init(text: "e\u{301}"), "decomposed"),
                ("text_keys", .init(text: ""), "empty")
            ]
            for (name, query, payload) in cases {
                let table = try #require(model.objects.first(where: { $0.name == name }))
                model.selectedTables = [table.id]
                model.query = query
                await model.search()
                let action = try #require(model.observations.first(where: { $0.column == "id" }))
                try #require(model.canOpenMatch(action), Comment(rawValue: model.error ?? action.notice ?? name))
                let before = Set(workspace.documents.map(\.id))
                await model.openMatch(action)
                let document = try #require(workspace.documents.first(where: { !before.contains($0.id) }),
                    Comment(rawValue: model.error ?? name))
                let row = try #require(document.tableResult?.rows?.first)
                #expect(document.table == table.reference && row.count == 2 && row[0] == payload)
                #expect(document.runtime?.policy.readOnly == true && document.grid?.canEdit == false)
                #expect(document.tableLoadedConfiguration?.filterExpression == action.predicate)
                #expect(!model.canOpenMatch(action))
            }
            await workspace.closeDatabaseValueSearch()
            await workspace.shutdown()
            #expect(try Data(contentsOf: file) == Data(contentsOf: seed))
        } catch {
            await workspace.shutdown()
            throw error
        }
    }

    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_SEARCH_MATCH_FILE"] ?? "").isEmpty))
    @MainActor
    func selectedFindDataKeyOpensOriginalOrdinaryTabAndStaleAliasPublishesNothing() async throws {
        let environment = ProcessInfo.processInfo.environment
        let seed = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_SEARCH_MATCH_FILE"]))
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: directory) }
        let original = directory.appendingPathComponent("original.duckdb")
        let replacement = directory.appendingPathComponent("replacement.duckdb")
        let alias = directory.appendingPathComponent("selected.duckdb")
        try FileManager.default.copyItem(at: seed, to: original)
        try FileManager.default.copyItem(at: seed, to: replacement)
        try FileManager.default.createSymbolicLink(at: alias, withDestinationURL: original)
        let bytes = try Data(contentsOf: original)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: alias.path))
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false,
            helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            try #require(await workspace.library.saveConnection(name: "Native match fixture", settings: settings))
            let profile = try #require(workspace.library.savedConnections.first)
            await workspace.connectProfile(profile.id)
            let ordinary = try #require(workspace.services[profile.id]?.sessionId)
            let model = try #require(workspace.makeDatabaseValueSearch(profile))
            await model.loadTables()
            let keyed = try #require(model.objects.first(where: { $0.name == "keyed" }))
            let compound = try #require(model.objects.first(where: { $0.name == "compound" }))
            model.selectedTables = [keyed.id, compound.id]
            model.query = .init(text: "-9223372036854775808", valueKind: .number, columnKinds: [.number])
            await model.search()
            let action = try #require(model.observations.first(where: { $0.table.name == "keyed" && $0.column == "id" }))
            let shadow = try #require(model.observations.first(where: { $0.table.name == "keyed" && $0.column == "shadow" }))
            #expect(shadow.hasMatches && !model.canOpenMatch(shadow))
            #expect(model.observations.filter({ $0.table.name == "compound" }).allSatisfy { !model.canOpenMatch($0) })
            try #require(model.canOpenMatch(action), Comment(rawValue: model.error ?? action.notice ?? "Exact native key receipt unavailable."))
            let before = Set(workspace.documents.map(\.id))
            await model.openMatch(action)
            let opened = try #require(workspace.documents.first(where: { !before.contains($0.id) }),
                Comment(rawValue: model.error ?? "The original DuckDB row was not opened."))
            #expect(opened.profileID == profile.id && opened.table == keyed.reference)
            #expect(opened.tableResult?.rows == [["-9223372036854775808", "-9223372036854775808", "original"]])
            #expect(opened.tableLoadedConfiguration?.filterExpression == action.predicate && opened.grid?.canEdit == false)
            #expect(opened.runtime?.sessionId != ordinary && opened.runtime?.policy.readOnly == true)
            #expect(opened.runtime?.capabilities.contains(DuckDBValueSearchAdmission.capability) == false)
            #expect(!model.canOpenMatch(action))
            let reopenedOwner = try #require(opened.runtime?.sessionId)
            await workspace.closeDatabaseValueSearch()
            await workspace.run(opened)
            #expect(opened.runtime?.sessionId == reopenedOwner && opened.runtime?.connectionState == .connected)
            #expect(opened.tableResult?.rows == [["-9223372036854775808", "-9223372036854775808", "original"]])
            let refreshed = try #require(workspace.makeDatabaseValueSearch(profile))
            await refreshed.loadTables()
            refreshed.selectedTables = [keyed.id]
            refreshed.query = model.query
            await refreshed.search()
            let stale = try #require(refreshed.observations.first(where: { $0.table.name == "keyed" && $0.column == "id" }))
            try #require(refreshed.canOpenMatch(stale))
            let published = Set(workspace.documents.map(\.id))
            try FileManager.default.removeItem(at: alias)
            try FileManager.default.createSymbolicLink(at: alias, withDestinationURL: replacement)
            await refreshed.openMatch(stale)
            #expect(Set(workspace.documents.map(\.id)) == published)
            #expect(refreshed.error != nil && !refreshed.canOpenMatch(stale))
            await workspace.closeDatabaseValueSearch()
            await workspace.shutdown()
            #expect(try Data(contentsOf: original) == bytes && Data(contentsOf: replacement) == bytes)
        } catch {
            await workspace.shutdown()
            throw error
        }
    }
}
