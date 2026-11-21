import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBTypedParameterTests {
    @Test func compiledSQLMatchesSharedTypedParameterFixture() throws {
        struct Fixture: Decodable {
            var execute: BackendCommand
            var duckDBPreparedSQL: String
        }
        let data = try Data(contentsOf: repository.appendingPathComponent("protocol/fixtures/query-parameters-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        let source = try #require(fixture.execute.sql)
        var parameters = try #require(fixture.execute.parameters)
        #expect(DuckDBQueryParameters.preparedSQL(source, parameters)?.utf8.elementsEqual(fixture.duckDBPreparedSQL.utf8) == true)
        let explain = ExplainRequest(sql: source, mode: .analyze, parameters: parameters)
        #expect(DuckDBExplainAdmission.preparedSQL(explain) == "EXPLAIN (ANALYZE, FORMAT JSON)\n" + fixture.duckDBPreparedSQL)
        let literals = #", ':not_bound', E'quoted\' :not_bound', "id:not_bound", $tag$:not_bound$tag$ /* outer /* :not_bound */ :not_bound */ --:not_bound"#
        #expect(DuckDBQueryParameters.preparedSQL("SELECT :label" + literals, parameters) == "SELECT CAST($1 AS VARCHAR)" + literals)
        for invalid in ["SELECT :label, ?", "SELECT :label, $1", "SELECT :label, $other", "SELECT :label, name$x",
                        "SELECT :missing", #"SELECT :label, ':ambiguous\' :label'"#] {
            #expect(DuckDBQueryParameters.preparedSQL(invalid, parameters) == nil)
        }
        let amount = try #require(parameters.firstIndex { $0.type == .decimal })
        parameters[amount].value = String(repeating: "9", count: 39)
        #expect(DuckDBQueryParameters.preparedSQL("SELECT :label", parameters) == nil)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_TYPED_PARAMETERS"] == "1"))
    func normalWorkspaceBindsExactReadOnlyValues() async throws {
        let parameters: [QueryParameterBinding] = [
            .init(name: "label", type: .text, value: "é '' :not_sql"),
            .init(name: "id", type: .integer, value: "9223372036854775807"),
            .init(name: "amount", type: .decimal, value: "-9223372036854771.5807000000000000000000"),
            .init(name: "flag", type: .boolean, value: "false"),
            .init(name: "day", type: .date, value: "0001-01-01"),
            .init(name: "moment", type: .timestamp, value: "9999-12-31 23:59:59.123456"),
            .init(name: "missing", type: .integer, value: nil),
            .init(name: "unused", type: .text, value: ""),
            .init(name: "limit", type: .integer, value: "47"),
        ]
        let definitions = parameters.map { SQLParameterDefinition(name: $0.name, type: $0.type) }
        let path = try await prepareFile()
        defer { try? FileManager.default.removeItem(at: path.deletingLastPathComponent()) }
        let before = try Data(contentsOf: path)
        let defaultsName = "DBeer.DuckDBTyped." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer { defaults.removePersistentDomain(forName: defaultsName) }
        let profile = SavedConnection(name: "Typed local fixture", settings: settings(path))
        var prompts = 0
        var authorizeAnalyze = false
        var decisions: [OperationConfirmation] = []
        let workspace = makeWorkspace(directory: path.deletingLastPathComponent(), defaults: defaults, profile: profile,
            parameters: { requested, chosen in
                #expect(requested == definitions && chosen.id == profile.id)
                prompts += 1
                return parameters
            }, review: { decision in
                decisions.append(decision)
                return authorizeAnalyze
            })
        do {
            await workspace.start()
            let sql = "SELECT :id AS big, :label AS label, :amount AS amount, :flag AS flag, :day AS day, :moment AS moment, :missing AS missing, :id AS repeated"
            let document = workspace.newDocument(profileID: profile.id, text: sql)
            document.queryParameters = definitions
            await workspace.run(document, sql: sql)
            let owner = try #require(document.runtime)
            let result = try #require(owner.result, Comment(rawValue: document.localError ?? "No bound result"))
            #expect(prompts == 1)
            #expect(owner.capabilities.contains(DuckDBQueryParameters.queryCapability) && owner.transactionStatus == .idle)
            let expected: [[String?]] = [["9223372036854775807", "é '' :not_sql", "-9223372036854771.5807000000000000000000",
                "false", "0001-01-01", "9999-12-31 23:59:59.123456", nil, "9223372036854775807"]]
            #expect(result.rows == expected)
            #expect(result.nativeValues?.first?.map(\.nativeType) == ["BIGINT", "VARCHAR", "DECIMAL(38,22)", "BOOLEAN", "DATE", "TIMESTAMP", "BIGINT", "BIGINT"])
            let native = try #require(result.nativeValues?.first)
            #expect(native.count == 8 && native[6].kind == "null")

            let ownerID = try #require(owner.sessionId)
            let planSQL = "SELECT i % 3 AS k, count(*) FROM range(1000) AS src(i) WHERE i < :limit GROUP BY k ORDER BY k"
            document.text = planSQL
            let fragment = try #require(SQLExecutionFragment.resolve(text: planSQL,
                selection: NSRange(location: 0, length: planSQL.utf16.count), engine: .duckdb))
            await workspace.explainResolved(document, fragment: fragment, mode: .plan)
            let estimated = try #require(document.explainPlan?.result, Comment(rawValue: document.localError ?? "No bound Estimate"))
            #expect(estimated.mode == .plan && estimated.status == "tree" && decisions.isEmpty)
            #expect(document.explainPlan?.request.parameters == parameters && document.explainPlan?.request.context?.sessionId == ownerID)

            await workspace.explainResolved(document, fragment: fragment, mode: .analyze)
            #expect(decisions.count == 1 && document.explainPlan?.result == nil)
            let reviewed = try #require(decisions.first?.assessment.operations.first?.explain?.sql)
            #expect(reviewed == "EXPLAIN (ANALYZE, FORMAT JSON)\nSELECT i % 3 AS k, count(*) FROM range(1000) AS src(i) WHERE i < CAST($1 AS BIGINT) GROUP BY k ORDER BY k")
            authorizeAnalyze = true
            await workspace.explainResolved(document, fragment: fragment, mode: .analyze)
            let analyzed = try #require(document.explainPlan?.result, Comment(rawValue: document.localError ?? "No bound Analyze"))
            #expect(prompts == 4 && decisions.count == 2 && analyzed.mode == .analyze && analyzed.status == "tree")
            #expect(analyzed.nodes.contains { $0.metrics["operatorRows"]?.value == "47" })
            #expect(document.runtime === owner && owner.sessionId == ownerID && owner.transactionStatus == .idle)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: path) == before)
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private var executable: URL {
        ProcessInfo.processInfo.environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? repository.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
    }

    private func settings(_ path: URL) -> ConnectionSettings {
        .init(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable", engine: .duckdb,
            policy: .init(environment: .development, readOnly: true), duckdb: .init(path: path.path))
    }

    private func prepareFile() async throws -> URL {
        let directory = repository.appendingPathComponent("build/duckdb-typed-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let file = directory.appendingPathComponent("typed fixture.duckdb")
        let creator = BackendClient(executableURL: executable)
        do {
            try await creator.start()
            let reply = try await creator.request(.duckDBCreate(settings(file)))
            try #require(reply.type == "duckdb.create.result")
            _ = await creator.shutdown()
            return file
        } catch {
            _ = await creator.shutdown()
            try? FileManager.default.removeItem(at: directory)
            throw error
        }
    }

    private func makeWorkspace(directory: URL, defaults: UserDefaults, profile: SavedConnection,
                               parameters: @escaping @MainActor ([SQLParameterDefinition], SavedConnection) async -> [QueryParameterBinding]?,
                               review: @escaping @MainActor (OperationConfirmation) async -> Bool) -> ApplicationWorkspace {
        let snapshots = ResultSnapshotStore(rootURL: directory.appendingPathComponent("snapshots"))
        let themes = EditorThemeStore(defaults: defaults, directory: directory.appendingPathComponent("themes"))
        return ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id)),
            credentialStore: MemoryConnectionCredentialStore(), documentStore: MemorySQLDocumentStore(),
            commandShortcuts: AppShortcutStore(defaults: defaults), copySettings: ResultCopySettings(defaults: defaults),
            editorThemes: themes, appearance: AppAppearance(defaults: defaults, editorThemes: themes),
            sqlFolders: SQLFolderLibrary(automaticallyRefresh: false), sqlLibrary: SQLLibrary(),
            tableBrowsePresets: TableBrowsePresetStore(fileURL: directory.appendingPathComponent("presets.json")),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            resultSnapshots: ResultSnapshotsModel(store: snapshots),
            planArtifacts: PlanArtifactsModel(store: PlanArtifactStore(rootURL: directory.appendingPathComponent("evidence"))),
            investigations: InvestigationLibraryModel(store: MemoryInvestigationStore(), snapshotStore: snapshots, autosaveDelay: nil),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: review,
            queryParameterDecision: parameters, helperFactory: { BackendClient(executableURL: executable) })
    }
}
