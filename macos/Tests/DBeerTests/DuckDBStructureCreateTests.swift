import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBStructureCreateTests {
    @Test func sharedFixtureBindsExactQuotedSQLAndObservation() throws {
        struct Fixture: Decodable {
            var version: Int
            var connection: BackendCommand
            var load: BackendCommand
            var preview: BackendCommand
            var baseline: StructureBaseline
            var plan: StructurePlan
            var outcome: StructureOutcome
            var unknown: StructureOutcome
        }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/duckdb-reviewed-structure-create-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        let draft = try #require(fixture.preview.structure?.draft)
        let observed = try #require(fixture.outcome.observed)
        #expect(fixture.version == 1)
        #expect(fixture.connection.connection?.hasValidNativeFields == true)
        #expect(fixture.load.structure?.target == fixture.baseline.target && fixture.baseline.valid)
        #expect(fixture.plan.valid && DuckDBStructureCreateAdmission.matchesPlan(fixture.plan, draft, fixture.baseline))
        #expect(fixture.outcome.valid && DuckDBStructureCreateAdmission.observes(observed, target: fixture.plan.target, draft: draft))
        #expect(fixture.unknown.valid && fixture.unknown.state == "outcomeUnknown" && fixture.unknown.observed == nil)
        var wrongSQL = fixture.plan
        wrongSQL.sql[0] = wrongSQL.sql[0].replacingOccurrences(of: "PRIMARY KEY", with: "UNIQUE")
        #expect(!DuckDBStructureCreateAdmission.matchesPlan(wrongSQL, draft, fixture.baseline))
    }

    @Test(arguments: ["observed", "unknown", "committed-unobserved", "wrong-observation"])
    func dedicatedOwnerBindsPlanAndRetainsOriginalStatus(scenario: String) async throws {
        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", #"""
        import json,sys
        scenario=sys.argv[1]
        cap='duckdbStructureCreateV1'
        sql='CREATE TABLE "local"."main"."chosen" ("id" BIGINT NOT NULL, "value" BIGINT, PRIMARY KEY ("id"));'
        base=dict(id='baseline',target=dict(schema='main',table='chosen',create=True),engine='duckdb',fingerprint='a'*64,
            columns=[],limitations=['Create a persistent table in main with a BIGINT primary key and one nullable BIGINT value.'],
            keys=[],indexes=[],dependencyProof=False,duckDBCatalog='local')
        for line in sys.stdin:
            c=json.loads(line); kind=c['type']; r=dict(requestId=c['requestId'])
            if kind=='hello':
                r.update(type='hello.ack',protocolVersion=6,capabilities=[cap,'duckdbReviewedWriteV1'])
            elif kind=='connect':
                assert c['connection']['sessionPurpose']=='structure' and c['connection']['duckdb']['reviewedWrites']
                policy=c['connection']['policy']
                r.update(type='connect.result',sessionId='owner',engine='duckdb',transactionStatus='idle',
                    capabilities=['cancel','executionPolicy','operationAssessment','tableStructureEditorV1','duckdbReviewedWriteV1',cap])
            elif kind=='operation.assess':
                approval=c['operations'][0]['structure']
                r.update(type='operation.assessment',sessionId='owner',queryId=c['queryId'],assessment=dict(decision='allow',
                    policy=policy,authorization='grant',operations=[dict(kind='write',statements=[])]))
            elif kind.startswith('structure.'):
                r.update(sessionId='owner',queryId=c['queryId'])
                print(json.dumps(dict(r,type='query.started')),flush=True)
                payload={}
                if kind=='structure.load': payload=dict(baseline=base)
                if kind=='structure.preview':
                    assert c['structure']['baselineId']=='baseline'
                    payload=dict(plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=base['target'],sql=[sql],risks=base['limitations']))
                if kind=='structure.apply':
                    assert c['structure']['apply']==approval and c['authorization']=='grant'
                    outcome=dict(executionId=approval['executionId'],planId='plan',state='applied',steps=[dict(state='applied')])
                    if scenario=='unknown':
                        outcome.update(state='outcomeUnknown',steps=[dict(state='unknown')],refreshError='Observe independently.')
                    elif scenario=='committed-unobserved':
                        outcome['refreshError']='Inspect the current table separately.'
                    else:
                        outcome['observed']=dict(base,id='observed',fingerprint='c'*64,target=dict(schema='main',table='chosen',create=False),
                            columns=[dict(name='id',nativeType='BIGINT',nullable=False,canModify=False),
                                     dict(name='value',nativeType='BIGINT',nullable=scenario!='wrong-observation',canModify=False)],
                            keys=[dict(name='PRIMARY',kind='primary',columns=['id'],supported=False)])
                if kind in ('structure.apply','structure.status'): payload=dict(outcome=outcome)
                r.update(type=kind+'.result',structure=payload,connected=scenario not in ('unknown','committed-unobserved') or kind in ('structure.load','structure.preview'))
                if r['connected']: r['transactionStatus']='idle'
            elif kind=='shutdown': r.update(type='shutdown.ack')
            else: raise RuntimeError('unexpected command')
            print(json.dumps(r),flush=True)
            if kind=='shutdown': break
        """#, scenario])
        try await client.start()
        var connection = settings("/synthetic/local.duckdb", managed: true)
        connection.sessionPurpose = "structure"
        _ = try await client.request(.connect(connection))
        func command(_ operation: String, _ payload: StructureRequest, authorization: String? = nil) -> BackendCommand {
            .init(type: "structure." + operation, requestId: UUID().uuidString, sessionId: "owner",
                queryId: UUID().uuidString, authorization: authorization, structure: payload)
        }
        _ = try await client.request(command("load", .init(target: .init(schema: "main", table: "chosen", create: true))))
        let draft = DuckDBStructureCreateAdmission.draft(primary: "id", value: "value")
        _ = try await client.request(command("preview", .init(baselineId: "baseline", draft: draft)))
        let apply = StructureApply(planId: "plan", digest: String(repeating: "b", count: 64), executionId: "original")
        let unauthorized = command("apply", .init(apply: apply), authorization: "unreviewed")
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(unauthorized) }
        _ = try await client.request(.assess(sessionId: "owner", operations: [.init(type: "structure.apply", structure: apply)]))
        let request = command("apply", .init(apply: apply), authorization: "grant")
        if scenario == "wrong-observation" {
            await #expect(throws: BackendTransportError(.invalidMessage, outcomeUnknown: true)) { try await client.request(request) }
        } else {
            let terminal = try await client.request(request)
            let outcome = try #require(terminal.structure?.outcome)
            #expect(outcome.executionId == "original")
            if scenario == "unknown" {
                #expect(terminal.connected == false && terminal.transactionStatus == nil && outcome.state == "outcomeUnknown" && outcome.observed == nil)
            } else if scenario == "committed-unobserved" {
                #expect(terminal.connected == false && terminal.transactionStatus == nil && outcome.state == "applied" && outcome.observed == nil)
            } else {
                #expect(outcome.state == "applied" && outcome.observed?.columns.map(\.name) == ["id", "value"])
            }
            let statusRequest = command("status", .init())
            let retained = try await client.request(statusRequest)
            #expect(retained.structure?.outcome == outcome)
            let replay = command("apply", .init(apply: apply), authorization: "grant")
            await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(replay) }
        }
        _ = await client.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_STRUCTURE_CREATE"] == "1"))
    func normalWorkspaceReviewsAndCreatesTheExactTwoColumnTable() async throws {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let executable = ProcessInfo.processInfo.environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let directory = root.appendingPathComponent("build/duckdb-structure-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let domain = "DBeer.StructureCreate." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: domain))
        defer { defaults.removePersistentDomain(forName: domain); try? FileManager.default.removeItem(at: directory) }
        let file = directory.appendingPathComponent("local example.duckdb")
        let creator = BackendClient(executableURL: executable)
        do {
            try await creator.start()
            let created = try await creator.request(.duckDBCreate(settings(file.path, managed: false)))
            #expect(created.type == "duckdb.create.result")
        } catch {
            _ = await creator.shutdown()
            throw error
        }
        _ = await creator.shutdown()
        let profile = SavedConnection(name: "Fixture", settings: settings(file.path, managed: true))
        var accepted = false
        var decisions = 0
        let workspace = makeWorkspace(directory, defaults: defaults, executable: executable, profile: profile) { _ in
            decisions += 1
            return accepted
        }
        do {
            await workspace.start()
            await workspace.connectProfile(profile.id)
            let ordinary = try #require(workspace.services[profile.id])
            try #require(ordinary.connectionState == .connected)
            await workspace.loadSchemas(profile.id)
            let main = try #require(workspace.catalogRoots[profile.id]?.first { $0.schema == "main" })
            #expect(workspace.canCreateTableStructure(main) && !workspace.canEditTableStructure(main))
            let diagram = try #require(workspace.openERDiagram(main))
            let graph = try #require(diagram.erDiagramModel)
            let selected = ERTableID(profileID: profile.id, schema: "main", name: "chosen")
            graph.add(selected)
            await workspace.toggleERSchemaObservation(diagram)
            let watch = try #require(graph.schemaObservation)
            try #require(watch.enabled, Comment(rawValue: watch.notice ?? "Observation did not start"))
            let originalNotice = graph.sourceState(profile.id).notice
            await workspace.openTableStructure(main, create: true)
            let editor = try #require(workspace.structureEditor)
            editor.table = "chosen"
            await editor.load()
            _ = try #require(editor.baseline, Comment(rawValue: editor.error ?? "Load failed"))
            editor.draft = DuckDBStructureCreateAdmission.draft(primary: "id", value: "value")
            await editor.preparePreview()
            let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "Preview failed"))
            #expect(plan.sql == [#"CREATE TABLE "local example"."main"."chosen" ("id" BIGINT NOT NULL, "value" BIGINT, PRIMARY KEY ("id"));"#])
            await editor.apply()
            #expect(decisions == 1 && editor.outcome == nil && editor.preview == plan)
            let objects = try await workspace.catalog(.init(kind: "objects", schema: "main", objectKind: "table"), profileID: profile.id)
            #expect(!objects.catalogRecords.contains { $0["name"] == "chosen" })
            await watch.refresh()
            #expect(graph.sourceState(profile.id).notice == originalNotice)
            accepted = true
            await editor.apply()
            let outcome = try #require(editor.outcome, Comment(rawValue: editor.error ?? "Apply unavailable"))
            #expect(decisions == 2 && outcome.state == "applied" && outcome.observed?.target.table == "chosen")
            #expect(outcome.observed?.columns.map(\.nullable) == [false, true])
            #expect(graph.schemaObservation === watch && watch.enabled)
            await watch.refresh()
            #expect(graph.sourceState(profile.id).notice?.contains("A schema change was observed") == true)
            await workspace.toggleERSchemaObservation(diagram)
            #expect(!watch.enabled && graph.schemaObservation == nil)
            await editor.checkExecutionStatus()
            #expect(editor.outcome == outcome && editor.canCheckExecutionStatus)
            await editor.load()
            #expect(editor.outcome == outcome && editor.baseline == nil)
            let verified = try await workspace.catalog(.init(kind: "objects", schema: "main", objectKind: "table"), profileID: profile.id)
            #expect(verified.catalogRecords.contains { $0["name"] == "chosen" })
            await workspace.closeTableStructure()
            try await verifyReviewedERCreate(workspace, diagram: diagram, graph: graph, original: selected)
            #expect(decisions == 3)
        } catch {
            await workspace.closeTableStructure()
            await workspace.shutdown()
            throw error
        }
        await workspace.shutdown()
    }

    private func verifyReviewedERCreate(_ workspace: ApplicationWorkspace, diagram: SQLDocument,
                                        graph: ERDiagramModel, original: ERTableID) async throws {
        let profile = original.profileID
        let action = ERStructureAction.create(profileID: profile, schema: "main")
        #expect(workspace.erStructureUnavailableReason(diagram, action: .create(profileID: profile, schema: "temp")) != nil)
        #expect(workspace.erStructureUnavailableReason(diagram, action: .edit(original)) != nil)
        #expect(workspace.erStructureUnavailableReason(diagram, action: .addForeignKey(original)) != nil)
        let invocation = try workspace.prepareERStructure(diagram, action: action)
        await workspace.openERStructure(diagram, action: action)
        let editor = try #require(workspace.structureEditor)
        #expect(editor.create && editor.duckDBStructureScope == .table)
        editor.table = "diagram table"
        await editor.load()
        _ = try #require(editor.baseline, Comment(rawValue: editor.error ?? "Diagram Create load failed"))
        editor.draft = DuckDBStructureCreateAdmission.draft(primary: "diagram id", value: "measure")
        await editor.preparePreview()
        let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "Diagram Create preview failed"))
        #expect(plan.sql == [#"CREATE TABLE "local example"."main"."diagram table" ("diagram id" BIGINT NOT NULL, "measure" BIGINT, PRIMARY KEY ("diagram id"));"#])

        let pending = ERTableID(profileID: profile, schema: "main", name: "diagram table")
        let unobserved = StructureOutcome(executionId: "unobserved", planId: plan.id, state: "applied",
            steps: [.init(state: "applied")], refreshError: "The native comparison was unavailable.")
        await workspace.refreshERStructureResult(invocation,
            review: .init(outcome: unobserved, plan: plan, draft: editor.draft))
        #expect(!graph.stored.tables.contains(pending) && graph.metadata[pending] == nil)

        await editor.apply()
        let receipt = try #require(editor.outcome, Comment(rawValue: editor.error ?? "Diagram Create apply failed"))
        #expect(receipt.state == "applied" && receipt.observed?.target.table == pending.name)
        let deadline = ContinuousClock.now.advanced(by: .seconds(10))
        while graph.metadata[pending]?.columnState.isAvailable != true, ContinuousClock.now < deadline {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(graph.stored.tables.contains(original) && graph.stored.tables.contains(pending))
        #expect(graph.metadata[pending]?.columns.map(\.name) == ["diagram id", "measure"])
        #expect(workspace.erDiagramContext(graph, profileID: profile) == invocation.context)
        await editor.checkExecutionStatus()
        #expect(editor.outcome == receipt)
        await workspace.closeTableStructure()
    }

    private func settings(_ path: String, managed: Bool) -> ConnectionSettings {
        .init(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable", engine: .duckdb,
            policy: .init(environment: .development, readOnly: !managed), duckdb: .init(path: path, reviewedWrites: managed))
    }

    private func makeWorkspace(_ directory: URL, defaults: UserDefaults, executable: URL, profile: SavedConnection,
                               review: @escaping @MainActor (OperationConfirmation) async -> Bool) -> ApplicationWorkspace {
        let snapshots = ResultSnapshotStore(rootURL: directory.appendingPathComponent("snapshots"))
        let themes = EditorThemeStore(defaults: defaults, directory: directory.appendingPathComponent("themes"))
        return ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(library: .init(connections: [profile], selectedConnectionId: profile.id)),
            credentialStore: MemoryConnectionCredentialStore(), documentStore: MemorySQLDocumentStore(),
            commandShortcuts: AppShortcutStore(defaults: defaults), copySettings: ResultCopySettings(defaults: defaults),
            editorThemes: themes, appearance: AppAppearance(defaults: defaults, editorThemes: themes),
            sqlFolders: SQLFolderLibrary(automaticallyRefresh: false), sqlLibrary: SQLLibrary(),
            tableBrowsePresets: TableBrowsePresetStore(fileURL: directory.appendingPathComponent("presets.json")),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            resultSnapshots: ResultSnapshotsModel(store: snapshots),
            planArtifacts: PlanArtifactsModel(store: PlanArtifactStore(rootURL: directory.appendingPathComponent("evidence"))),
            investigations: InvestigationLibraryModel(store: MemoryInvestigationStore(), snapshotStore: snapshots, autosaveDelay: nil),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard }, executionDecision: review,
            helperFactory: { BackendClient(executableURL: executable) })
    }
}
