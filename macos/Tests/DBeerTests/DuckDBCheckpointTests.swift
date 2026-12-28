import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBCheckpointTests {
    private var root: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    private struct Fixture: Decodable {
        let version: Int
        let capability: String
        let preview: BackendCommand
        let review: BackendMessage
        let assess: BackendCommand
        let grant: BackendMessage
        let apply: BackendCommand
        let receipt: BackendMessage
    }

    @Test func sharedCheckpointContractBindsTheGrantAndRejectsAnUncertainReplay() throws {
        let path = root.appendingPathComponent("protocol/fixtures/duckdb-checkpoint-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: path))
        #expect(fixture.version == 1 && fixture.capability == DuckDBCheckpoint.capability)
        try fixture.review.validate()
        try fixture.grant.validate()
        try fixture.receipt.validate()
        var ledger = DuckDBCheckpointLedger()
        #expect(throws: BackendRequestError.invalidCommand) { try ledger.submit(fixture.apply) }
        var injected = fixture.preview
        injected.sql = "CHECKPOINT"
        #expect(throws: BackendRequestError.invalidCommand) { try ledger.submit(injected) }
        try ledger.submit(fixture.preview)
        try ledger.receive(fixture.review, for: fixture.preview, started: true)
        try ledger.submit(fixture.assess)
        try ledger.receive(fixture.grant, for: fixture.assess, started: false)
        var stale = fixture.apply
        stale.duckdbCheckpointReview = String(repeating: "3", count: 64)
        #expect(throws: BackendRequestError.invalidCommand) { try ledger.submit(stale) }
        stale = fixture.apply
        stale.sessionId = "other"
        #expect(throws: BackendRequestError.invalidCommand) { try ledger.submit(stale) }
        stale = fixture.apply
        stale.authorization = nil
        #expect(throws: BackendRequestError.invalidCommand) { try ledger.submit(stale) }
        var lost = ledger
        try ledger.submit(fixture.apply)
        try ledger.receive(fixture.receipt, for: fixture.apply, started: true)
        #expect(throws: BackendRequestError.invalidCommand) { try ledger.submit(fixture.apply) }
        try lost.submit(fixture.apply)
        var mismatched = fixture.receipt
        mismatched.duckdbCheckpoint?.walBytes = 321
        do {
            try lost.receive(mismatched, for: fixture.apply, started: true)
            Issue.record("Mismatched checkpoint receipt accepted")
        } catch let error as BackendTransportError {
            #expect(error.outcomeUnknown)
        }
        #expect(throws: BackendRequestError.invalidCommand) { try lost.submit(fixture.apply) }
        mismatched = fixture.receipt
        mismatched.duckdbCheckpoint?.afterWALBytes = 1
        #expect(throws: BackendTransportError.self) { try mismatched.validate() }
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_WRITE_PATH"] != nil))
    func signedWorkspaceOnlyCheckpointsTheApprovedFileWithCommittedWAL() async throws {
        let env = ProcessInfo.processInfo.environment
        let executable = URL(fileURLWithPath: try #require(env["DBEER_TEST_HELPER"]))
        let seed = URL(fileURLWithPath: try #require(env["DBEER_TEST_DUCKDB_WRITE_PATH"]))
        let directory = root.appendingPathComponent("build/duckdb-checkpoint/" + UUID().uuidString)
        let suite = "DBeer.DuckDBCheckpoint." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { defaults.removePersistentDomain(forName: suite); try? FileManager.default.removeItem(at: directory) }
        let source = directory.appendingPathComponent("managed.duckdb")
        let wal = URL(fileURLWithPath: source.path + ".wal")
        try FileManager.default.copyItem(at: seed, to: source)
        let profile = SavedConnection(name: "Checkpoint fixture", settings: .init(host: "", port: 0, database: "", user: "", password: "",
            sslMode: "disable", engine: .duckdb, policy: .init(environment: .development), duckdb: .init(path: source.path, reviewedWrites: true)))
        let store = MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id))
        let snapshots = ResultSnapshotStore(rootURL: directory.appendingPathComponent("snapshots"))
        let themes = EditorThemeStore(defaults: defaults, directory: directory.appendingPathComponent("themes"))
        var approvals = [OperationConfirmation]()
        var approved = false
        let workspace = ApplicationWorkspace(connectionStore: store, credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), commandShortcuts: AppShortcutStore(defaults: defaults),
            copySettings: ResultCopySettings(defaults: defaults), editorThemes: themes,
            appearance: AppAppearance(defaults: defaults, editorThemes: themes), sqlFolders: SQLFolderLibrary(automaticallyRefresh: false),
            tableBrowsePresets: TableBrowsePresetStore(fileURL: directory.appendingPathComponent("presets.json")),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            resultSnapshots: ResultSnapshotsModel(store: snapshots),
            planArtifacts: PlanArtifactsModel(store: PlanArtifactStore(rootURL: directory.appendingPathComponent("plans"))),
            investigations: InvestigationLibraryModel(store: MemoryInvestigationStore(), snapshotStore: snapshots, autosaveDelay: nil),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: { decision in
                guard decision.operations.first?.type == DuckDBCheckpoint.apply else { return true }
                approvals.append(decision)
                return approved
            }, helperFactory: { BackendClient(executableURL: executable) })
        do {
            await workspace.start()
            await workspace.connectProfile(profile.id)
            let owner = try #require(workspace.services[profile.id])
            let originalSession = try #require(owner.sessionId)
            try #require(workspace.canCheckpointDuckDB(profile))
            #expect(await workspace.reviewDuckDBCheckpoint(profile) == nil)
            #expect(approvals.isEmpty)
            let node = CatalogNode(profileID: profile.id, name: "managed_rows", kind: .object,
                schema: "main", object: "managed_rows", objectKind: "table")
            let document = try #require(await workspace.openData(node))
            let grid = try #require(document.grid)
            grid.set(.init(kind: "text", value: "11"), row: 0, column: 1)
            await workspace.previewGrid(document)
            try #require(await workspace.applyGrid(document))
            await workspace.closeDocument(document)
            let before = try Data(contentsOf: source)
            let log = try Data(contentsOf: wal)
            try #require(!log.isEmpty)
            let storage = CatalogNode(profileID: profile.id, name: "managed_rows", kind: .object,
                schema: "main", object: "managed_rows", objectKind: "table", engine: .duckdb,
                duckDBStorageOwnerID: originalSession)
            try #require(workspace.canInspectDuckDBStorage(storage))
            await workspace.inspectDuckDBStorage(storage)
            let snapshot = try #require(workspace.inspection?.structure, Comment(rawValue: workspace.inspection?.error ?? "No storage report"))
            #expect(DuckDBStorageInfoAdmission.summary(snapshot) != nil)
            workspace.inspection = nil
            #expect(try Data(contentsOf: source) == before)
            #expect(try Data(contentsOf: wal) == log)
            #expect(await workspace.reviewDuckDBCheckpoint(profile) == nil)
            try #require(approvals.count == 1, Comment(rawValue: workspace.notifications.entries.first?.message ?? "No confirmation"))
            #expect(approvals[0].assessment.decision == "confirm")
            #expect(approvals[0].generatedPreview?.contains("CHECKPOINT;") == true)
            #expect(try Data(contentsOf: source) == before)
            #expect(try Data(contentsOf: wal) == log)
            approved = true
            let receipt = await workspace.reviewDuckDBCheckpoint(profile)
            try #require(receipt != nil, Comment(rawValue: workspace.notifications.entries.first?.message ?? "No checkpoint receipt"))
            #expect(receipt?.walBytes == Int64(log.count) && receipt?.afterWALBytes == 0)
            #expect(approvals.count == 2 && owner.sessionId == originalSession)
            #expect(!FileManager.default.fileExists(atPath: wal.path))
            await workspace.inspectDuckDBStorage(storage)
            let updated = try #require(workspace.inspection?.structure, Comment(rawValue: workspace.inspection?.error ?? "Missing storage"))
            #expect(DuckDBStorageInfoAdmission.summary(updated) != nil)
            #expect(updated.sessionId == originalSession && updated.queryId != snapshot.queryId)
            workspace.inspection = nil
            #expect(await workspace.reviewDuckDBCheckpoint(profile) == nil)
            #expect(approvals.count == 2)
            let query = await owner.run(sql: "SELECT value FROM managed_rows WHERE id=1")
            #expect(query?.reply?.rows == [["11"]])
        } catch {
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }
}
