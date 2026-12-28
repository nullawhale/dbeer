import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBJoinCompletionTests {
    private struct Fixture: Decodable {
        struct Completion: Decodable { let catalog: CatalogRequest }
        struct Discovery: Decodable { let catalogMetadata: CatalogMetadataPageRequest }
        let completionCapability: String
        let discoveryCapability: String
        let completion: Completion
        let discovery: Discovery
        let tables: [[String: String]]
        let source: String
        let predicate: String
    }

    private var root: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func fixture() throws -> Fixture {
        let file = root.appendingPathComponent("protocol/fixtures/duckdb-er-completion-v1.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
    }

    @Test func onlyCompleteDeclaredMetadataCanSeedEditorAssistance() throws {
        let input = try fixture()
        let base: Set<String> = [DuckDBCatalogAdmission.catalogCapability, DuckDBCatalogAdmission.metadataCapability, "catalogMetadataV1"]
        #expect(input.completionCapability == DuckDBCatalogAdmission.completionCapability)
        #expect(input.discoveryCapability == DuckDBCatalogAdmission.discoveryCapability)
        #expect(!DuckDBCatalogAdmission.admits(input.completion.catalog, capabilities: base))
        #expect(DuckDBCatalogAdmission.admits(input.completion.catalog, capabilities: base.union([input.completionCapability])))
        for selector in input.discovery.catalogMetadata.selectors {
            #expect(!DuckDBCatalogAdmission.supportsPagedMetadata(selector, capabilities: base))
            #expect(DuckDBCatalogAdmission.supportsPagedMetadata(selector, capabilities: base.union([input.discoveryCapability])))
        }
        let owner = ERDiagramLoadContext(profileID: UUID(), sessionID: "original", serviceGeneration: UUID(),
                                         settingsRevision: UUID(), engine: .duckdb, database: "")
        var catalog = SQLCompletionCatalog()
        catalog.recordDuckDB(input.tables, owner: owner)
        #expect(catalog.duckDBOwner(owner.profileID) == owner)
        let relation = try #require(catalog.context(profileID: owner.profileID).catalog.first)
        #expect(relation.foreignKeys.first?.columns.map(\.source) == ["group_id", "code"])
        for invalid in ["logical", "different"] {
            var changed = input.tables
            let original = try #require(changed[0]["foreignKeys"])
            changed[0]["foreignKeys"] = original.replacingOccurrences(of: invalid == "logical" ? "declared" : "label", with: invalid)
            catalog.recordDuckDB(changed, owner: owner)
            #expect(catalog.duckDBOwner(owner.profileID) == nil)
            #expect(catalog.context(profileID: owner.profileID).catalog.isEmpty)
        }
        catalog.recordDuckDB([input.tables[0]], owner: owner)
        #expect(catalog.duckDBOwner(owner.profileID) == nil)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_PREDICATES_FILE"] != nil))
    func confirmedTemporalJoinUsesTheSameExactPredicateInTheEditorAndDraft() async throws {
        let env = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_PREDICATES_FILE"]))
        let directory = root.appendingPathComponent("build/duckdb-temporal-join/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let original = directory.appendingPathComponent("source.duckdb")
        try FileManager.default.copyItem(at: seed, to: original)
        let profile = SavedConnection(name: "Temporal", settings: .init(host: "", port: 0, database: "", user: "",
            password: "", sslMode: "disable", engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: original.path)))
        let store = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
        let workspace = ApplicationWorkspace(connectionStore: store, credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("links.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: { _ in false },
            helperFactory: { BackendClient(executableURL: helper) })
        let language = SQLLanguageService(helperURL: helper)
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            await workspace.loadCompletionCatalog(profile.id, refresh: true)
            let owner = try #require(workspace.services[profile.id]?.sessionId)
            let source = TableReference(schema: "main", name: "compound", kind: "table")
            let target = TableReference(schema: "main", name: "days", kind: "table")
            let link = LogicalRelationship(name: "Local day", source: .init(profile: profile, reference: source),
                target: .init(profile: profile, reference: target),
                columns: [.init(source: "id", target: "id", sourceType: "DATE", targetType: "DATE")])
            await workspace.logicalRelationships.load()
            try await workspace.logicalRelationships.saveConfirmed(link)
            let editor = workspace.newDocument(profileID: profile.id, text: "SELECT * FROM compound c JOIN days d ON ")
            let context = workspace.completionContext(document: editor)
            language.update(documentID: editor.id, text: editor.text, engine: .duckdb, context: context)
            let items = await language.completion(documentID: editor.id, offset: editor.text.utf16.count)
            #expect(items.contains { $0.replacement == #""c"."id" = "d"."id""# && $0.detail?.contains("Local confirmed relationship") == true })
            let draft = try await workspace.draftDuckDBLink(link)
            #expect(draft.text.contains(#""source_row"."id" = "target_row"."id""#))
            #expect(!draft.text.contains("ATTACH") && draft.runtime == nil && editor.runtime == nil)
            #expect(workspace.services[profile.id]?.sessionId == owner)
            await workspace.run(draft, sql: draft.text)
            #expect(draft.runtime?.result?.rows?.count == 3)
            #expect(draft.runtime?.policy.readOnly == true && workspace.services[profile.id]?.sessionId == owner)
        } catch {
            await language.shutdown()
            await workspace.shutdown()
            throw error
        }
        await language.shutdown()
        await workspace.shutdown()
        #expect(try Data(contentsOf: original) == Data(contentsOf: seed))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_MULTIPLE_KEYS"] != nil))
    func connectedServiceFeedsOfflineJOINAndERDiscoveryWithoutOpeningATabSession() async throws {
        let env = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let database = try #require(env["DBEER_TEST_DUCKDB_MULTIPLE_KEYS"])
        let directory = root.appendingPathComponent("build/duckdb-join-completion/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let original = directory.appendingPathComponent("source.duckdb")
        try FileManager.default.copyItem(at: URL(fileURLWithPath: database), to: original)
        let bytes = try Data(contentsOf: original)
        let profile = SavedConnection(name: "Connected DuckDB", settings: .init(host: "", port: 0, database: "", user: "",
            password: "", sslMode: "disable", engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: original.path)))
        let store = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
        let workspace = ApplicationWorkspace(connectionStore: store, credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("links.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: { _ in false },
            helperFactory: { BackendClient(executableURL: helper) })
        let language = SQLLanguageService(helperURL: helper)
        await workspace.start()
        do {
            let input = try fixture()
            let document = workspace.newDocument(profileID: profile.id, text: input.source)
            #expect(workspace.completionContext(document: document).catalog.isEmpty)
            #expect(workspace.services.isEmpty && document.runtime == nil)
            await workspace.connectProfile(profile.id)
            await workspace.loadCompletionCatalog(profile.id, refresh: true)
            let sessionID = try #require(workspace.services[profile.id]?.sessionId)
            let context = workspace.completionContext(document: document)
            try #require(context.catalog.count == 3)
            language.update(documentID: document.id, text: document.text, engine: .duckdb, context: context)
            let declared = await language.completion(documentID: document.id, offset: document.text.utf16.count)
            #expect(declared.contains { $0.replacement == input.predicate && $0.detail?.contains("Foreign key") == true })
            try await verifyConfirmedLink(workspace, language, profile, document)
            try await verifyDiscovery(workspace, profile)
            #expect(document.runtime == nil && workspace.services[profile.id]?.sessionId == sessionID)
            let disconnected = await workspace.disconnectProfile(profile.id)
            let closed = workspace.completionContext(document: document)
            #expect(disconnected && closed.catalog.isEmpty)
            language.update(documentID: document.id, text: document.text, engine: .duckdb, context: closed)
            let stale = await language.completion(documentID: document.id, offset: document.text.utf16.count)
            #expect(!stale.contains { $0.kind == 15 })
            #expect(try Data(contentsOf: original) == bytes)
        } catch {
            await language.shutdown()
            await workspace.shutdown()
            throw error
        }
        await language.shutdown()
        await workspace.shutdown()
    }

    private func verifyConfirmedLink(_ workspace: ApplicationWorkspace, _ language: SQLLanguageService,
                                     _ profile: SavedConnection, _ document: SQLDocument) async throws {
        await workspace.logicalRelationships.load()
        let source = TableReference(schema: "main", name: "items", kind: "table")
        let target = TableReference(schema: "main", name: "other", kind: "table")
        let link = LogicalRelationship(name: "Local ID", source: .init(profile: profile, reference: source),
            target: .init(profile: profile, reference: target),
            columns: [.init(source: "id", target: "id", sourceType: "INTEGER", targetType: "INTEGER")])
        try await workspace.logicalRelationships.saveConfirmed(link)
        let context = workspace.completionContext(document: document)
        language.update(documentID: document.id, text: document.text, engine: .duckdb, context: context)
        let items = await language.completion(documentID: document.id, offset: document.text.utf16.count)
        #expect(items.contains { $0.replacement == #""i"."id" = "o"."id""# && $0.detail?.contains("Local confirmed relationship") == true })
        var changed = link
        changed.columns[0].sourceType = "BIGINT"
        changed.columns[0].targetType = "BIGINT"
        #expect(LogicalRelationshipJOIN.unavailableReason(changed, context: context, profile: profile) != nil)
        changed = link
        changed.target = .init(profileID: UUID(), engine: .duckdb, profileFingerprint: link.target.profileFingerprint,
                               schema: "main", name: "other")
        #expect(LogicalRelationshipJOIN.unavailableReason(changed, context: context, profile: profile) != nil)
    }

    private func verifyDiscovery(_ workspace: ApplicationWorkspace, _ profile: SavedConnection) async throws {
        let node = CatalogNode(profileID: profile.id, name: "other", kind: .object,
            schema: "main", object: "other", objectKind: "table", engine: .duckdb)
        let document = try #require(workspace.openERDiagram(node))
        let model = try #require(document.erDiagramModel)
        await workspace.discoverERVisibleTables(document)
        #expect(model.visibleTableDiscovery?.complete == true && model.visibleTableDiscovery?.tables.count == 3)
        await workspace.discoverERNeighbours(document)
        let discovery = try #require(model.neighbourDiscovery)
        #expect(discovery.complete && discovery.sourceCount == 1 && discovery.sourcesChecked == 1)
        let key = try #require(discovery.relationships.first { $0.source.name == "items" })
        #expect(key.key.columns.map(\.source) == ["group_id", "code"])
        #expect(key.key.columns.map(\.target) == ["group_id", "label"])
    }
}
