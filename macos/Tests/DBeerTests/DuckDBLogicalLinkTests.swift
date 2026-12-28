import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBLogicalLinkTests {
    private var root: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func profile(_ path: String, _ name: String) -> SavedConnection {
        SavedConnection(name: name, settings: ConnectionSettings(host: "", port: 0, database: "", user: "", password: "",
            sslMode: "disable", engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: path)))
    }

    @Test func transientOwnerRequiresOrdinaryReadOnlySettings() throws {
        struct Wire: Decodable {
            struct Request: Decodable { let connection: ConnectionSettings }
            let capability: String
            let connect: Request
        }
        let fixture = root.appendingPathComponent("protocol/fixtures/duckdb-logical-link-v1.json")
        let wire = try JSONDecoder().decode(Wire.self, from: Data(contentsOf: fixture))
        #expect(wire.capability == LogicalRelationship.duckDBLinkCapability)
        var settings = wire.connect.connection
        #expect(settings.hasValidNativeFields && settings.duckdbLinkOwner == "connected-target")
        let profile = SavedConnection(name: "Profile", settings: settings)
        #expect(profile.settings(password: "").duckdbLinkOwner == nil)
        settings.sessionPurpose = DuckDBValueSearchAdmission.purpose
        #expect(!settings.hasValidNativeFields)
        settings = wire.connect.connection
        settings.duckdbSearchMatchOpen = String(repeating: "a", count: 64)
        #expect(!settings.hasValidNativeFields)
        settings = wire.connect.connection
        settings.policy.readOnly = false
        settings.duckdb?.reviewedWrites = true
        #expect(!settings.hasValidNativeFields)
    }

    @Test func distinctProfilesKeepExactIndependentBindings() throws {
        let left = profile("/fixture/src.duckdb", "Left")
        let right = profile("/fixture/dst.duckdb", "Right")
        let table = TableReference(schema: "main", name: "items", kind: "table")
        var link = LogicalRelationship(name: "Local mapping", source: .init(profile: left, reference: table),
            target: .init(profile: right, reference: table),
            columns: [.init(source: "id", target: "id", sourceType: "INTEGER", targetType: "INTEGER")])
        #expect(link.isValid && link.isCrossProfile && link.reversed.isValid)
        let encoded = try JSONEncoder().encode(link)
        #expect(!String(decoding: encoded, as: UTF8.self).contains("/fixture"))
        #expect(try JSONDecoder().decode(LogicalRelationship.self, from: encoded) == link)
        link.columns[0].targetType = "BIGINT"
        #expect(!link.isValid)
        link.columns[0].targetType = "INTEGER"
        link.target = .init(profileID: left.id, engine: .duckdb, profileFingerprint: link.target.profileFingerprint,
                            schema: "main", name: "items")
        #expect(!link.isValid)
        link.target = .init(profileID: right.id, engine: .sqlite, profileFingerprint: link.target.profileFingerprint,
                            schema: "main", name: "items")
        #expect(!link.isValid)
    }

    @Test func typedSuggestionsRequireTheWholeOrderedKeyAndExactTypes() throws {
        let left = profile("/fixture/src.duckdb", "Left")
        let right = profile("/fixture/dst.duckdb", "Right")
        let source = LogicalRelationshipEndpoint(profile: left, reference: .init(schema: "main", name: "items", kind: "table"))
        let target = LogicalRelationshipEndpoint(profile: right, reference: .init(schema: "main", name: "events", kind: "table"))
        let targetFields = [
            ERColumn(name: "stamp", nativeType: "TIMESTAMP_NS", nullable: false, primaryKeyPosition: 2),
            ERColumn(name: "scope", nativeType: "UHUGEINT", nullable: false, primaryKeyPosition: 1)
        ]
        func suggestions(_ type: String) -> [LogicalRelationshipSuggestion] {
            let sourceFields = [
                ERColumn(name: "event_stamp", nativeType: type, nullable: true, primaryKeyPosition: nil),
                ERColumn(name: "event_scope", nativeType: "UHUGEINT", nullable: false, primaryKeyPosition: nil)
            ]
            return LogicalRelationshipInference.suggestions(source: source, sourceColumns: sourceFields,
                target: target, targetColumns: targetFields)
        }
        let candidate = try #require(suggestions("TIMESTAMP_NS").first?.relationship)
        #expect(candidate.isCrossProfile && candidate.origin == .nameTypeSuggestion)
        #expect(candidate.columns.map(\.source) == ["event_scope", "event_stamp"])
        #expect(suggestions("TIMESTAMP").isEmpty)
    }

    @Test func typedKeyNavigationPreservesExactTemporalAndIntegerValues() throws {
        struct Samples: Decodable {
            struct Value: Decodable { let type: String; let canonical: String; let rejected: String }
            let samples: [Value]
        }
        let fixture = root.appendingPathComponent("protocol/fixtures/duckdb-search-predicates-v1.json")
        let samples = try JSONDecoder().decode(Samples.self, from: Data(contentsOf: fixture))
        let table = TableReference(schema: "main", name: "items", kind: "table")
        let left = profile("/fixture/src.duckdb", "Left")
        let right = profile("/fixture/dst.duckdb", "Right")
        for sample in samples.samples {
            let link = LogicalRelationship(name: "Exact", source: .init(profile: left, reference: table),
                target: .init(profile: right, reference: table),
                columns: [.init(source: "id", target: "key", sourceType: sample.type, targetType: sample.type)])
            #expect(link.isValid && link.isCrossProfile && DuckDBERJoin.supports(sample.type))
            let column = ResultColumn(index: 0, name: "id", engine: .duckdb, nativeType: sample.type)
            let kind = try #require(DuckDBSearchPredicates.kind(sample.type))
            var native = NativeValue(kind: kind, value: sample.canonical, engine: "duckdb", nativeType: sample.type)
            let captured = try #require(native.flatChangeValue(for: column) ?? native.navigationChangeValue(for: column))
            if kind == "native" {
                #expect(native.flatChangeValue(for: column) == nil)
                native.nativeType = "VARCHAR"
                #expect(native.navigationChangeValue(for: column) == nil)
                native.nativeType = sample.type
                native.value = sample.rejected
                #expect(native.navigationChangeValue(for: column) == nil)
            }
            let filters = try LogicalRelationshipNavigation.filters(link, sourceColumns: [column],
                sourceDeclarations: [sample.type], values: [captured])
            #expect(filters == [CatalogFilter(column: "key", operator: "eq", value: sample.canonical)])
            #expect(throws: Error.self) {
                try LogicalRelationshipNavigation.filters(link, sourceColumns: [column],
                    sourceDeclarations: [sample.type], values: [.init(kind: "text", value: sample.rejected)])
            }
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_LINK_SOURCE"] != nil))
    func confirmedCrossProfileMappingOpensPinnedTabsAndRestoresDisconnected() async throws {
        let env = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let left = profile(try #require(env["DBEER_TEST_DUCKDB_LINK_SOURCE"]), "Left")
        let right = profile(try #require(env["DBEER_TEST_DUCKDB_LINK_TARGET"]), "Right")
        let directory = root.appendingPathComponent("build/duckdb-link/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let library = MemoryConnectionLibraryStore(library: .init(connections: [left, right], selectedConnectionId: left.id))
        let documents = MemorySQLDocumentStore()
        let links = directory.appendingPathComponent("relationships.json")
        func makeWorkspace() -> ApplicationWorkspace {
            ApplicationWorkspace(connectionStore: library, credentialStore: MemoryConnectionCredentialStore(),
                documentStore: documents, logicalRelationships: LogicalRelationshipStore(fileURL: links),
                automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: { _ in false },
                helperFactory: { BackendClient(executableURL: helper) })
        }
        let workspace = makeWorkspace()
        await workspace.start()
        do {
            let link = try await confirm(workspace, left: left, right: right)
            let owners = try [left.id, right.id].map { id in try #require(workspace.services[id]?.sessionId) }
            try await verifyDiagram(workspace, link: link)
            try await verifyNavigation(workspace, link: link)
            let stored = try String(contentsOf: links, encoding: .utf8)
            #expect(!stored.contains("duckdbLinkOwner") && !stored.contains("link_source.duckdb"))
            for owner in owners { #expect(!stored.contains(owner)) }
            await workspace.flushDocuments()
            await workspace.shutdown()
            let restored = makeWorkspace()
            await restored.start()
            await restored.logicalRelationships.load()
            #expect(restored.services.isEmpty && restored.documents.allSatisfy { $0.runtime?.sessionId == nil })
            #expect(restored.logicalRelationships.relationship(id: link.id) == link)
            let graph = restored.documents.compactMap(\.erDiagramModel).first
            #expect(graph?.metadata.isEmpty == true && graph?.stored.sources.count == 2)
            #expect(graph?.relationships.first(where: { $0.logicalID == link.id })?.validationNotice != nil)
            await restored.shutdown()
        } catch {
            await workspace.shutdown()
            throw error
        }
    }

    private func confirm(_ workspace: ApplicationWorkspace, left: SavedConnection, right: SavedConnection) async throws -> LogicalRelationship {
        await workspace.logicalRelationships.load()
        workspace.editLogicalRelationship(sourceProfileID: left.id, reference: .init(schema: "main", name: "source_rows", kind: "table"))
        let editor = try #require(workspace.logicalRelationshipEditor)
        editor.name = "Two files"
        editor.targetProfileID = right.id
        editor.targetSchema = "main"
        editor.targetName = "target_rows"
        editor.columns = [.init(source: "ref", target: "id"), .init(source: "amount", target: "total")]
        await editor.validate()
        try #require(editor.canConfirm, Comment(rawValue: editor.error ?? "Validation failed"))
        #expect(workspace.logicalRelationships.relationships.isEmpty)
        await editor.confirm(in: workspace.logicalRelationships)
        try #require(editor.saved)
        workspace.dismissLogicalRelationships()
        return try #require(workspace.logicalRelationships.relationships.first)
    }

    private func verifyDiagram(_ workspace: ApplicationWorkspace, link: LogicalRelationship) async throws {
        let node = CatalogNode(profileID: link.source.profileID, name: "main", kind: .schema, schema: "main", engine: .duckdb)
        let doc = try #require(workspace.openERDiagram(node))
        let graph = try #require(doc.erDiagramModel)
        graph.add(link.source.tableID)
        await workspace.buildERDiagram(doc, profileID: link.source.profileID)
        workspace.confirmERDiagramSource(doc, profileID: link.target.profileID)
        graph.add(link.target.tableID)
        await workspace.buildERDiagram(doc, profileID: link.target.profileID)
        let edge = try #require(graph.relationships.first { $0.logicalID == link.id })
        #expect(edge.validationNotice == nil && edge.source.profileID != edge.target.profileID)
        #expect(!workspace.canOpenDuckDBERJoin(doc, edge: edge) && !workspace.canDraftDuckDBLink(link))
        let previous = Set(workspace.documents.map(\.id))
        await workspace.openLogicalRelationshipEndpoint(edge, target: true, from: doc)
        let opened = try #require(workspace.documents.first(where: { !previous.contains($0.id) }),
            Comment(rawValue: graph.notice ?? "No endpoint tab"))
        #expect(opened.profileID == link.target.profileID && opened.tableResult?.rows?.count == 3)
        let local = LogicalRelationship(name: "Same file", source: link.source,
            target: .init(profileID: link.source.profileID, engine: .duckdb, profileFingerprint: link.source.profileFingerprint,
                          schema: "main", name: link.target.name), columns: link.columns)
        try await workspace.logicalRelationships.saveConfirmed(local)
        let draft = try await workspace.draftDuckDBLink(local)
        #expect(draft.runtime == nil && draft.profileID == link.source.profileID)
        #expect(draft.text.contains("JOIN ") && draft.text.contains(" AND ") && !draft.text.contains("ATTACH"))
    }

    private func verifyNavigation(_ workspace: ApplicationWorkspace, link: LogicalRelationship) async throws {
        let node = CatalogNode(profileID: link.source.profileID, name: link.source.name, kind: .object,
            schema: "main", object: link.source.name, objectKind: "table", engine: .duckdb)
        let data = try #require(await workspace.openData(node, inNewTab: true))
        let grid = try #require(data.grid)
        let initialOwner = try #require(data.duckDBTableSession)
        let targetOwner = try #require(workspace.services[link.target.profileID]?.sessionId)
        let direction = try #require(workspace.logicalRelationshipDirections(data, grid: grid).first { $0.relationship.id == link.id })
        let before = Set(workspace.documents.map(\.id))
        try #require(grid.rows.count == 2)
        await workspace.followLogicalRelationship(direction, rowID: grid.rows[1].id, in: data)
        #expect(data.tableNavigationError != nil && Set(workspace.documents.map(\.id)) == before)
        await workspace.followLogicalRelationship(direction, rowID: grid.rows[0].id, in: data)
        let target = try #require(workspace.documents.first(where: { !before.contains($0.id) }),
            Comment(rawValue: data.tableNavigationError ?? "No related tab"))
        let result = try #require(target.tableResult?.rows)
        try #require(result.count == 1 && result[0].count == 3)
        #expect(result[0][2] == "linked profile")
        #expect(target.profileID == link.target.profileID && target.duckDBTableSession != targetOwner)
        #expect(data.duckDBTableSession == initialOwner && data.grid === grid)
        let linkedGrid = try #require(target.grid)
        let reverse = try #require(workspace.logicalRelationshipDirections(target, grid: linkedGrid).first { $0.relationship.id == link.id })
        let old = Set(workspace.documents.map(\.id))
        await workspace.followLogicalRelationship(reverse, rowID: linkedGrid.rows[0].id, in: target)
        let reverseTab = try #require(workspace.documents.first(where: { !old.contains($0.id) }),
            Comment(rawValue: target.tableNavigationError ?? "No reverse tab"))
        #expect(reverseTab.profileID == link.source.profileID && reverseTab.tableResult?.rows?.count == 1)
        #expect(await workspace.disconnectProfile(link.target.profileID))
        let ids = Set(workspace.documents.map(\.id))
        await workspace.followLogicalRelationship(direction, rowID: grid.rows[0].id, in: data)
        #expect(data.tableNavigationError != nil && Set(workspace.documents.map(\.id)) == ids)
        #expect(workspace.services[link.target.profileID]?.sessionId == nil)
    }
}
