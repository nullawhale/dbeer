import Foundation
import Testing
@testable import DBeer

/// Uses explicit injected file selections and private stores, with no windows.
@MainActor
struct DuckDBLogicalRestoreTests {
    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
    }

    @Test func sharedStandaloneFramesTieReviewAndApplyToANewFile() throws {
        struct Fixture: Decodable {
            let capability: String
            let workerArgument: String
            let commands: [BackendCommand]
            let replies: [BackendMessage]
        }
        let path = repository.appendingPathComponent("protocol/fixtures/duckdb-logical-restore-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: path))
        #expect(fixture.capability == DuckDBLogicalRestoreProtocol.capability)
        #expect(fixture.workerArgument == DuckDBLogicalRestoreProtocol.workerArgument)
        #expect(fixture.commands.map(\.type) == ["hello", DuckDBLogicalRestoreProtocol.review, DuckDBLogicalRestoreProtocol.apply, "shutdown"])
        try fixture.replies.forEach { try $0.validate() }

        let commands = fixture.commands
        let replies = fixture.replies
        let reviewed = try #require(replies[1].duckdbLogicalRestoreReview)
        let receipt = try #require(replies[2].duckdbLogicalRestoreReceipt)
        let destination = try #require(commands[2].duckdbLogicalRestore?.destinationPath)
        #expect(receipt.matches(reviewed, destination: destination))
        #expect(replies[3].validStandaloneFileError && replies[3].outcomeUnknown == true)
        var phase = DuckDBLogicalRestorePhase.ready
        #expect(throws: BackendRequestError.invalidCommand) { try phase.admit(commands[2]) }
        try phase.admit(commands[1])
        try phase.receive(replies[1], command: commands[1])
        try phase.admit(commands[2])
        try phase.receive(replies[2], command: commands[2])
        #expect(throws: BackendRequestError.invalidCommand) { try phase.admit(commands[2]) }
    }

    @Test(arguments: ["saved", "missing-marker", "extra-marker", "bad-rows", "wrong-id", "wrong-hash", "wrong-path",
                      "known-refusal", "unknown-reply", "lost-reply"])
    func modelRequiresDedicatedHandshakeAndRetainsExactOriginalPublication(_ scenario: String) async throws {
        let directory = FileManager.default.temporaryDirectory
            .appendingPathComponent("dbeer-restore-frames-" + UUID().uuidString, isDirectory: true)
            .resolvingSymlinksInPath()
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let executable = directory.appendingPathComponent("synthetic-helper")
        let code = "#!/usr/bin/python3\nscenario='\(scenario)'\n" + #"""
        import json, sys
        assert sys.argv[1:]==['--duckdb-logical-restore-worker']
        for line in sys.stdin:
            c=json.loads(line)
            k=c['type']
            r={'requestId':c['requestId']}
            if k=='hello':
                marker=['duckdbLogicalRestoreV1']
                if scenario=='missing-marker': marker=[]
                if scenario=='extra-marker': marker+=['duckdbReadOnlyV1']
                r.update(type='hello.ack',protocolVersion=6,capabilities=marker)
            elif k=='duckdb.logicalRestore.review':
                assert scenario not in ['missing-marker','extra-marker']
                assert set(c)=={'type','requestId','duckdbLogicalRestore'}
                assert set(c['duckdbLogicalRestore'])=={'packagePath'}
                r.update(type=k+'.result',duckdbLogicalRestoreReview=dict(
                    id='a'*64,packageSHA256='b'*64,tables=[dict(name='demo',rowCount=-2 if scenario=='bad-rows' else 2)]))
            elif k=='duckdb.logicalRestore.apply':
                assert set(c)=={'type','requestId','duckdbLogicalRestore'}
                req=c['duckdbLogicalRestore']
                assert set(req)=={'reviewId','destinationPath'} and req['reviewId']=='a'*64
                assert req['destinationPath'].endswith('/restored.duckdb')
                if scenario=='lost-reply': sys.exit(17)
                if scenario in ['known-refusal','unknown-reply']:
                    r.update(type='error',category='file',message='Simulated file response.',
                        connected=False,outcomeUnknown=scenario=='unknown-reply')
                else:
                    r.update(type=k+'.result',duckdbLogicalRestoreReceipt=dict(
                        reviewId=('c' if scenario=='wrong-id' else 'a')*64,
                        packageSHA256=('c' if scenario=='wrong-hash' else 'b')*64,
                        destinationPath='/synthetic/elsewhere.duckdb' if scenario=='wrong-path' else req['destinationPath']))
            elif k=='shutdown':
                r.update(type='shutdown.ack')
            else: raise RuntimeError('unexpected restore worker request')
            print(json.dumps(r),flush=True)
            if k=='shutdown': break
        """#
        try Data(code.utf8).write(to: executable)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: executable.path)

        let model = DuckDBLogicalRestoreModel(package: directory.appendingPathComponent("selected package"), executableURL: executable)
        await model.review()
        if ["missing-marker", "extra-marker", "bad-rows"].contains(scenario) {
            if case .failed = model.status {} else { Issue.record("Invalid worker shape received restore authority.") }
            #expect(!model.canApply)
            return
        }
        try #require(model.canApply, Comment(rawValue: String(describing: model.status)))
        let destination = directory.appendingPathComponent("restored.duckdb")
        await model.apply(to: destination)
        switch scenario {
        case "saved":
            #expect(model.status == .saved(destination.path))
        case "known-refusal":
            #expect(model.status == .failed("Simulated file response."))
        default:
            #expect(model.status == .unknown(destination.path))
        }
        let terminal = model.status
        await model.apply(to: directory.appendingPathComponent("forbidden-second.duckdb"))
        #expect(model.status == terminal && !model.canApply)
        await model.close()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_LOGICAL_RESTORE"] == "1"))
    func normalWorkspaceRestoresTheReviewedPackageWithoutConnectingAProfile() async throws {
        let environment = ProcessInfo.processInfo.environment
        let source = try #require(environment["DBEER_TEST_DUCKDB_LOGICAL_PATH"])
        let executable = environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? repository.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let directory = repository.appendingPathComponent("build/duckdb-logical-restore-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let defaultName = "DBeer.DuckDBLogicalRestore." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultName))
        defer { defaults.removePersistentDomain(forName: defaultName); try? FileManager.default.removeItem(at: directory) }

        let package = directory.appendingPathComponent("selected backup")
        let destination = directory.appendingPathComponent("new database.duckdb")
        let original = try Data(contentsOf: URL(fileURLWithPath: source))
        let owner = WorkspaceModel(helperFactory: { BackendClient(executableURL: executable) },
            connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore())
        let reopened = WorkspaceModel(helperFactory: { BackendClient(executableURL: executable) },
            connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore())
        let workspace = makeWorkspace(directory: directory, defaults: defaults, executable: executable)
        do {
            await owner.start(startupConnection: .success(connection(source)))
            let backup = DuckDBBackupModel(source: "Fixture", destination: package.path, runtime: owner, kind: .logical) { true }
            await backup.start()
            try #require(backup.status == .saved, Comment(rawValue: String(describing: backup.status)))
            await owner.shutdown()
            let manifest = package.appendingPathComponent("manifest.json")
            let manifestBytes = try Data(contentsOf: manifest)

            await workspace.start()
            workspace.showDuckDBLogicalRestore(choosePackage: { nil }, executableURL: executable)
            #expect(workspace.duckDBLogicalRestore == nil)
            workspace.showDuckDBLogicalRestore(choosePackage: { package }, executableURL: executable)
            let model = try #require(workspace.duckDBLogicalRestore)
            await model.review()
            if case .reviewed(let review) = model.status {
                #expect(review.tables == [.init(name: "demo", rowCount: 2), .init(name: "empty", rowCount: 0)])
            } else { Issue.record("Dedicated native review rejected the actual DBeer fixture.") }
            try #require(model.canApply)

            await workspace.saveDuckDBLogicalRestore(model, chooseDestination: { nil })
            #expect(model.canApply && !FileManager.default.fileExists(atPath: destination.path))
            await workspace.saveDuckDBLogicalRestore(model, chooseDestination: { destination })
            try #require(model.status == .saved(destination.path), Comment(rawValue: String(describing: model.status)))
            #expect(workspace.library.savedConnections.isEmpty && workspace.library.connectionState != .connected)
            #expect(try Data(contentsOf: manifest) == manifestBytes && Data(contentsOf: URL(fileURLWithPath: source)) == original)
            #expect(!FileManager.default.fileExists(atPath: destination.path + ".wal"))

            await reopened.start(startupConnection: .success(connection(destination.path)))
            try #require(reopened.connectionState == .connected)
            let completion = await reopened.run(sql: "SELECT id, payload, data, label FROM demo ORDER BY id")
            #expect(completion?.reply?.rows == [["1", "9007199254740993.1200", nil, "first"], ["2", "-9007199254740993.0001", "AP8=", "second"]])

            await model.close()
            workspace.dismissDuckDBLogicalRestore()
            #expect(workspace.duckDBLogicalRestore == nil)
        } catch {
            await owner.shutdown()
            await reopened.shutdown()
            await workspace.shutdown()
            throw error
        }
        await reopened.shutdown()
        await workspace.shutdown()
    }

    private func connection(_ path: String) -> ConnectionSettings {
        .init(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: path))
    }

    private func makeWorkspace(directory: URL, defaults: UserDefaults, executable: URL) -> ApplicationWorkspace {
        let snapshots = ResultSnapshotStore(rootURL: directory.appendingPathComponent("snapshots"))
        let themes = EditorThemeStore(defaults: defaults, directory: directory.appendingPathComponent("themes"))
        return ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(), commandShortcuts: AppShortcutStore(defaults: defaults),
            copySettings: ResultCopySettings(defaults: defaults), editorThemes: themes, appearance: AppAppearance(defaults: defaults, editorThemes: themes),
            sqlFolders: SQLFolderLibrary(automaticallyRefresh: false), sqlLibrary: SQLLibrary(),
            tableBrowsePresets: TableBrowsePresetStore(fileURL: directory.appendingPathComponent("presets.json")),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            resultSnapshots: ResultSnapshotsModel(store: snapshots),
            planArtifacts: PlanArtifactsModel(store: PlanArtifactStore(rootURL: directory.appendingPathComponent("evidence"))),
            investigations: InvestigationLibraryModel(store: MemoryInvestigationStore(), snapshotStore: snapshots, autosaveDelay: nil),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard },
            helperFactory: { BackendClient(executableURL: executable) })
    }
}
