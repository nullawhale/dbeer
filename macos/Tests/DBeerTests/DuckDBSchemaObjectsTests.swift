import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBSchemaObjectsTests {
    private var root: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func profile(_ path: String) -> SavedConnection {
        SavedConnection(name: "Read-only DuckDB", settings: .init(host: "", port: 0, database: "", user: "", password: "",
            sslMode: "disable", engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: path)))
    }

    @Test func negotiatedScopeUsesMainAndVerifiedMetadata() throws {
        struct Fixture: Decodable {
            let capability: String
            let bundleVersion: Int
            let commands: [BackendCommand]
            let editedBundleCapability: String
            let editedComparison: BackendCommand
            let index: DuckDBSchemaObject
            let indexSQL: String
            let commentedTable: DuckDBSchemaObject
            let commentedSQL: String
        }
        let url = root.appendingPathComponent("protocol/fixtures/duckdb-schema-objects-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        #expect(fixture.capability == DuckDBSchemaComparisonAdmission.objectsCapability)
        #expect(fixture.bundleVersion == SchemaBundleManifest.duckDBObjectsVersion)
        #expect(!SchemaBundleManifest.supportsFormatVersion(fixture.bundleVersion, engine: "postgresql"))
        #expect(fixture.editedBundleCapability == DuckDBSchemaComparisonAdmission.editedBundleCapability)
        var edited = try #require(fixture.editedComparison.schemaComparison)
        #expect(edited.valid(for: "schema.start") && edited.source?.bundle?.allowSQLChanges == true)
        var historical = SchemaComparisonRequest(source: edited.target, target: edited.source, mappings: edited.mappings, duckDBObjects: true)
        #expect(historical.valid(for: "schema.start"))
        historical.source = edited.source
        #expect(historical.valid(for: "schema.start"))
        historical.target?.bundle?.duckDBObjects = nil
        historical.target?.bundle?.allowSQLChanges = false
        #expect(!historical.valid(for: "schema.start"))
        edited.source?.bundle?.duckDBObjects = nil
        #expect(!edited.valid(for: "schema.start"))
        var columns = [StructureObservedColumn(name: "label", nativeType: "VARCHAR", nullable: true),
                       StructureObservedColumn(name: "qty", nativeType: "INTEGER", nullable: true)]
        #expect(fixture.index.indexSQL(columns: columns) == fixture.indexSQL)
        var commented = fixture.commentedTable
        #expect(commented.sql == fixture.commentedSQL)
        commented.table?.columnComments = [nil, nil]
        #expect(commented.sql == nil)
        commented.table?.columnComments = ["too few"]
        #expect(commented.sql == nil)
        commented.table?.columnComments = [nil, "invalid\0value"]
        #expect(commented.sql == nil)
        columns[0].nativeType = "BLOB"
        #expect(fixture.index.indexSQL(columns: columns) == nil)
        for command in fixture.commands {
            var request = try #require(command.schemaComparison)
            #expect(request.duckDBObjects == true && request.valid(for: command.type))
            request.duckDBObjects = false
            #expect(!request.valid(for: command.type))
            request.duckDBObjects = true
            request.schemas = ["other"]
            #expect(!request.valid(for: command.type))
        }
    }

    @Test func sequenceDefaultsAndForeignKeysRequireBothParentsForSQLReview() throws {
        struct Fixture: Decodable { let plan: SynchronizationSQLPlan }
        let url = root.appendingPathComponent("protocol/fixtures/duckdb-schema-create-plan-v1.json")
        var plan = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url)).plan
        let sequence = DuckDBSchemaObject(name: "ticket_id", sequence: .init(start: 2, increment: 1, minimum: 1,
                                                                         maximum: 100, cycle: false))
        let seqSQL = try #require(sequence.sql)
        let child = try #require(plan.steps[1].duckDBCreate)
        let table = DuckDBSchemaObject(name: child.target.table, table: .init(draft: child.draft, columns: [
            .init(name: "row", sequence: "main.ticket_id"), .init(name: "local\"code", labels: ["open", "done"])
        ]))
        plan.steps[1].duckDBObject = table
        plan.steps[1].duckDBCreate = nil
        plan.steps[1].sql = try #require(table.sql)
        plan.steps[1].dependsOn = ["make-sequence", "make-parent"]
        plan.steps.insert(.init(id: "make-sequence", title: "Create sequence", sql: seqSQL, destructive: false, manual: false,
                                reason: "Review only", dependsOn: [], selected: true, duckDBObject: sequence), at: 0)
        try #require(plan.valid)
        let review = SynchronizationPlanDraft(plan: plan, source: profile("/fixtures/source.duckdb"),
            target: profile("/fixtures/target.duckdb"), open: { _, _ in false })
        #expect(review.sql?.contains("FOREIGN KEY") == true && review.sql?.contains("DEFAULT nextval('main.ticket_id')") == true)
        #expect(review.duckDBMigration == nil)
        for missing in ["make-parent", "make-sequence"] {
            var forged = plan
            forged.steps[2].dependsOn.removeAll { $0 == missing }
            #expect(!forged.valid)
            review.selected.remove(missing)
            #expect(review.selectionError != nil && review.sql == nil && review.duckDBMigration == nil)
            review.selected.insert(missing)
        }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_LOGICAL_EXTENDED"] != nil &&
                      ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_SCHEMA_PLAN_TARGET"] != nil))
    func verifiedBundlePreservesObjectsAndOnlyOffersTypedSQL() async throws {
        let environment = ProcessInfo.processInfo.environment
        let helper = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let path = try #require(environment["DBEER_TEST_DUCKDB_LOGICAL_EXTENDED"])
        let target = try #require(environment["DBEER_TEST_DUCKDB_SCHEMA_PLAN_TARGET"])
        let source = profile(path), destination = profile(target)
        let before = try [path, target].map { try Data(contentsOf: URL(fileURLWithPath: $0)) }
        let directory = root.appendingPathComponent("build/duckdb-schema-objects/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let bundle = directory.appendingPathComponent("schema")
        let model = SchemaBundleModel(profile: source, resolve: { profile, _ in profile.settings(password: "") },
            factory: { owner in SchemaBundleHelperBackend(owner: owner, client: BackendClient(executableURL: helper)) })
        let comparison = SchemaComparisonModel(profiles: [source, destination], resolve: { $0.settings(password: "") },
            ownedFactory: { owner in SchemaComparisonHelperBackend(owner: owner, client: BackendClient(executableURL: helper)) })
        do {
            await model.start()
            let deadline = ContinuousClock.now.advanced(by: .seconds(10))
            while model.isWorking, ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(20)) }
            let summary = try #require(model.summary, Comment(rawValue: model.error ?? "No bundle summary"))
            #expect(summary.formatVersion == 3 && summary.included == 5 && summary.incomplete == 0)
            await model.export(to: bundle)
            try #require(model.exported, Comment(rawValue: model.error ?? "No schema files"))
            let bytes = try Data(contentsOf: bundle.appendingPathComponent("manifest.json"))
            let manifest = try SchemaBundleManifest.parse(bytes, summary: summary)
            #expect(manifest.complete && !manifest.excludedObjectKinds.contains("views"))
            let view = try #require(manifest.objects.first { $0.ref.kind == "view" })
            let table = try #require(manifest.objects.first { $0.ref.kind == "table" })
            let sequence = try #require(manifest.objects.first { $0.ref.kind == "sequence" })
            #expect(view.dependencies.contains(.init(ref: table.ref, state: "included")))
            #expect(table.dependencies.contains(.init(ref: sequence.ref, state: "included")))
            for selected in [source, destination] {
                await comparison.inspectBundle(at: bundle, target: false)
                try #require(comparison.sourceBundle?.source.duckDBObjects == true,
                             Comment(rawValue: comparison.sourceImportError ?? "No extended bundle source"))
                comparison.targetID = selected.id
                comparison.mappings.schemas = [.init(source: "main", target: "main")]
                try #require(comparison.canStart)
                await comparison.start()
                let compareDeadline = ContinuousClock.now.advanced(by: .seconds(10))
                while comparison.isWorking, ContinuousClock.now < compareDeadline { try await Task.sleep(for: .milliseconds(20)) }
                let result = try #require(comparison.summary, Comment(rawValue: comparison.error ?? "No comparison"))
                try #require(result.complete && result.issueCount == 0 && !result.scope.excludedObjectKinds.contains("views"))
                if selected.id == source.id {
                    #expect(result.fullEquality && result.equalObjects == 4 && !comparison.canGeneratePlan)
                } else {
                    try #require(result.sourceOnlyObjects == 4 && comparison.canGeneratePlan)
                    await comparison.generatePlan()
                    let draft = try #require(comparison.planDraft, Comment(rawValue: comparison.error ?? "No plan"))
                    let sql = try #require(draft.sql)
                    #expect(draft.duckDBMigration == nil && draft.plan.steps.compactMap(\.duckDBObject).count == 4)
                    #expect(sql.contains("CREATE TYPE") && sql.contains("CREATE SEQUENCE") && sql.contains("CREATE VIEW"))
                    #expect(sql.contains("DEFAULT nextval('invoice_id')") && sql.contains("GENERATED ALWAYS AS"))
                    let index = try #require(draft.plan.steps.firstIndex { $0.duckDBObject?.table != nil })
                    let sequenceID = try #require(draft.plan.steps[index].dependsOn.first)
                    draft.selected.remove(sequenceID)
                    #expect(draft.sql == nil && draft.selectionError != nil)
                    var forged = draft.plan
                    forged.steps[index].dependsOn = []
                    #expect(!forged.valid)
                    forged = draft.plan
                    forged.steps[index].sql += " DROP TABLE occupied;"
                    #expect(!forged.valid)
                    forged = draft.plan
                    forged.steps[index].duckDBObject?.table?.columns[0].sequence = "bad')"
                    #expect(!forged.valid)
                }
                await comparison.reset()
            }
            let tableFile = bundle.appendingPathComponent(table.file.path)
            let unchanged = directory.appendingPathComponent("unchanged")
            try FileManager.default.copyItem(at: bundle, to: unchanged)
            let original = try String(contentsOf: tableFile, encoding: .utf8)
            let edited = original.replacingOccurrences(of: "DEFAULT 2", with: "DEFAULT 3")
                .replacingOccurrences(of: "  PRIMARY KEY", with: "  \"label\" VARCHAR,\n  PRIMARY KEY")
                + "COMMENT ON COLUMN \"main\".\"facts\".\"label\" IS '';\n"
                + "CREATE INDEX \"lookup\" ON \"main\".\"facts\" ((system.main.lower(\"label\")), \"qty\");\n"
                + "COMMENT ON INDEX \"main\".\"lookup\" IS 'quoted ''; DROP TABLE occupied; --';\n"
            try Data(edited.utf8).write(to: tableFile)
            await comparison.inspectBundle(at: bundle, target: false, allowSQLChanges: true)
            let imported = try #require(comparison.sourceBundle, Comment(rawValue: comparison.sourceImportError ?? "No edited bundle"))
            #expect(imported.complete && imported.modifiedSQL == 1)
            comparison.targetID = destination.id
            comparison.mappings.schemas = [.init(source: "main", target: "main")]
            try #require(comparison.canStart)
            await comparison.start()
            let editedDeadline = ContinuousClock.now.advanced(by: .seconds(10))
            while comparison.isWorking, ContinuousClock.now < editedDeadline { try await Task.sleep(for: .milliseconds(20)) }
            try #require(comparison.summary?.source.origin?.kind == "editedBundle" && comparison.canGeneratePlan,
                         Comment(rawValue: comparison.error ?? "Missing edited source"))
            await comparison.generatePlan()
            let draft = try #require(comparison.planDraft, Comment(rawValue: comparison.error ?? "No indexed plan"))
            let indexStep = try #require(draft.plan.steps.first { $0.duckDBObject?.index != nil })
            let parent = try #require(draft.plan.steps.first { $0.duckDBObject?.table != nil })
            #expect(indexStep.dependsOn == [parent.id] && draft.sql?.contains("DEFAULT 3") == true)
            #expect(indexStep.sql.contains("system.main.lower") && draft.duckDBMigration == nil)
            #expect(parent.sql.contains("COMMENT ON COLUMN main.\"facts\".\"label\" IS '';"))
            #expect(indexStep.sql.hasSuffix("COMMENT ON INDEX main.\"lookup\" IS 'quoted ''; DROP TABLE occupied; --';"))
            var forged = draft.plan
            if let i = forged.steps.firstIndex(where: { $0.id == indexStep.id }) {
                forged.steps[i].duckDBObject?.comment = nil
                #expect(!forged.valid)
                forged = draft.plan
                forged.steps[i].dependsOn = []
                #expect(!forged.valid)
            }
            await comparison.reset()
            for offlineSource in [false, true] {
                if offlineSource {
                    await comparison.inspectBundle(at: unchanged, target: false)
                } else {
                    comparison.sourceMode = .connection
                    comparison.sourceID = source.id
                }
                await comparison.inspectBundle(at: bundle, target: true, allowSQLChanges: true)
                try #require(comparison.targetBundle?.modifiedSQL == 1, Comment(rawValue: comparison.targetImportError ?? "No edited comments"))
                comparison.mappings.schemas = [.init(source: "main", target: "main")]
                try #require(comparison.canStart)
                await comparison.start()
                let targetDeadline = ContinuousClock.now.advanced(by: .seconds(10))
                while comparison.isWorking, ContinuousClock.now < targetDeadline { try await Task.sleep(for: .milliseconds(20)) }
                let report = try #require(comparison.summary, Comment(rawValue: comparison.error ?? "Missing historical target"))
                #expect(report.complete && report.differenceCount > 0 && !report.fullEquality)
                #expect(report.target.origin?.kind == "editedBundle" && (report.source.origin != nil) == offlineSource)
                #expect(!comparison.canGeneratePlan && !report.admitsDuckDBPlan)
                await comparison.reset()
            }
            try Data((edited + "DROP TABLE occupied;\n").utf8).write(to: tableFile)
            await comparison.inspectBundle(at: bundle, target: false, allowSQLChanges: true)
            #expect(comparison.sourceBundle == nil && comparison.sourceImportError != nil)
            try Data(original.utf8).write(to: tableFile)
            try Data("DROP TABLE occupied;".utf8).write(to: bundle.appendingPathComponent(view.file.path))
            await comparison.inspectBundle(at: bundle, target: false)
            #expect(comparison.sourceBundle == nil && comparison.sourceImportError != nil)
            let after = try [path, target].map { try Data(contentsOf: URL(fileURLWithPath: $0)) }
            #expect(after == before)
        } catch {
            await model.close()
            await comparison.close()
            throw error
        }
        await model.close()
        await comparison.close()
    }
}
