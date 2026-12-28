import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBStorageInfoTests {
    private struct Fixture: Decodable {
        let version: Int
        let capability: String
        let command: BackendCommand
        let reply: BackendMessage
    }

    @Test func sharedScopeKeepsNativeSegmentFieldsAndRequiresAnOrdinaryOwner() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-storage-info-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let request = try #require(fixture.command.catalog)
        let sessionID = try #require(fixture.command.sessionId)
        let queryID = try #require(fixture.command.queryId)
        #expect(fixture.version == 1 && fixture.capability == DuckDBStorageInfoAdmission.capability)
        #expect(!DuckDBCatalogAdmission.admits(request, capabilities: DuckDBCatalogAdmission.capabilities))
        #expect(DuckDBCatalogAdmission.admits(request, capabilities: DuckDBStorageInfoAdmission.ownerCapabilities))
        #expect(BackendCommand.catalog(sessionId: sessionID, queryId: queryID, request: request).stream == nil)
        #expect(BackendCommand.catalog(sessionId: sessionID, request: .init(kind: "schemas")).stream == true)
        #expect(DuckDBStorageInfoAdmission.validReply(fixture.reply))
        #expect(fixture.reply.catalogRecords.map { $0["persistent"] } == ["true", "false"])
        #expect(fixture.reply.catalogRecords.map { $0["rowOffset"] } == ["0", "1"])

        let managed = DuckDBStorageInfoAdmission.managedOwnerCapabilities
        #expect(DuckDBCatalogAdmission.admits(request, capabilities: managed))
        #expect(!DuckDBCatalogAdmission.admits(request, capabilities: managed.subtracting([DuckDBCheckpoint.capability])))
        #expect(!DuckDBCatalogAdmission.admits(request, capabilities: managed.union(DuckDBStorageInfoAdmission.ownerCapabilities)))
        #expect(DuckDBStorageInfoAdmission.summary(fixture.reply)?.contains("1 persistent · 1 transient") == true)
        var duplicate = fixture.reply
        duplicate.rows?[1][4] = "0"
        #expect(!DuckDBStorageInfoAdmission.validReply(duplicate))

        var wrong = request
        wrong.objectKind = "view"
        #expect(!DuckDBStorageInfoAdmission.admits(wrong))
        wrong = request
        wrong.identity = ""
        #expect(!DuckDBStorageInfoAdmission.admits(wrong))
        wrong = request
        wrong.sort = []
        #expect(!DuckDBStorageInfoAdmission.admits(wrong))
        var altered = fixture.reply
        altered.rows?[1][6] = "01"
        #expect(!DuckDBStorageInfoAdmission.validReply(altered))
        altered = fixture.reply
        altered.connected = false
        #expect(!DuckDBStorageInfoAdmission.validReply(altered))
        altered = fixture.reply
        altered.truncated = true
        altered.displayNotice = DuckDBStorageInfoAdmission.partialNotice
        #expect(!DuckDBStorageInfoAdmission.validReply(altered))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_STORAGE_INFO"] == "1"))
    func workspaceInspectsTheDiscoveredTableAndResistsOwnerReplacement() async throws {
        let env = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let fixture = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_STORAGE_INFO_FILE"]))
        let directory = repository.appendingPathComponent("build/duckdb-storage-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let suiteName = "DBeer.DuckDBStorage." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suiteName))
        defer {
            defaults.removePersistentDomain(forName: suiteName)
            try? FileManager.default.removeItem(at: directory)
        }
        let source = directory.appendingPathComponent("owned storage fixture.duckdb")
        try FileManager.default.copyItem(at: fixture, to: source)
        let bytes = try Data(contentsOf: source)
        let profile = SavedConnection(name: "DuckDB storage fixture", settings: ConnectionSettings(
            host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: source.path)))
        let connectionStore = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
        let snapshots = ResultSnapshotStore(rootURL: directory.appendingPathComponent("snapshots"))
        let themes = EditorThemeStore(defaults: defaults, directory: directory.appendingPathComponent("themes"))
        let workspace = ApplicationWorkspace(connectionStore: connectionStore, credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), commandShortcuts: AppShortcutStore(defaults: defaults),
            copySettings: ResultCopySettings(defaults: defaults), editorThemes: themes,
            appearance: AppAppearance(defaults: defaults, editorThemes: themes), sqlFolders: SQLFolderLibrary(automaticallyRefresh: false),
            tableBrowsePresets: TableBrowsePresetStore(fileURL: directory.appendingPathComponent("presets.json")),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            resultSnapshots: ResultSnapshotsModel(store: snapshots),
            planArtifacts: PlanArtifactsModel(store: PlanArtifactStore(rootURL: directory.appendingPathComponent("plans"))),
            investigations: InvestigationLibraryModel(store: MemoryInvestigationStore(), snapshotStore: snapshots, autosaveDelay: nil),
            automaticallyWatchFiles: false, helperFactory: { BackendClient(executableURL: executable) })
        do {
            await workspace.start()
            await workspace.connectProfile(profile.id)
            let session = try #require(workspace.services[profile.id]?.sessionId)
            await workspace.loadSchemas(profile.id)
            let schema = try #require(workspace.catalogRoots[profile.id]?.first { $0.name == "main" })
            await workspace.expand(schema)
            let tables = try #require(schema.children?.first { $0.objectKind == "table" })
            await workspace.expand(tables)
            let table = try #require(tables.children?.first { $0.name == "witness" })
            #expect(table.duckDBStorageOwnerID == session && workspace.canInspectDuckDBStorage(table))
            await workspace.inspectDuckDBStorage(table)
            let inspection = try #require(workspace.inspection)
            let result = try #require(inspection.structure, Comment(rawValue: inspection.error ?? "Storage returned no result"))
            #expect(inspection.showsStorageInfo && !inspection.isLoading && inspection.definition == nil)
            #expect(result.sessionId == session && result.truncated != true && DuckDBStorageInfoAdmission.validReply(result))
            #expect(result.catalogRecords.contains { row in
                row["column"] == "label" && row["segmentType"] == "VARCHAR" && row["rowOffset"] == "0" &&
                    row["entryCount"] == "250" && row["persistent"] == "true"
            })

            #expect(await workspace.disconnectProfile(profile.id))
            await workspace.connectProfile(profile.id)
            #expect(workspace.services[profile.id]?.sessionId != nil && workspace.services[profile.id]?.sessionId != session)
            #expect(!workspace.canInspectDuckDBStorage(table))
            workspace.inspection = nil
            await workspace.inspectDuckDBStorage(table)
            #expect(workspace.inspection == nil)
            #expect(try Data(contentsOf: source) == bytes)
            #expect(!FileManager.default.fileExists(atPath: source.path + ".wal"))
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }
}
