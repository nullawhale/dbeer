import Foundation
import Testing
@testable import DBeer

struct DuckDBRelationReadTests {
    private var root: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func fields(_ name: String = "search-preview") throws -> [String: Any] {
        let path = root.appendingPathComponent("protocol/fixtures/duckdb-\(name)-v1.json")
        return try #require(JSONSerialization.jsonObject(with: Data(contentsOf: path)) as? [String: Any])
    }

    private func command(_ key: String, from name: String = "search-preview") throws -> BackendCommand {
        let contents = try fields(name)
        let object = try #require(contents[key])
        return try JSONDecoder().decode(BackendCommand.self, from: JSONSerialization.data(withJSONObject: object))
    }

    private var ordinary: Set<String> {
        DuckDBIncomingRelationsAdmission.ownerCapabilities.union(DuckDBCatalogAdmission.sampleCapabilities)
            .union([DuckDBCatalogAdmission.sortCapability, DuckDBCatalogAdmission.exactCapability])
    }

    @Test func exactIncomingRequiresNativeParentAndSeparateNegotiation() throws {
        let metadata = try fields("exact-incoming")
        let marker = try #require(metadata["capability"] as? String)
        #expect(marker == DuckDBIncomingRelationsAdmission.exactCapability)
        let request = try #require(try command("command", from: "exact-incoming").catalog)
        #expect(request.duckDBIncomingSourceQueryId == "original-parent")
        #expect(!DuckDBCatalogAdmission.admits(request, capabilities: ordinary))
        let allowed = ordinary.union([marker])
        #expect(DuckDBCatalogAdmission.admits(request, capabilities: allowed))
        for missing in [NativeValue.capability, DuckDBCatalogAdmission.exactCapability, "serverReadOnly",
                        DuckDBIncomingRelationsAdmission.capability] {
            #expect(!DuckDBCatalogAdmission.admits(request, capabilities: allowed.subtracting([missing])))
        }
        let filter = CatalogFilter(column: "region", operator: "eq", value: "1")
        let keys = [["name": "region", "nativeType": "UTINYINT", "primaryKey": "2", "nullable": "false"],
                    ["name": "born", "nativeType": "DATE", "primaryKey": "1", "nullable": "false"]]
        #expect(!DuckDBValueSearchAdmission.verifiesPrimaryKey(keys, filter: filter, nativeType: "UTINYINT", compound: false))
        #expect(DuckDBValueSearchAdmission.verifiesPrimaryKey(keys, filter: filter, nativeType: "UTINYINT", compound: true))
        var invalid = keys
        invalid[0]["primaryKey"] = "1"
        #expect(!DuckDBValueSearchAdmission.verifiesPrimaryKey(invalid, filter: filter, nativeType: "UTINYINT", compound: true))
        invalid[0]["primaryKey"] = "0"
        #expect(!DuckDBValueSearchAdmission.verifiesPrimaryKey(invalid, filter: filter, nativeType: "UTINYINT", compound: true))
    }

    @Test func filteredViewsRequireTheOrdinaryReadOnlyOwnerOrDedicatedFindData() throws {
        let metadata = try fields()
        let marker = try #require(metadata["viewFilterCapability"] as? String)
        #expect(marker == DuckDBCatalogAdmission.viewFilterCapability)
        var view = try #require(try command("search").catalog)
        #expect(!DuckDBCatalogAdmission.admits(view, capabilities: ordinary))
        let allowed = ordinary.union([marker])
        #expect(DuckDBCatalogAdmission.admits(view, capabilities: allowed))
        #expect(!DuckDBCatalogAdmission.admits(view, capabilities: allowed.subtracting([duckDBReadOnlyCapability])))
        view.page = 1
        #expect(!DuckDBCatalogAdmission.admits(view, capabilities: allowed))
        view.page = 0
        view.sort = [.init(column: "id", direction: "asc")]
        #expect(!DuckDBCatalogAdmission.admits(view, capabilities: allowed))
    }

    @Test func olderSearchOwnersCannotReadAdditionalColumns() throws {
        let metadata = try fields()
        #expect(metadata["capability"] as? String == DuckDBSearchPreview.capability)
        var settings = try #require(try command("connect").connection)
        #expect(settings.hasValidNativeFields && settings.duckdbSearchPreview == true)
        settings.duckdbSearchRelations = nil
        #expect(!settings.hasValidNativeFields)
        let owner = DuckDBValueSearchAdmission.previewOwnerCapabilities
        #expect(DuckDBValueSearchAdmission.validOwner(Array(owner)))
        #expect(!DuckDBValueSearchAdmission.validOwner(Array(owner.union(["execute"]))))
    }

    @Test func filteredRowsRequireOriginalObservationAndNoPaging() throws {
        var preview = try command("preview")
        #expect(!DuckDBValueSearchAdmission.admits(preview, extended: true, relations: true))
        #expect(DuckDBValueSearchAdmission.admits(preview, extended: true, relations: true, preview: true))
        let request = try #require(preview.catalog)
        #expect(!DuckDBCatalogAdmission.admits(request, capabilities: ordinary))
        #expect(request.duckDBSearchSourceQueryId == "observation")
        preview.queryId = "observation"
        #expect(!DuckDBSearchPreview.admits(preview))
        preview.queryId = "filtered"
        preview.catalog?.page = 0
        #expect(!DuckDBSearchPreview.admits(preview))
        preview.catalog?.page = nil
        preview.catalog?.duckDBSearchSourceQueryId = nil
        #expect(!DuckDBSearchPreview.admits(preview))
    }

    @Test func previewTerminalRetainsNativeBoundsAndNeverAuthorizesARow() throws {
        let request = try #require(try command("preview").catalog)
        var generated = BackendCommand.catalog(sessionId: "find", queryId: "filtered", request: request)
        generated.resultValues = NativeValue.format
        #expect(DuckDBSearchPreview.admits(generated))
        let object = try #require(try fields()["reply"])
        var reply = try JSONDecoder().decode(BackendMessage.self, from: JSONSerialization.data(withJSONObject: object))
        #expect(DuckDBSearchPreview(reply, request: request)?.rows.count == 2)
        #expect(!DuckDBValueSearchAdmission.authorizesMatch(reply, request: request, scalarKeys: true, extended: true))
        reply.duckdbSearchMatch = String(repeating: "a", count: 64)
        #expect(DuckDBSearchPreview(reply, request: request) == nil)
        reply.duckdbSearchMatch = nil
        reply.nextCursor = String(repeating: "c", count: 64)
        #expect(DuckDBSearchPreview(reply, request: request) == nil)
        reply.nextCursor = nil
        reply.rows?[1][1] = "2024-03-01"
        reply.nativeValues?[1][1].value = "2024-03-01"
        #expect(DuckDBSearchPreview(reply, request: request) == nil)
        reply.rows?[1][1] = "2024-02-29"
        reply.nativeValues?[1][1].value = "2024-02-29"
        reply.nativeValues?[1][1].nativeType = "VARCHAR"
        #expect(DuckDBSearchPreview(reply, request: request) == nil)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_RELATIONS_READ"] != nil))
    @MainActor
    func uniqueParentAndFilteredViewsNeverGrantWritesOrNewSessions() async throws {
        let env = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_RELATIONS_READ"]))
        let directory = root.appendingPathComponent("build/duckdb-relations-read/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("source.duckdb")
        try FileManager.default.copyItem(at: seed, to: file)
        let data = try Data(contentsOf: file)
        let profile = SavedConnection(name: "Read-only DuckDB", settings: .init(host: "", port: 0, database: "", user: "",
            password: "", sslMode: "disable", engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: file.path)))
        let store = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
        let workspace = ApplicationWorkspace(connectionStore: store, credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false,
            closeDecision: { _ in .discard }, helperFactory: { BackendClient(executableURL: helper) })
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            try await verifyIncoming(workspace, profile)
            try await verifyView(workspace, profile)
            try await verifySearch(workspace, profile)
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: file) == data)
        #expect(!FileManager.default.fileExists(atPath: file.path + ".wal"))
    }

    @MainActor
    private func verifyIncoming(_ workspace: ApplicationWorkspace, _ profile: SavedConnection) async throws {
        let target = CatalogNode(profileID: profile.id, name: "parents", kind: .object,
                                 schema: "main", object: "parents", objectKind: "table")
        let document = try #require(await workspace.openData(target))
        let owner = try #require(document.duckDBTableSession)
        let grid = try #require(document.grid)
        let null = try #require(grid.rows.first(where: { $0.values[0].kind == "null" }))
        let parent = try #require(grid.rows.first(where: { $0.values[0].value == "2024-02-29" && $0.values[1].value == "1" }))
        try #require(workspace.supportsIncomingRows(document))
        await workspace.discoverIncomingRows(document)
        let discovery = try #require(document.incomingRelationships)
        let relation = try #require(discovery.relationships.first, Comment(rawValue: discovery.notice ?? "No incoming keys."))
        let metadata = try fields("exact-incoming")
        let targetKey = try #require(metadata["targetKey"] as? [String])
        let sourceKey = try #require(metadata["sourceKey"] as? [String])
        #expect(discovery.complete && discovery.relationships.count == 1)
        #expect(relation.key.columns.map(\.target) == targetKey && relation.key.columns.map(\.source) == sourceKey)
        await workspace.followIncomingRelationship(relation, rowID: null.id, in: document, inNewTab: false)
        #expect(document.grid === grid && document.table?.name == "parents" && document.duckDBTableSession == owner)
        await workspace.followIncomingRelationship(relation, rowID: parent.id, in: document, inNewTab: false)
        try #require(document.table?.name == "children", Comment(rawValue: document.tableNavigationError ?? "No child rows."))
        #expect(document.grid?.rows.count == 1 && document.grid?.rows.first?.values.first?.value == "10")
        #expect(document.duckDBTableSession == owner && document.runtime?.policy.readOnly == true)
        #expect(!discovery.reader.contextIsCurrent)
    }

    @MainActor
    private func verifyView(_ workspace: ApplicationWorkspace, _ profile: SavedConnection) async throws {
        let view = CatalogNode(profileID: profile.id, name: "child_view", kind: .object,
                               schema: "main", object: "child_view", objectKind: "view")
        let document = try #require(await workspace.openData(view))
        let owner = try #require(document.runtime?.sessionId)
        let grid = try #require(document.grid)
        let row = try #require(grid.rows.firstIndex(where: { $0.values[1].value == "2024-02-29" }))
        let filter = try TableBrowseNavigation.cellFilter(.init(action: .equal, cell: .init(row: row, column: 1), rows: []),
            document: document, workspace: workspace, grid: grid)
        #expect(filter.filterExpression?.condition?.value == "2024-02-29")
        document.browseDraftConfiguration = filter
        let apply = try #require(TableBrowseNavigation.apply(document: document, workspace: workspace))
        await apply.value
        #expect(document.tableResult?.rows?.count == 2 && document.tableResult?.source == nil)
        #expect(document.runtime?.sessionId == owner && document.tableNextCursor == nil)
        #expect(TableBrowseNavigation.nextPage(document: document, workspace: workspace) == nil)
    }

    @MainActor
    private func verifySearch(_ workspace: ApplicationWorkspace, _ profile: SavedConnection) async throws {
        let model = try #require(workspace.makeDatabaseValueSearch(profile))
        await model.loadTables()
        let objects = model.objects.filter { ["children", "child_view"].contains($0.name) }
        try #require(objects.count == 2, Comment(rawValue: model.error ?? "Missing visible relations."))
        model.selectedTables = Set(objects.map(\.id))
        model.query = .init(text: "2024-02-29", valueKind: .date)
        await model.search()
        let matches = model.observations.filter { $0.column == "ref_day" }
        try #require(matches.count == 2)
        let documents = workspace.documents.map(\.id)
        for match in matches {
            try #require(match.returnedRows == 2 && model.canPreview(match), Comment(rawValue: model.error ?? match.notice ?? "No preview."))
            #expect(!model.canOpenMatch(match) && match.duckDBMatch == nil)
            await model.previewRows(match)
            let preview = try #require(model.preview, Comment(rawValue: model.error ?? "Missing preview."))
            #expect(preview.rows.count == 2 && preview.columns.count == 4 && preview.nativeValues.count == 2)
            #expect(Set(preview.rows.compactMap { $0[0] }) == Set(["10", "11"]))
            #expect(!model.canPreview(match) && workspace.documents.map(\.id) == documents)
            model.dismissPreview()
            #expect(model.preview == nil)
        }
        await model.search()
        let other = try #require(model.observations.first(where: { $0.column == "ref_day" }))
        #expect(!model.canPreview(matches[0]))
        await model.previewRows(matches[0])
        #expect(model.preview == nil)
        await model.previewRows(other)
        try #require(model.preview != nil)
        await workspace.closeDatabaseValueSearch()
        #expect(model.preview == nil && model.observations.isEmpty)
    }
}
