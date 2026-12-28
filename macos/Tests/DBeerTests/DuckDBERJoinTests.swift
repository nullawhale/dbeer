import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBERJoinTests {
    private let schema = "JOIN FIXTURE"
    private let child = "Child \"Keys"
    private let parent = "Parent \"Keys"

    private func profile(_ path: String, name: String) -> SavedConnection {
        SavedConnection(name: name, settings: .init(host: "", port: 0, database: "", user: "", password: "",
            sslMode: "disable", engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: path)))
    }

    @Test func typeProofRequiresEveryExactCurrentPair() throws {
        let key = TableForeignKey(name: "key", target: .init(schema: schema, name: parent, kind: "table"),
            columns: [.init(source: "Link \"B", target: "Key B", position: 1), .init(source: "Link A", target: "Key \"A", position: 2)])
        func column(_ name: String, _ type: String) -> ERColumn {
            .init(name: name, nativeType: type, nullable: false, primaryKeyPosition: nil)
        }
        let source = [column("Link A", "BIGINT"), column("Link \"B", "INTEGER")]
        let target = [column("Key \"A", "BIGINT"), column("Key B", "INTEGER")]
        #expect(DuckDBERJoin.exactTypes(key, source: source, target: target) == ["INTEGER", "BIGINT"])
        #expect(DuckDBERJoin.exactTypes(key, source: source, target: target + [target[0]]) == nil)
        #expect(DuckDBERJoin.exactTypes(key, source: source, target: [column("Key \"A", "INTEGER"), target[1]]) == nil)
        let textTypes = DuckDBERJoin.exactTypes(key, source: [column("Link A", "VARCHAR"), source[1]],
                                               target: [column("Key \"A", "VARCHAR"), target[1]])
        #expect(textTypes == ["INTEGER", "VARCHAR"])
        let sql = try DuckDBERJoin.sql(key, types: try #require(textTypes), sourceName: "src", targetName: "dst", sourceFirst: true)
        #expect(sql.contains(#""source_row"."Link A" COLLATE "binary" = "target_row"."Key ""A" COLLATE "binary""#))
        #expect(throws: Error.self) {
            try DuckDBERJoin.sql(key, types: ["VARCHAR"], sourceName: "src", targetName: "dst", sourceFirst: true)
        }
        #expect(DuckDBERJoin.exactTypes(key, source: [column("Link A", "TIMESTAMP_NS"), source[1]],
                                       target: [column("Key \"A", "TIMESTAMP"), target[1]]) == nil)
        for type in ["FLOAT", "JSON", "TIMESTAMP WITH TIME ZONE", "INTEGER[]", "DECIMAL(039,1)"] {
            #expect(!DuckDBERJoin.supports(type))
        }
        #expect(DuckDBERJoin.exactTypes(key, source: source, target: [target[0], column("KEY B", "INTEGER")]) == nil)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_ER_JOIN_PATH"] != nil ||
        ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_ER_JOIN"] == "1"))
    func nativeDiagramOpensDeclaredAndConfirmedDraftsOnTheExactFile() async throws {
        let environment = ProcessInfo.processInfo.environment
        let fixture = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_ER_JOIN_PATH"]))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("dbeer-er-join-" + UUID().uuidString)
        let alternate = directory.appendingPathComponent("alternate", isDirectory: true)
        try FileManager.default.createDirectory(at: alternate, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let firstFile = directory.appendingPathComponent(fixture.lastPathComponent)
        let secondFile = alternate.appendingPathComponent(fixture.lastPathComponent)
        try FileManager.default.copyItem(at: fixture, to: firstFile)
        try FileManager.default.copyItem(at: fixture, to: secondFile)
        let first = profile(firstFile.path, name: "First")
        let second = profile(secondFile.path, name: "Second")
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let executable = environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let links = LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json"))
        let workspace = ApplicationWorkspace(
            connectionStore: MemoryConnectionLibraryStore(library: .init(connections: [first, second], selectedConnectionId: first.id)),
            credentialStore: MemoryConnectionCredentialStore(), documentStore: MemorySQLDocumentStore(), logicalRelationships: links,
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: { _ in true },
            helperFactory: { BackendClient(executableURL: executable) })
        do {
            await workspace.start()
            await workspace.connectProfile(first.id)
            let node = CatalogNode(profileID: first.id, name: schema, kind: .schema, schema: schema, engine: .duckdb)
            let diagram = try #require(workspace.openERDiagram(node))
            let graph = try #require(diagram.erDiagramModel)
            let source = ERTableID(profileID: first.id, schema: schema, name: child)
            let target = ERTableID(profileID: first.id, schema: schema, name: parent)
            graph.add(source); graph.add(target)
            await workspace.buildERDiagram(diagram, profileID: first.id)
            let owner = try #require(workspace.services[first.id]?.sessionId)
            let declared = try #require(graph.relationships.first { $0.kind == .declared && $0.source == source })
            #expect(declared.key.columns.map(\.source) == ["Link \"B", "Link A"])

            graph.select(source)
            #expect(workspace.canOpenDuckDBERJoin(diagram, edge: declared))
            let outwardDraft = await workspace.openDuckDBERJoin(diagram, edge: declared)
            let outward = try #require(outwardDraft)
            #expect(outward.runtime == nil && outward.isSQLDocument && outward.profileID == first.id)
            #expect(workspace.services[first.id]?.sessionId == owner && workspace.services[second.id] == nil)
            #expect(outward.text == """
                SELECT *
                FROM "JOIN FIXTURE"."JOIN FIXTURE"."Child ""Keys" AS "source_row"
                JOIN "JOIN FIXTURE"."JOIN FIXTURE"."Parent ""Keys" AS "target_row"
                  ON "source_row"."Link ""B" = "target_row"."Key B"
                   AND "source_row"."Link A" = "target_row"."Key ""A"
                LIMIT 200;
                """)
            let link = LogicalRelationship(name: "Confirmed local composite",
                source: .init(profile: first, reference: .init(schema: schema, name: child, kind: "table")),
                target: .init(profile: first, reference: .init(schema: schema, name: parent, kind: "table")),
                columns: [.init(source: "Link A", target: "Key \"A", sourceType: "BIGINT", targetType: "BIGINT"),
                          .init(source: "Link \"B", target: "Key B", sourceType: "INTEGER", targetType: "INTEGER")])
            try await links.saveConfirmed(link)
            let logical = try #require(graph.relationships.first { $0.logicalID == link.id })
            graph.select(target)
            let inwardDraft = await workspace.openDuckDBERJoin(diagram, edge: logical)
            let inward = try #require(inwardDraft)
            #expect(inward.runtime == nil && inward.profileID == first.id)
            #expect(inward.text == """
                SELECT *
                FROM "JOIN FIXTURE"."JOIN FIXTURE"."Parent ""Keys" AS "target_row"
                JOIN "JOIN FIXTURE"."JOIN FIXTURE"."Child ""Keys" AS "source_row"
                  ON "source_row"."Link A" = "target_row"."Key ""A"
                   AND "source_row"."Link ""B" = "target_row"."Key B"
                LIMIT 200;
                """)
            let forged = ERRelationship(source: source, key: declared.key, targetProfileID: second.id)
            #expect(!workspace.canOpenDuckDBERJoin(diagram, edge: forged))
            #expect(await workspace.openDuckDBERJoin(diagram, edge: forged) == nil)
            #expect(workspace.services[second.id] == nil)

            for (draft, noteIndex) in [(outward, 2), (inward, 4)] {
                await workspace.run(draft, sql: draft.text)
                let rows = try #require(draft.runtime?.result?.rows, Comment(rawValue: draft.localError ?? "Missing explicit JOIN result"))
                try #require(rows.count == 2 && rows.allSatisfy { $0.count == 5 })
                #expect(rows.compactMap { $0[noteIndex] }.sorted() == ["other", "right"])
            }
            #expect(workspace.services[first.id]?.sessionId == owner)
            #expect(await workspace.disconnectProfile(first.id))
            #expect(try Data(contentsOf: firstFile) == Data(contentsOf: fixture))
            let count = workspace.documents.count
            #expect(!workspace.canOpenDuckDBERJoin(diagram, edge: declared))
            #expect(await workspace.openDuckDBERJoin(diagram, edge: declared) == nil)
            #expect(workspace.documents.count == count && workspace.services[first.id]?.connectionState != .connected)
            await workspace.shutdown()
        } catch {
            await workspace.shutdown()
            throw error
        }
    }
}
