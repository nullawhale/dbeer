import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBReadOnlySchemaWatchTests {
    private struct Fixture: Decodable {
        struct Connect: Decodable { let connection: ConnectionSettings }
        struct Batch: Decodable { let catalogMetadata: CatalogMetadataPageRequest }
        struct Poll: Decodable { let schemaObservation: SchemaObservationRequest }
        let sourceCapability: String
        let keyCapability: String
        let source: Connect
        let observer: Connect
        let batch: Batch
        let poll: Poll
    }

    private var root: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func fixture() throws -> Fixture {
        let path = root.appendingPathComponent("protocol/fixtures/duckdb-readonly-schema-watch-v1.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: path))
    }

    @Test func sharedWatchOnlyUsesAnExplicitServiceAndPairedKeyMetadata() throws {
        let input = try fixture()
        #expect(input.sourceCapability == DuckDBSchemaWatchAdmission.readOnlySourceCapability)
        #expect(input.keyCapability == DuckDBCatalogAdmission.keyMetadataCapability)
        let profile = SavedConnection(name: "Read-only", settings: input.source.connection)
        #expect(input.source.connection.hasValidNativeFields && DuckDBSchemaWatchAdmission.allows(profile))
        var observer = input.observer.connection
        #expect(observer.hasValidNativeFields && observer.duckdbSchemaWatchSource == "original-service")
        observer.duckdbSchemaWatchSource = nil
        #expect(!observer.hasValidNativeFields)
        let base: Set<String> = [DuckDBCatalogAdmission.metadataCapability, "catalogMetadataV1", "duckdbReadOnlyV1", "serverReadOnly"]
        let service = base.union([input.sourceCapability, input.keyCapability])
        #expect(DuckDBSchemaWatchAdmission.allowsReadOnlySource(service))
        #expect(!DuckDBSchemaWatchAdmission.allowsReadOnlySource(base))
        #expect(!DuckDBSchemaWatchAdmission.allowsReadOnlySource(service.union([DuckDBValueSearchAdmission.capability])))
        #expect(!DuckDBSchemaWatchAdmission.allowsReadOnlySource(DuckDBSchemaWatchAdmission.ownerCapabilities))
        for selector in input.batch.catalogMetadata.selectors {
            #expect(DuckDBCatalogAdmission.supportsPagedMetadata(selector, capabilities: service))
            #expect(!DuckDBCatalogAdmission.supportsPagedMetadata(selector, capabilities: base))
            var changed = selector
            changed.objectKind = "view"
            #expect(!DuckDBCatalogAdmission.supportsPagedMetadata(changed, capabilities: service))
        }
        #expect(input.poll.schemaObservation.valid && input.poll.schemaObservation.action == "poll")
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_MULTIPLE_KEYS"] != nil))
    func readonlyObservationKeepsBuildExplicitAndRetiresOnlySelectedTableResults() async throws {
        let env = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let database = try #require(env["DBEER_TEST_DUCKDB_MULTIPLE_KEYS"])
        let directory = root.appendingPathComponent("build/duckdb-readonly-watch/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let selected = directory.appendingPathComponent("selected.duckdb")
        let retired = directory.appendingPathComponent("retired.duckdb")
        try FileManager.default.copyItem(at: URL(fileURLWithPath: database), to: selected)
        let original = try Data(contentsOf: selected)
        let profile = SavedConnection(name: "Observe schema", settings: .init(host: "", port: 0, database: "", user: "",
            password: "", sslMode: "disable", engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: selected.path)))
        let store = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
        let workspace = ApplicationWorkspace(connectionStore: store, credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("links.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, helperFactory: { BackendClient(executableURL: helper) })
        await workspace.start()
        do {
            try #require(!workspace.supportsERSchemaObservation(.duckdb, profileID: profile.id))
            await workspace.connectProfile(profile.id)
            try #require(workspace.supportsERSchemaObservation(.duckdb, profileID: profile.id))
            let context = try #require(workspace.erConnectedProfileContext(profile.id))
            let items = CatalogNode(profileID: profile.id, name: "items", kind: .object,
                schema: "main", object: "items", objectKind: "table", engine: .duckdb)
            let parent = CatalogNode(profileID: profile.id, name: "parent", kind: .object,
                schema: "main", object: "parent", objectKind: "table", engine: .duckdb)
            let loaded = try #require(await workspace.openData(items, inNewTab: true))
            let unrelated = try #require(await workspace.openData(parent, inNewTab: true))
            let diagram = try #require(workspace.openERDiagram(items))
            let graph = try #require(diagram.erDiagramModel)
            graph.add(.init(profileID: profile.id, schema: "main", name: "other"))
            let observation = try await buildAndObserve(workspace, diagram, graph)
            #expect(workspace.erConnectedProfileContext(profile.id) == context)
            #expect(!loaded.tableNeedsExplicitLoad && loaded.grid?.resultIsStale == false)
            let identity = loaded.tableResult?.queryId
            let draft = workspace.newDocument(profileID: profile.id, text: "")
            await workspace.loadCompletionCatalog(profile.id, refresh: true)
            try #require(workspace.completionContext(document: draft).catalog.count == 3)
            try FileManager.default.moveItem(at: selected, to: retired)
            try FileManager.default.copyItem(at: retired, to: selected)
            await observation.refresh()
            #expect(!observation.enabled && !observation.isBusy)
            #expect(graph.metadata.values.allSatisfy { !$0.columnState.isAvailable && !$0.relationshipState.isAvailable })
            #expect(loaded.tableNeedsExplicitLoad && loaded.grid?.resultIsStale == true)
            #expect(loaded.tableForeignKeys.isEmpty && !TableBrowseNavigation.supportsMorePages(document: loaded))
            #expect(loaded.tableResult?.queryId == identity && loaded.tableNextCursor == nil)
            #expect(!unrelated.tableNeedsExplicitLoad && unrelated.grid?.resultIsStale == false)
            #expect(workspace.completionContext(document: draft).catalog.isEmpty && draft.runtime == nil)
            await observation.stop()
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: retired) == original)
        #expect(try Data(contentsOf: selected) == original)
    }

    private func buildAndObserve(_ workspace: ApplicationWorkspace, _ diagram: SQLDocument,
                                 _ graph: ERDiagramModel) async throws -> ERSchemaObservation {
        await workspace.buildERDiagram(diagram)
        try #require(graph.metadata.count == 2 && graph.metadata.values.allSatisfy { $0.columnState.isAvailable && $0.relationshipState.isAvailable })
        #expect(graph.relationships.contains { $0.key.columns.map(\.source) == ["group_id", "code"] })
        await workspace.toggleERSchemaObservation(diagram)
        let observation = try #require(graph.schemaObservation)
        try #require(observation.enabled)
        #expect(graph.metadata.values.allSatisfy { !$0.columnState.isAvailable && !$0.relationshipState.isAvailable })
        let restored = ERDiagramModel(stored: graph.stored)
        #expect(restored.schemaObservation == nil && restored.context == nil)
        await workspace.buildERDiagram(diagram)
        await observation.refresh()
        #expect(graph.metadata.values.allSatisfy { $0.columnState.isAvailable && $0.relationshipState.isAvailable })
        return observation
    }
}
