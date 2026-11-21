import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBAtomicCreateMigrationTests {
    private struct Fixture: Decodable {
        let capability: String
        let connection: BackendCommand
        let load: BackendCommand
        let preview: BackendCommand
        let plan: StructureMigrationPlan
        let outcome: StructureMigrationOutcome
        let rolledBack: StructureMigrationOutcome
        let unknown: StructureMigrationOutcome
    }

    @Test func sharedPlanHasOneAtomicGroupAndOnlyWholeGroupObservations() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-atomic-create-migration-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let plan = fixture.plan
        #expect(fixture.capability == DuckDBAtomicCreateMigrationAdmission.capability)
        #expect(fixture.connection.connection?.hasValidNativeFields == true && fixture.connection.connection?.sessionPurpose == DuckDBAtomicCreateMigrationAdmission.purpose)
        #expect(DuckDBAtomicCreateMigrationAdmission.admitsPlan(plan) && plan.valid)
        #expect(fixture.preview.structure?.migration?.draft == plan.draft && fixture.load.structure?.target == plan.draft.objects[0].target)
        #expect(MigrationTransportAdmission.matches(fixture.outcome, plan: plan))
        #expect(MigrationTransportAdmission.matches(fixture.rolledBack, plan: plan))
        #expect(MigrationTransportAdmission.matches(fixture.unknown, plan: plan))

        var renamed = plan
        renamed.steps.swapAt(0, 1)
        #expect(!renamed.valid)
        var mixedSQL = plan
        mixedSQL.steps[0].sql[0] += " "
        #expect(!mixedSQL.valid)
        var oneObservation = fixture.outcome
        oneObservation.steps[1].observed = nil
        #expect(!oneObservation.valid)
        var badOutcome = fixture.unknown
        badOutcome.steps[0].state = "notStarted"
        badOutcome.steps[0].statements = [.init(state: "notStarted")]
        #expect(!badOutcome.valid)
        badOutcome = fixture.unknown
        badOutcome.steps[1].state = "notStarted"
        badOutcome.steps[1].statements = [.init(state: "notStarted")]
        #expect(MigrationTransportAdmission.matches(badOutcome, plan: plan))
        var impossibleFailure = fixture.rolledBack
        impossibleFailure.steps[0].state = "notStarted"
        impossibleFailure.steps[0].statements = [.init(state: "notStarted")]
        #expect(!impossibleFailure.valid)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_ATOMIC_MIGRATION"] == "1"))
    func composerCreatesTwoTablesAfterOneGroupReview() async throws {
        let environment = ProcessInfo.processInfo.environment
        let original = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_WRITE_PATH"]))
        let originalBytes = try Data(contentsOf: original)
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let directory = repository.appendingPathComponent("build/duckdb-atomic-migration-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("atomic group.duckdb")
        try FileManager.default.copyItem(at: original, to: file)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: file.path, reviewedWrites: true))
        let profile = SavedConnection(name: "DuckDB migration fixture", settings: settings)
        var decisions: [OperationConfirmation] = []
        var approved = false
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(library: .init(
            connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard },
            executionDecision: { decisions.append($0); return approved }, helperFactory: { BackendClient(executableURL: executable) })
        await workspace.start()
        do {
            await workspace.connectProfile(profile.id)
            let service = try #require(workspace.services[profile.id]?.sessionId)
            let schema = CatalogNode(profileID: profile.id, name: "main", kind: .schema, schema: "main")
            try #require(workspace.canComposeMigration(schema))
            workspace.openMigration(schema)
            let composer = try #require(workspace.migrationComposer)
            #expect(composer.usesDuckDBAtomicCreate && composer.objectLimit == 2)
            for name in ["group_first", "group_second"] {
                await composer.editObject(nil, target: .init(schema: "main", table: name, create: true))
                let editor = try #require(composer.objectEditor, Comment(rawValue: composer.error ?? "No create editor"))
                #expect(editor.isDuckDBCreate && editor.baseline?.target.create == true)
                editor.draft = DuckDBStructureCreateAdmission.draft(primary: "id", value: "payload")
                composer.stageObject()
            }
            try #require(composer.canPreview)
            await composer.preparePreview()
            let preview = try #require(composer.preview, Comment(rawValue: composer.error ?? "No migration preview"))
            #expect(preview.duckDBAtomicCreate == true && preview.steps.map(\.target.table) == ["group_first", "group_second"])
            await composer.apply()
            #expect(decisions.count == 1 && composer.report == nil && composer.preview == preview)
            #expect(decisions.last?.generatedPreview?.contains("group_first") == true && decisions.last?.generatedPreview?.contains("group_second") == true)
            let request = CatalogRequest(kind: "objects", schema: "main", objectKind: "table")
            let untouched = try await workspace.catalog(request, profileID: profile.id)
            #expect(Set(untouched.catalogRecords.compactMap { $0["name"] }) == ["managed_rows"])

            approved = true
            await composer.apply()
            let report = try #require(composer.report, Comment(rawValue: composer.error ?? "No migration receipt"))
            #expect(decisions.count == 2 && report.outcome.state == "applied" && report.outcome.duckDBAtomicCreate == true)
            #expect(report.outcome.steps.map { $0.observed?.first?.target.table } == ["group_first", "group_second"])
            await composer.checkStatus()
            #expect(composer.report?.outcome == report.outcome && composer.error == nil && !composer.canReconcile)
            let current = try await workspace.catalog(request, profileID: profile.id)
            #expect(Set(current.catalogRecords.compactMap { $0["name"] }) == ["managed_rows", "group_first", "group_second"])
            let read = workspace.newDocument(profileID: profile.id, text: "SELECT id, value FROM main.managed_rows ORDER BY id")
            await workspace.run(read, sql: read.text)
            #expect(read.runtime?.result?.rows == [["1", "7"], ["2", nil]] && workspace.services[profile.id]?.sessionId == service)
            await workspace.closeMigration()
        } catch {
            await workspace.closeMigration()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
        #expect(try Data(contentsOf: original) == originalBytes)
    }

    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }
}
