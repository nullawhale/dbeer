import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBSchemaBundleTests {
    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_SCHEMA_BUNDLE"] == "1"))
    func normalModelExportsVerifiedDuckDBSchemaFiles() async throws {
        let environment = ProcessInfo.processInfo.environment
        let scalarFixture = environment["DBEER_TEST_DUCKDB_SCHEMA_SCALARS"]
        let path = try #require(scalarFixture ?? environment["DBEER_TEST_DUCKDB_SCHEMA_SOURCE"])
        try await verifyRoundTrip(path: path) { _, definitions in
            if scalarFixture != nil {
                #expect(definitions.values.contains { $0.contains("\"COLLATE\" VARCHAR NOT NULL") && $0.contains("\"payload,x\" BLOB") })
            }
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_SCHEMA_FK_SOURCE"] != nil))
    func normalModelExportsAndComparesOrderedForeignKeys() async throws {
        let path = try #require(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_SCHEMA_FK_SOURCE"])
        try await verifyRoundTrip(path: path) { manifest, definitions in
            let child = try #require(manifest.objects.first { $0.ref.kind == "table" && $0.ref.name == "Child" })
            let parent = try #require(manifest.objects.first { $0.ref.kind == "table" && $0.ref.name == "Parent\"Target" })
            let selfReference = try #require(manifest.objects.first { $0.ref.kind == "table" && $0.ref.name == "SelfRef" })
            #expect(manifest.complete && child.state == "included" && parent.state == "included" && selfReference.state == "included")
            #expect(child.dependencies.contains(.init(ref: parent.ref, state: "included")))
            #expect(definitions[child.file.id]?.contains(#"FOREIGN KEY ("FromSecond", "From,First") REFERENCES "main"."Parent""Target" ("Second", "First")"#) == true)
            #expect(definitions[selfReference.file.id]?.contains(#"FOREIGN KEY ("ParentID") REFERENCES "main"."SelfRef" ("ID")"#) == true)
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_SCHEMA_ART_SOURCE"] != nil))
    func normalModelExportsAndComparesOrderedARTIndexes() async throws {
        let path = try #require(ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_SCHEMA_ART_SOURCE"])
        try await verifyRoundTrip(path: path) { manifest, definitions in
            let table = try #require(manifest.objects.first { $0.ref.kind == "table" && $0.ref.name == "Table\"Name" })
            let definition = try #require(definitions[table.file.id])
            #expect(manifest.complete && table.state == "included")
            #expect(definition.contains(#"CREATE UNIQUE INDEX "By""Value" ON "main"."Table""Name" ("Second,order", "First");"#))
            #expect(definition.contains(#"COMMENT ON INDEX "main"."By""Value" IS 'ordered ''entries''';"#))
            #expect(definition.contains(#"CREATE INDEX "by_binary" ON "main"."Table""Name" ("Pay""load");"#))
            #expect(definition.contains(#"CREATE INDEX "by_quote" ON "main"."Table""Name" ("x'y");"#))
        }
    }

    private func verifyRoundTrip(path: String, verifyDefinitions: (SchemaBundleManifest, [String: String]) throws -> Void) async throws {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let source = URL(fileURLWithPath: path)
        let original = try Data(contentsOf: source)
        let directory = root.appendingPathComponent("build/duckdb-swift-schema-bundle/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let helper = root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let profile = SavedConnection(name: "DuckDB schema Git fixture", settings: .init(host: "", port: 0, database: "", user: "",
            password: "", sslMode: "disable", engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: path)))
        let model = SchemaBundleModel(profile: profile, resolve: { profile, _ in profile.settings(password: "") },
            factory: { owner in SchemaBundleHelperBackend(owner: owner, client: BackendClient(executableURL: helper)) })
        let comparison = SchemaComparisonModel(profiles: [profile], resolve: { $0.settings(password: "") },
            ownedFactory: { owner in SchemaComparisonHelperBackend(owner: owner, client: BackendClient(executableURL: helper)) })
        let destination = directory.appendingPathComponent("git schema")
        do {
            try #require(model.canStart && model.schemas == ["main"])
            await model.start()
            let deadline = ContinuousClock.now.advanced(by: .seconds(5))
            while model.isWorking, ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(20)) }
            let summary = try #require(model.summary, Comment(rawValue: model.error ?? "The DuckDB schema export did not complete."))
            #expect(summary.engine == "duckdb" && summary.schemas == ["main"] && summary.included > 1)
            await model.export(to: destination)
            try #require(model.exported, Comment(rawValue: model.error ?? "The schema files could not be verified."))
            let manifestBytes = try Data(contentsOf: destination.appendingPathComponent("manifest.json"))
            let manifest = try SchemaBundleManifest.parse(manifestBytes, summary: summary)
            let tables = manifest.objects.filter { $0.ref.kind == "table" && $0.state == "included" }
            try #require(!tables.isEmpty)
            let definitions = try Dictionary(uniqueKeysWithValues: tables.map { table in
                (table.file.id, try String(contentsOf: destination.appendingPathComponent(table.file.path), encoding: .utf8))
            })
            #expect(definitions.values.allSatisfy { $0.hasPrefix("CREATE TABLE \"main\".") })
            try verifyDefinitions(manifest, definitions)
            await comparison.inspectBundle(at: destination, target: false)
            try #require(comparison.sourceBundle?.source.databaseEngine == .duckdb,
                         Comment(rawValue: comparison.sourceImportError ?? "The exported DuckDB bundle could not be inspected."))
            comparison.targetID = profile.id
            comparison.mappings.schemas = [.init(source: "main", target: "main")]
            try #require(comparison.canStart)
            await comparison.start()
            let compareDeadline = ContinuousClock.now.advanced(by: .seconds(5))
            while comparison.isWorking, ContinuousClock.now < compareDeadline { try await Task.sleep(for: .milliseconds(20)) }
            let compared = try #require(comparison.summary, Comment(rawValue: comparison.error ?? "DuckDB bundle comparison did not complete."))
            #expect(compared.source.origin?.kind == "bundle" && compared.fullEquality && compared.differenceCount == 0)
            #expect(!comparison.canGeneratePlan)
            #expect(try Data(contentsOf: source) == original)
        } catch {
            await model.close()
            await comparison.close()
            throw error
        }
        await model.close()
        await comparison.close()
    }
}
