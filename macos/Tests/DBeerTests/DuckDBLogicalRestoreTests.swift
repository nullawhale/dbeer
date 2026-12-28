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
            let extendedReview: BackendMessage
        }
        let path = repository.appendingPathComponent("protocol/fixtures/duckdb-logical-restore-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: path))
        #expect(fixture.capability == DuckDBLogicalRestoreProtocol.capability)
        #expect(fixture.workerArgument == DuckDBLogicalRestoreProtocol.workerArgument)
        #expect(fixture.commands.map(\.type) == ["hello", DuckDBLogicalRestoreProtocol.review, DuckDBLogicalRestoreProtocol.apply, "shutdown"])
        try fixture.replies.forEach { try $0.validate() }
        try fixture.extendedReview.validate()
        var extended = try #require(fixture.extendedReview.duckdbLogicalRestoreReview)
        #expect(extended.objects == .init(sequences: 1, enumTypes: 1, views: 1, defaults: 3, generated: 1))
        extended.objects = .init(sequences: 1, enumTypes: 1, views: 1, defaults: 16, generated: 1)
        #expect(!extended.valid)
        extended.objects = .init(sequences: 1, enumTypes: 1, views: 17, defaults: 3, generated: 1)
        #expect(!extended.valid)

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

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_LOGICAL_SCALAR_KEYS"] == "1"))
    func normalWorkspaceRoundTripsLogicalBackupWithAllSixScalarKeyTypes() async throws {
        let environment = ProcessInfo.processInfo.environment
        let source = URL(fileURLWithPath: try #require(environment["DBEER_TEST_DUCKDB_SCALAR_DATA_SOURCE"]))
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let directory = repository.appendingPathComponent("build/duckdb-logical-scalar-keys/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let defaultName = "DBeer.DuckDBLogicalScalarKeys." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: defaultName))
        defer { defaults.removePersistentDomain(forName: defaultName); try? FileManager.default.removeItem(at: directory) }

        let package = directory.appendingPathComponent("scalar backup")
        let restored = directory.appendingPathComponent("scalar restored.duckdb")
        let original = try Data(contentsOf: source)
        let owner = WorkspaceModel(helperFactory: { BackendClient(executableURL: executable) },
            connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore())
        let workspace = makeWorkspace(directory: directory, defaults: defaults, executable: executable)
        do {
            await owner.start(startupConnection: .success(connection(source.path)))
            try #require(owner.canBackUpDuckDB(.logical), Comment(rawValue: owner.errorMessage ?? "Logical backup unavailable"))
            let session = try #require(owner.sessionId)
            let backup = DuckDBBackupModel(source: "Scalar keys", destination: package.path, runtime: owner, kind: .logical) {
                owner.sessionId == session
            }
            await backup.start()
            try #require(backup.status == .saved, Comment(rawValue: String(describing: backup.status)))
            await owner.shutdown()

            let manifestFile = package.appendingPathComponent("manifest.json")
            let manifestBytes = try Data(contentsOf: manifestFile)
            let manifest = try #require(JSONSerialization.jsonObject(with: manifestBytes) as? [String: Any])
            #expect(manifest["formatVersion"] as? Int == 2)
            let tables = try #require(manifest["tables"] as? [[String: Any]])
            let table = try #require(tables.first)
            #expect(tables.count == 1 && table["name"] as? String == "samples" && table["rowCount"] as? Int == 2)
            #expect(table["primaryKey"] == nil)
            #expect(table["primaryKeyColumns"] as? [String] == ["shard", "flag", "token", "price", "code", "stamp"])

            await workspace.start()
            workspace.showDuckDBLogicalRestore(choosePackage: { package }, executableURL: executable)
            let model = try #require(workspace.duckDBLogicalRestore)
            await model.review()
            guard case .reviewed(let review) = model.status else {
                Issue.record("Scalar-key package review failed: \(model.status)")
                await workspace.shutdown()
                return
            }
            #expect(review.tables == [.init(name: "samples", rowCount: 2)])
            await workspace.saveDuckDBLogicalRestore(model, chooseDestination: { restored })
            try #require(model.status == .saved(restored.path), Comment(rawValue: String(describing: model.status)))
            #expect(workspace.library.savedConnections.isEmpty && workspace.library.connectionState != .connected)
            await model.close()
            workspace.dismissDuckDBLogicalRestore()

            try #require(await workspace.library.saveConnection(name: "Restored scalar keys", settings: connection(restored.path)))
            let profile = try #require(workspace.library.savedConnections.first)
            let node = CatalogNode(profileID: profile.id, name: "samples", kind: .object, schema: "main",
                object: "samples", objectKind: "table")
            await workspace.connectProfile(profile.id)
            let document = try #require(await workspace.openData(node))
            let columns = document.tableColumns
            #expect(columns.compactMap { $0["name"] } == ["code", "payload", "shard", "flag", "token", "price", "stamp"])
            #expect(columns.compactMap { $0["nativeType"] } == ["VARCHAR", "VARCHAR", "INTEGER", "BOOLEAN", "BLOB", "DECIMAL(38,20)", "BIGINT"])
            #expect(columns.compactMap { $0["primaryKey"] } == ["5", "0", "1", "2", "3", "4", "6"])
            #expect(columns.compactMap { $0["nullable"] } == ["false", "true", "false", "false", "false", "false", "false"])
            let native = try #require(document.tableResult?.nativeValues, Comment(rawValue: document.localError ?? "Missing restored native rows"))
            let values = native.map { row in row.map { $0.value } }
            #expect(values == [
                ["a\0z", "before", "-2147483648", "true", "AID/", "123456789012345678.12345678901234567890", "-9223372036854775808"],
                ["b", "same", "7", "false", "", "0.00000000000000000000", "0"]
            ])
            #expect(native.first?.map(\.kind) == ["text", "text", "integer", "boolean", "binary", "decimal", "integer"])
            #expect(try Data(contentsOf: source) == original && Data(contentsOf: manifestFile) == manifestBytes)
            #expect(!FileManager.default.fileExists(atPath: restored.path + ".wal"))
        } catch {
            await owner.shutdown()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_LOGICAL_FK"] != nil))
    func logicalBackupKeepsReviewSortedAndRestoresRelationships() async throws {
        let environment = ProcessInfo.processInfo.environment
        let source = try #require(environment["DBEER_TEST_DUCKDB_LOGICAL_FK"])
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let directory = repository.appendingPathComponent("build/duckdb-logical-relationships/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let package = directory.appendingPathComponent("related")
        let destination = directory.appendingPathComponent("restored.duckdb")
        let client = WorkspaceModel(helperFactory: { BackendClient(executableURL: executable) },
            connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore())
        let restored = WorkspaceModel(helperFactory: { BackendClient(executableURL: executable) },
            connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore())
        let model = DuckDBLogicalRestoreModel(package: package, executableURL: executable)
        do {
            await client.start(startupConnection: .success(connection(source)))
            let backup = DuckDBBackupModel(source: "Relationships", destination: package.path, runtime: client, kind: .logical) { true }
            await backup.start()
            try #require(backup.status == .saved, Comment(rawValue: String(describing: backup.status)))
            await client.shutdown()
            let data = try Data(contentsOf: package.appendingPathComponent("manifest.json"))
            let manifest = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
            #expect(manifest["formatVersion"] as? Int == 3)
            await model.review()
            if case .reviewed(let review) = model.status {
                #expect(review.tables == [.init(name: "child", rowCount: 2), .init(name: "events", rowCount: 3),
                                          .init(name: "parent", rowCount: 2)])
            }
            try #require(model.canApply)
            await model.apply(to: destination)
            try #require(model.status == .saved(destination.path), Comment(rawValue: String(describing: model.status)))
            await restored.start(startupConnection: .success(connection(destination.path)))
            let completion = await restored.run(sql: """
                SELECT c.id, p.id FROM child c LEFT JOIN parent p ON c.name = p.label AND c.n = p.num ORDER BY c.id
                """)
            #expect(completion?.reply?.rows == [["7", "9"], ["8", nil]])
            let foreign = await restored.run(catalog: .init(kind: "foreignKeys", schema: "main", object: "child", objectKind: "table"))
            let mapping = try #require(foreign?.reply?.catalogRecords)
            #expect(mapping.map { $0["targetTable"] } == ["parent", "parent"])
            #expect(mapping.map { $0["sourceColumn"] } == ["n", "name"])
            #expect(mapping.map { $0["targetColumn"] } == ["num", "label"])
            let keys = await restored.run(catalog: .init(kind: "keys", schema: "main", object: "parent", objectKind: "table"))
            #expect(keys?.reply?.catalogRecords.contains { $0["kind"] == "unique" } == true)
            let indexes = await restored.run(catalog: .init(kind: "indexes", schema: "main", object: "events", objectKind: "table"))
            let index = try #require(indexes?.reply?.catalogRecords.first)
            #expect(index["name"] == "by_day" && index["comment"] == "Day and amount")
            let events = await restored.run(sql: "SELECT day, amount, label FROM events ORDER BY day NULLS LAST")
            let duplicate: [String?] = ["2024-02-29", "18446744073709551615", ""]
            #expect(events?.reply?.rows == [duplicate, duplicate, [nil, nil, nil]])
        } catch {
            await client.shutdown()
            await model.close()
            await restored.shutdown()
            throw error
        }
        await model.close()
        await restored.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_LOGICAL_EXTENDED"] != nil))
    func logicalBackupRestoresTypedObjectsInANewFile() async throws {
        let environment = ProcessInfo.processInfo.environment
        let source = try #require(environment["DBEER_TEST_DUCKDB_LOGICAL_EXTENDED"])
        let executable = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let directory = repository.appendingPathComponent("build/duckdb-logical-objects/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let package = directory.appendingPathComponent("objects")
        let destination = directory.appendingPathComponent("restored.duckdb")
        let client = WorkspaceModel(helperFactory: { BackendClient(executableURL: executable) },
            connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore())
        let restored = WorkspaceModel(helperFactory: { BackendClient(executableURL: executable) },
            connectionStore: MemoryConnectionLibraryStore(), credentialStore: MemoryConnectionCredentialStore())
        let model = DuckDBLogicalRestoreModel(package: package, executableURL: executable)
        do {
            await client.start(startupConnection: .success(connection(source)))
            let backup = DuckDBBackupModel(source: "Orders", destination: package.path, runtime: client, kind: .logical) { true }
            await backup.start()
            try #require(backup.status == .saved, Comment(rawValue: String(describing: backup.status)))
            await client.shutdown()
            let data = try Data(contentsOf: package.appendingPathComponent("manifest.json"))
            let manifest = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
            #expect(manifest["formatVersion"] as? Int == 4)
            await model.review()
            try #require(model.canApply)
            if case .reviewed(let review) = model.status {
                #expect(review.tables == [.init(name: "facts", rowCount: 2)])
                #expect(review.objects == .init(sequences: 1, enumTypes: 1, views: 1, defaults: 3, generated: 1))
            }
            await model.apply(to: destination)
            try #require(model.status == .saved(destination.path), Comment(rawValue: String(describing: model.status)))
            await restored.start(startupConnection: .success(connection(destination.path)))
            let orders = await restored.run(sql: "SELECT id, CAST(state AS VARCHAR), amount FROM orders ORDER BY id")
            #expect(orders?.reply?.rows == [["5", "ready", "10"], ["7", "ready", "14"]])
        } catch {
            await client.shutdown()
            await model.close()
            await restored.shutdown()
            throw error
        }
        await model.close()
        await restored.shutdown()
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
