import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBCreateConstraintTests {
    private struct Fixture: Decodable {
        let table: String
        let drafts: [StructureDraft]
        let migration: StructureMigrationDraft
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private func fixture() throws -> Fixture {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-create-constraints-v1.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    }

    @Test func optionalKeysAndIndependentRequirementsAreExplicit() throws {
        let input = try fixture()
        try #require(input.drafts.count == 3)
        let target = StructureTarget(schema: "main", table: input.table, create: true)
        for draft in input.drafts {
            #expect(DuckDBStructureCreateAdmission.validDraft(draft, supportsTypedCreate: true))
            #expect(!DuckDBStructureCreateAdmission.validDraft(draft))
            var legacy = draft
            legacy.authoringVersion = nil
            #expect(!DuckDBStructureCreateAdmission.validDraft(legacy, supportsTypedCreate: true))
            let sql = try #require(DuckDBStructureCreateAdmission.statement(draft, target: target, catalog: "chosen", supportsTypedCreate: true))
            #expect(sql.contains(#""local""code" VARCHAR NOT NULL"#))
            #expect(sql.contains("PRIMARY KEY") == (draft.keys?.first?.kind == "primary"))
        }
        let draft = input.drafts[2]
        var invalid = draft
        invalid.columns[0].nullable = true
        #expect(!DuckDBStructureCreateAdmission.validConstraints(invalid))
        invalid = draft
        invalid.keys?[3].columns = draft.keys?[1].columns
        #expect(!DuckDBStructureCreateAdmission.validConstraints(invalid))
        invalid = draft
        invalid.keys?[1].name = "UNIQUE 2"
        #expect(!DuckDBStructureCreateAdmission.validConstraints(invalid))
        invalid = draft
        invalid.keys?[2].reference?.table = input.table.uppercased()
        #expect(DuckDBStructureCreateAdmission.statement(invalid, target: target, catalog: "chosen", supportsTypedCreate: true) == nil)
    }

    @Test func parentMustBeAnExplicitTypedPrerequisite() throws {
        let migration = try fixture().migration
        func valid(_ value: StructureMigrationDraft) -> Bool {
            DuckDBAtomicCreateMigrationAdmission.admitsDraft(value, supportsTypedCreate: true, supportsGroup: true, supportsAfter: true)
        }
        #expect(valid(migration))
        var invalid = migration
        invalid.objects[0].after = []
        #expect(!valid(invalid))
        invalid = migration
        invalid.objects[0].draft.keys?[2].referenceColumns = ["ID"]
        #expect(!valid(invalid))
        invalid = migration
        invalid.objects[1].draft.columns[0].type = .init(kind: "integer")
        #expect(!valid(invalid))
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_MULTIPLE_KEYS"] != nil))
    func createsKeylessAndConstrainedTablesOnTheReviewedFile() async throws {
        let input = try fixture()
        let environment = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_MULTIPLE_KEYS"]))
        let directory = repository.appendingPathComponent("build/duckdb-create-constraints/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("typed requirements.duckdb")
        try FileManager.default.copyItem(at: seed, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "Reviewed definitions", settings: settings)
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(
            library: .init(connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), automaticallyWatchFiles: false,
            closeDecision: { _ in .discard }, executionDecision: { _ in true },
            helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            let schema = CatalogNode(profileID: profile.id, name: "main", kind: .schema, schema: "main")
            for (index, draft) in input.drafts.enumerated() {
                await workspace.openTableStructure(schema, create: true)
                let current = workspace.structureEditor
                let editor = try #require(current)
                editor.table = input.table + String(index)
                await editor.load()
                let baseline = try #require(editor.baseline, Comment(rawValue: editor.error ?? "Missing baseline"))
                for (i, column) in draft.columns.enumerated() {
                    if i >= editor.draft.columns.count { editor.addDuckDBCreateColumn() }
                    editor.setDuckDBCreateColumnName(column.name, at: i)
                    editor.setDuckDBCreateColumnType(column.type, at: i)
                    editor.setDuckDBCreatePrimaryKey(i == 0 && index == 2, at: i)
                    editor.setDuckDBCreateNullable(column.nullable, at: i)
                }
                for key in draft.keys ?? [] where key.kind != "primary" {
                    editor.addDuckDBCreateKey(key.kind)
                    editor.editDuckDBCreateKey(key.name) { $0 = key }
                }
                try #require(editor.draft == draft)
                try #require(editor.canPreview)
                await editor.preparePreview()
                let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "Missing CREATE preview"))
                #expect(plan.risks == [DuckDBStructureCreateAdmission.constraintsRisk])
                var unsafe = plan
                unsafe.sql[0] = unsafe.sql[0].replacingOccurrences(of: "VARCHAR NOT NULL", with: "VARCHAR")
                #expect(!DuckDBStructureCreateAdmission.matchesPlan(unsafe, editor.draft, baseline))
                await editor.apply()
                let receipt = try #require(editor.outcome, Comment(rawValue: editor.error ?? "Missing CREATE receipt"))
                #expect(receipt.state == "applied")
                let after = try #require(receipt.observed)
                #expect(after.columns.map(\.nullable) == draft.columns.map(\.nullable))
                #expect(after.keys == DuckDBStructureCreateAdmission.observedKeys(draft))
                await editor.checkExecutionStatus()
                #expect(editor.outcome == receipt)
                await workspace.closeTableStructure()
            }
            // The seeded file already has a parent. Use a fresh name so the
            // child must be resolved from the ordered group itself.
            workspace.openMigration(schema)
            let current = workspace.migrationComposer
            let composer = try #require(current)
            for var object in input.migration.objects {
                if object.target.table == "parent" { object.target.table = "new_parent" }
                else { object.draft.keys?[2].reference?.table = "new_parent" }
                await composer.editObject(nil, target: object.target)
                let selected = composer.objectEditor
                let editor = try #require(selected)
                editor.draft = object.draft
                composer.stageObject()
            }
            try #require(composer.draft.objects.count == 2)
            #expect(!composer.canPreview)
            composer.setPrerequisite(objectID: composer.draft.objects[0].id, prerequisiteID: composer.draft.objects[1].id, selected: true)
            try #require(composer.canPreview)
            await composer.preparePreview()
            let preview = try #require(composer.preview, Comment(rawValue: composer.error ?? "Missing ordered preview"))
            #expect(preview.steps.map(\.target.table) == ["new_parent", "child"])
            await composer.apply()
            let report = try #require(composer.report, Comment(rawValue: composer.error ?? "Missing ordered receipt"))
            #expect(report.outcome.state == "applied")
            await workspace.closeMigration()
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }
}
