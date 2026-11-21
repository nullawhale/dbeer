import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBERWorkspaceTests {
    private func profile(_ path: String, id: UUID = UUID(), name: String = "ER fixture") -> SavedConnection {
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: path))
        return SavedConnection(id: id, name: name, settings: settings)
    }

    @Test func persistedDiagramBindsExactSelectedFileAndCatalogScope() throws {
        let selected = profile("/fixture/\u{e9}.duckdb")
        let changed = profile("/fixture/e\u{301}.duckdb", id: selected.id)
        let binding = ERDiagramSource(selected)
        let stored = StoredERDiagram(profileID: selected.id, engine: .duckdb, database: "", sources: [binding])
        let payload = try JSONEncoder().encode(stored)
        let restored = try JSONDecoder().decode(StoredERDiagram.self, from: payload)
        #expect(stored.isValid && restored.sources.first?.matches(selected) == true)
        #expect(restored.sources.first?.matches(changed) == false)
        #expect(restored.sources.first?.revision != ERDiagramSource(changed).revision)
        #expect(!String(decoding: payload, as: UTF8.self).contains(".duckdb"))

        let capabilities: Set<String> = [DuckDBCatalogAdmission.catalogCapability]
        let search = CatalogRequest(kind: "search", schema: "ER odd", search: "child")
        #expect(DuckDBCatalogAdmission.admits(search, capabilities: capabilities))
        #expect(!DuckDBCatalogAdmission.admits(search, capabilities: []))
        #expect(!DuckDBCatalogAdmission.admits(.init(kind: "search", schema: "bad\0scope", search: "child"), capabilities: capabilities))
        #expect(!DuckDBCatalogAdmission.admits(.init(kind: "search", schema: "ER odd", objectKind: "table", search: "child"), capabilities: capabilities))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_ER_PATH"] != nil ||
        ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_ER"] == "1"))
    func pickTablesAndBuildCompositeAndSelfEdgesAcrossTwoNativeFiles() async throws {
        let environment = ProcessInfo.processInfo.environment
        let first = profile(try #require(environment["DBEER_TEST_DUCKDB_ER_PATH"]), name: "First file")
        let second = profile(try #require(environment["DBEER_TEST_DUCKDB_ER_ALT_PATH"]), name: "Second file")
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let executable = environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let directory = root.appendingPathComponent("build/duckdb-er-workspace/run-" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let connections = MemoryConnectionLibraryStore(library: .init(connections: [first, second], selectedConnectionId: first.id))
        let documents = MemorySQLDocumentStore()
        func makeWorkspace() -> ApplicationWorkspace {
            ApplicationWorkspace(connectionStore: connections, credentialStore: MemoryConnectionCredentialStore(), documentStore: documents,
                logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
                automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: { _ in true },
                helperFactory: { BackendClient(executableURL: executable) })
        }
        let workspace = makeWorkspace()
        var restored: ApplicationWorkspace?
        do {
            await workspace.start()
            let schema = "ER odd"
            let node = CatalogNode(profileID: first.id, name: schema, kind: .schema, schema: schema, engine: .duckdb)
            #expect(workspace.openERDiagram(node) == nil)
            await workspace.connectProfile(first.id)
            try #require(workspace.canOpenERDiagram(node))
            let diagram = try #require(workspace.openERDiagram(node))
            let graph = try #require(diagram.erDiagramModel)
            await workspace.searchERDiagram(diagram, schema: schema, search: "")
            try #require(graph.candidates.map(\.name) == ["Child Record", "Parent Record", "Thread Node"])
            let child = graph.candidates[0], parent = graph.candidates[1], selfTable = graph.candidates[2]
            await workspace.searchERDiagram(diagram, schema: schema, search: "child")
            #expect(graph.candidates == [child] && graph.candidateNotice == nil)
            for table in [child, parent, selfTable] { graph.add(table) }
            await workspace.buildERDiagram(diagram, profileID: first.id)
            try #require(graph.metadata.count == 3 && graph.metadata.values.allSatisfy { $0.columnState.isAvailable && $0.relationshipState.isAvailable })
            #expect(graph.metadata[parent]?.columns.map(\.primaryKeyPosition) == [2, 1])
            let composite = try #require(graph.relationships.first { $0.source == child })
            #expect(composite.kind == .declared && composite.target == parent)
            #expect(composite.key.columns.map(\.source) == ["Ref B", "Ref A"] && composite.key.columns.map(\.target) == ["B", "A"])
            let selfEdge = try #require(graph.relationships.first { $0.source == selfTable })
            #expect(selfEdge.kind == .declared && selfEdge.target == selfTable && selfEdge.key.columns.first?.target == "ID")
            #expect(workspace.erStructureUnavailableReason(diagram, action: .addForeignKey(child)) != nil)
            #expect(!workspace.supportsRelationshipDiscovery(profileID: first.id))

            workspace.confirmERDiagramSource(diagram, profileID: second.id)
            await workspace.connectProfile(second.id)
            await workspace.searchERDiagram(diagram, schema: schema, search: "parent")
            let secondParent = try #require(graph.candidates.first)
            #expect(secondParent.profileID == second.id && secondParent.name == parent.name)
            graph.add(secondParent)
            await workspace.buildERDiagram(diagram, profileID: second.id)
            #expect(graph.metadata[secondParent]?.columns.map(\.name) == ["Second File Only"])
            #expect(graph.metadata[parent]?.columns.map(\.name) == ["A", "B"])
            #expect(graph.relationships.count == 2 && graph.relationships.allSatisfy { $0.target.profileID == first.id })
            #expect(graph.sourceState(first.id).context?.sessionID != graph.sourceState(second.id).context?.sessionID)

            let diagramFile = directory.appendingPathComponent("two-files.svg")
            await workspace.exportERDiagram(diagram, scope: .diagram, format: .svg, options: .init(), to: diagramFile)
            #expect(workspace.erDiagramExports[diagram.id]?.model.phase == .completed)
            let svg = try String(contentsOf: diagramFile, encoding: .utf8)
            let encoded = try #require(svg.components(separatedBy: "data-format=\"base64-json-v1\">").last?
                .components(separatedBy: "</metadata>").first)
            let metadata = try #require(Data(base64Encoded: encoded))
            let exported = try #require(JSONSerialization.jsonObject(with: metadata) as? [String: Any])
            let tables = try #require(exported["tables"] as? [[String: Any]])
            let edges = try #require(exported["relationships"] as? [[String: Any]])
            #expect(tables.count == 4 && edges.count == 2)
            let exportedEdge = try #require(edges.first { $0["sourceName"] as? String == "Child Record" })
            let columns = try #require(exportedEdge["columns"] as? [[String: String]])
            #expect(exportedEdge["kind"] as? String == "declared" && exportedEdge["targetName"] as? String == "Parent Record")
            #expect(columns == [["source": "Ref B", "target": "B"], ["source": "Ref A", "target": "A"]])

            await workspace.flushDocuments()
            await workspace.shutdown()
            let reopenedWorkspace = makeWorkspace()
            restored = reopenedWorkspace
            await reopenedWorkspace.start()
            let reopened = try #require(reopenedWorkspace.documents.first { $0.id == diagram.id }?.erDiagramModel)
            #expect(reopened.stored.tables.count == 4 && reopened.stored.sources.count == 2)
            #expect(reopened.metadata.isEmpty && reopenedWorkspace.services.isEmpty)
            await reopenedWorkspace.shutdown()
        } catch {
            await restored?.shutdown()
            await workspace.shutdown()
            throw error
        }
    }
}
