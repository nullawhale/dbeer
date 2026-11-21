import Foundation
import Testing
@testable import DBeer

struct DuckDBSearchMatchTests {
    @Test func originalExactKeyReceiptRequiresClosedTransientScope() throws {
        struct Fixture: Decodable {
            let version: Int
            let capability: String
            let search: BackendCommand
            let reopen: BackendCommand
            let browse: BackendCommand
            let observation: BackendMessage
        }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let path = root.appendingPathComponent("protocol/fixtures/duckdb-search-match-open-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: path))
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
