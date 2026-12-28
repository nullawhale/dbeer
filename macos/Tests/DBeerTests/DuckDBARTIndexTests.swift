import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBARTIndexTests {
    private struct Fixture: Decodable {
        let capability: String
        let connection: BackendCommand
        let load: BackendCommand
        let preview: BackendCommand
        let baseline: StructureBaseline
        let plan: StructurePlan
        let outcome: StructureOutcome
        let unknown: StructureOutcome
    }

    @Test func sharedFixtureBindsTheSameTableAndOnlyOneARTIndex() throws {
        let fixture = try fixtures()
        let scope = DuckDBStructureScope.artIndex
        let draft = try #require(fixture.preview.structure?.draft)
        let observed = try #require(fixture.outcome.observed)
        #expect(fixture.capability == scope.capability)
        var settings = try #require(fixture.connection.connection)
        #expect(settings.hasValidNativeFields)
        settings.duckdbSchemaWatchSource = "original-peer"
        #expect(!settings.hasValidNativeFields && DuckDBStructureScope(rawValue: DuckDBSchemaWatchAdmission.purpose) == nil)
        #expect(fixture.load.structure?.target == fixture.baseline.target)
        #expect(scope.admitsLoad(fixture.baseline) && !DuckDBStructureScope.table.admitsLoad(fixture.baseline))
        #expect(scope.matchesPlan(fixture.plan, draft, fixture.baseline))
        #expect(scope.observes(observed, target: fixture.plan.target, draft: draft, original: fixture.baseline))
        #expect(fixture.unknown.valid && fixture.unknown.observed == nil)
        var displaced = observed
        displaced.duckDBARTIndexTableIdentity = String(repeating: "f", count: 64)
        #expect(displaced.valid && !scope.observes(displaced, target: fixture.plan.target, draft: draft, original: fixture.baseline))
        var changed = fixture.plan
        changed.sql[0] = changed.sql[0].replacingOccurrences(of: "USING ART", with: "USING BTREE")
        #expect(!scope.matchesPlan(changed, draft, fixture.baseline))
        var unsupported = draft
        unsupported.indexes?[0].unique = true
        #expect(!scope.validDraft(unsupported, for: fixture.baseline))
    }

    @Test func olderHelperCannotAcquireAnIndexOwner() async throws {
        let script = #"""
        import json,sys
        for line in sys.stdin:
            command=json.loads(line)
            assert command['type'] in ('hello','shutdown')
            if command['type']=='hello':
                result=dict(type='hello.ack',protocolVersion=int(sys.argv[1]),capabilities=['duckdbReviewedWriteV1','duckdbStructureCreateV1'])
            else:
                result=dict(type='shutdown.ack')
            print(json.dumps(dict(result,requestId=command['requestId'])),flush=True)
            if command['type']=='shutdown': break
        """#
        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", script, String(BackendProtocol.version)])
        let fixture = try fixtures()
        try await client.start()
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(fixture.connection) }
        _ = await client.shutdown()
    }

    @Test func uniqueRequiresDistinctSourceExactWarningAndMatchingObservation() throws {
        let fixture = try fixtures()
        let scope = DuckDBStructureScope.artIndex
        let regular = try #require(fixture.preview.structure?.draft)
        var draft = regular
        draft.indexes?[0].unique = true
        var baseline = fixture.baseline
        baseline.limitations = [DuckDBARTIndexAdmission.uniqueAvailable]
        #expect(scope.admitsLoad(baseline) && scope.validDraft(draft, for: baseline))
        #expect(scope.matchesPlan(fixture.plan, regular, baseline))
        #expect(!scope.validDraft(draft, for: fixture.baseline))
        var unknown = baseline
        unknown.limitations.append("unknown")
        #expect(!scope.admitsLoad(unknown) && !scope.validDraft(draft, for: unknown))
        unknown.limitations = ["unknown"]
        #expect(!scope.admitsLoad(unknown) && !scope.validDraft(regular, for: unknown))

        var plan = fixture.plan
        plan.sql[0] = plan.sql[0].replacingOccurrences(of: "CREATE INDEX", with: "CREATE UNIQUE INDEX")
        #expect(!scope.matchesPlan(plan, draft, baseline))
        plan.risks = [DuckDBARTIndexAdmission.uniqueRisk]
        #expect(scope.matchesPlan(plan, draft, baseline))
        #expect(!scope.matchesPlan(plan, regular, baseline) && !scope.matchesPlan(plan, draft, fixture.baseline))
        var observed = try #require(fixture.outcome.observed)
        observed.limitations = baseline.limitations
        #expect(!scope.observes(observed, target: plan.target, draft: draft, original: baseline))
        observed.indexes?[0].unique = true
        #expect(scope.observes(observed, target: plan.target, draft: draft, original: baseline))
        #expect(!scope.observes(observed, target: plan.target, draft: regular, original: baseline))
        #expect(!scope.observes(observed, target: plan.target, draft: draft, original: fixture.baseline))
        observed.limitations = fixture.baseline.limitations
        #expect(!observed.valid)
    }

    @Test func uniqueRemovalRequiresMatchingDestructiveWarningAndReceipt() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-art-index-drop-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let scope = DuckDBStructureScope.artIndexDrop
        let draft = try #require(fixture.preview.structure?.draft)
        var original = fixture.baseline
        original.indexes?[0].unique = true
        #expect(!scope.admitsLoad(original))
        original.limitations = [DuckDBARTIndexAdmission.uniqueDropLimitation]
        #expect(scope.admitsLoad(original) && !scope.matchesPlan(fixture.plan, draft, original))
        var plan = fixture.plan
        plan.risks = original.limitations
        #expect(scope.matchesPlan(plan, draft, original))
        plan.destructive = false
        #expect(!scope.matchesPlan(plan, draft, original))
        var observed = try #require(fixture.outcome.observed)
        #expect(!scope.observes(observed, target: plan.target, draft: draft, original: original))
        observed.limitations = original.limitations
        #expect(scope.observes(observed, target: plan.target, draft: draft, original: original))
        observed.duckDBCatalog = "different"
        #expect(!scope.observes(observed, target: plan.target, draft: draft, original: original))
    }

    @Test func removalFixtureBindsTheOriginalIndexAndTable() throws {
        let url = repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-art-index-drop-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let scope = DuckDBStructureScope.artIndexDrop
        let draft = try #require(fixture.preview.structure?.draft)
        let original = fixture.baseline
        let observed = try #require(fixture.outcome.observed)
        #expect(fixture.capability == scope.capability)
        #expect(fixture.connection.connection?.sessionPurpose == scope.rawValue)
        #expect(scope.admitsLoad(original) && !DuckDBStructureScope.artIndex.admitsLoad(original))
        #expect(scope.matchesPlan(fixture.plan, draft, original))
        #expect(scope.observes(observed, target: fixture.plan.target, draft: draft, original: original))
        var differentIndex = draft
        differentIndex.indexes?[0].name = "another"
        #expect(!scope.validDraft(differentIndex, for: original))
        var wrongOwner = observed
        wrongOwner.duckDBARTIndexTableIdentity = String(repeating: "x", count: 64)
        #expect(!scope.observes(wrongOwner, target: fixture.plan.target, draft: draft, original: original))
        #expect(fixture.unknown.valid && fixture.unknown.observed == nil)
    }

    @Test(arguments: ["wrong-apply", "wrong-status", "unknown"])
    func exactOriginalIndexReceiptSurvivesOnlyItsBoundOwner(scenario: String) async throws {
        let script = #"""
        import json,sys,copy
        fixture=json.load(open(sys.argv[1])); scenario=sys.argv[2]
        owner='reviewed-art-owner'; approved=None; outcome=None
        for line in sys.stdin:
            command=json.loads(line); kind=command['type']; result=dict(requestId=command['requestId'])
            if kind=='hello':
                result.update(type='hello.ack',protocolVersion=int(sys.argv[3]),capabilities=['duckdbReviewedWriteV1','duckdbARTIndexCreateV1'])
            elif kind=='connect':
                assert command['connection']['sessionPurpose']=='duckdbARTIndex'
                result.update(type='connect.result',sessionId=owner,engine='duckdb',transactionStatus='idle',
                    capabilities=['cancel','executionPolicy','operationAssessment','tableStructureEditorV1','duckdbReviewedWriteV1','duckdbARTIndexCreateV1'])
                policy=command['connection']['policy']
            elif kind=='operation.assess':
                approved=command['operations'][0]['structure']
                result.update(type='operation.assessment',sessionId=owner,queryId=command['queryId'],
                    assessment=dict(decision='allow',policy=policy,authorization='art-grant',operations=[dict(kind='write',statements=[])]))
            elif kind.startswith('structure.'):
                result.update(sessionId=owner,queryId=command['queryId'])
                print(json.dumps(dict(result,type='query.started')),flush=True)
                payload={}
                if kind=='structure.load': payload=dict(baseline=fixture['baseline'])
                if kind=='structure.preview': payload=dict(plan=fixture['plan'])
                if kind=='structure.apply':
                    assert command['structure']['apply']==approved and command['authorization']=='art-grant'
                    outcome=copy.deepcopy(fixture['unknown' if scenario=='unknown' else 'outcome'])
                    if scenario=='wrong-apply': outcome['observed']['duckDBARTIndexTableIdentity']='f'*64
                    payload=dict(outcome=outcome)
                if kind=='structure.status':
                    retained=copy.deepcopy(outcome)
                    if scenario=='wrong-status': retained['observed']['duckDBARTIndexTableIdentity']='f'*64
                    payload=dict(outcome=retained)
                result.update(type=kind+'.result',structure=payload,connected=scenario!='unknown' or kind in ('structure.load','structure.preview'))
                if result['connected']: result['transactionStatus']='idle'
            elif kind=='shutdown':
                result.update(type='shutdown.ack')
            else:
                raise RuntimeError('unexpected scoped request')
            print(json.dumps(result),flush=True)
            if kind=='shutdown': break
        """#
        let fixture = try fixtures()
        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"),
            arguments: ["-u", "-c", script, fixtureURL.path, scenario, String(BackendProtocol.version)])
        try await client.start()
        _ = try await client.request(fixture.connection)
        _ = try await client.request(fixture.load)
        _ = try await client.request(fixture.preview)
        let session = try #require(fixture.load.sessionId)
        let invocation = StructureApply(planId: fixture.plan.id, digest: fixture.plan.digest, executionId: fixture.outcome.executionId)
        let raw = BackendCommand.execute(sessionId: session, sql: "CREATE INDEX blocked ON witness(payload)")
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(raw) }
        _ = try await client.request(.assess(sessionId: session, operations: [.init(type: "structure.apply", structure: invocation)]))
        let apply = BackendCommand(type: "structure.apply", requestId: "apply", sessionId: session, queryId: "q-apply",
            authorization: "art-grant", structure: .init(apply: invocation))
        if scenario == "wrong-apply" {
            await #expect(throws: BackendTransportError(.invalidMessage, outcomeUnknown: true)) { try await client.request(apply) }
        } else {
            let terminal = try await client.request(apply)
            let status = BackendCommand(type: "structure.status", requestId: "status", sessionId: session, queryId: "q-status", structure: .init())
            if scenario == "wrong-status" {
                #expect(terminal.structure?.outcome == fixture.outcome)
                await #expect(throws: BackendTransportError(.invalidMessage)) { try await client.request(status) }
            } else {
                #expect(terminal.connected == false && terminal.transactionStatus == nil && terminal.structure?.outcome == fixture.unknown)
                let retained = try await client.request(status)
                #expect(retained.structure?.outcome == fixture.unknown)
                let replay = BackendCommand(type: "structure.apply", requestId: "replay", sessionId: session, queryId: "q-replay",
                    authorization: "art-grant", structure: .init(apply: invocation))
                await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(replay) }
            }
        }
        _ = await client.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_ART_INDEX"] == "1"))
    func workspaceCreatesOnlyTheReviewedNativeIndex() async throws {
        try await reviewNativeIndex(unique: false)
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_TEST_DUCKDB_UNIQUE_ART_INDEX_FILE"] != nil))
    func workspaceCreatesAndRemovesUniqueOnlyAfterConfirmation() async throws {
        try await reviewNativeIndex(unique: true)
    }

    private func reviewNativeIndex(unique: Bool) async throws {
        let environment = ProcessInfo.processInfo.environment
        let fixtureKey = unique ? "DBEER_TEST_DUCKDB_UNIQUE_ART_INDEX_FILE" : "DBEER_TEST_DUCKDB_ART_INDEX_FILE"
        let original = URL(fileURLWithPath: try #require(environment[fixtureKey]))
        let originalBytes = try Data(contentsOf: original)
        let helper = URL(fileURLWithPath: try #require(environment["DBEER_TEST_HELPER"]))
        let directory = repository.appendingPathComponent("build/duckdb-art-workspace/" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let source = directory.appendingPathComponent("owned art index.duckdb")
        try FileManager.default.copyItem(at: original, to: source)
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(environment: .development, readOnly: false), duckdb: .init(path: source.path, reviewedWrites: true))
        let profile = SavedConnection(name: "ART fixture", settings: settings)
        var decisions = 0
        var confirmed = false
        var latest: OperationConfirmation?
        let workspace = ApplicationWorkspace(connectionStore: MemoryConnectionLibraryStore(library: .init(
            connections: [profile], selectedConnectionId: profile.id)), credentialStore: MemoryConnectionCredentialStore(),
            documentStore: MemorySQLDocumentStore(),
            logicalRelationships: LogicalRelationshipStore(fileURL: directory.appendingPathComponent("relationships.json")),
            automaticallyWatchFiles: false, closeDecision: { _ in .discard },
            executionDecision: { review in latest = review; decisions += 1; return confirmed },
            helperFactory: { BackendClient(executableURL: helper) })
        do {
            await workspace.start()
            await workspace.connectProfile(profile.id)
            let session = try #require(workspace.services[profile.id]?.sessionId)
            await workspace.loadSchemas(profile.id)
            let schema = try #require(workspace.catalogRoots[profile.id]?.first { $0.schema == "main" })
            await workspace.expand(schema)
            let group = try #require(schema.children?.first { $0.objectKind == "table" })
            await workspace.expand(group)
            let table = try #require(group.children?.first { $0.name == "witness" })
            #expect(workspace.canCreateDuckDBARTIndex(table) && !workspace.canEditTableStructure(table))
            await workspace.openTableStructure(table, create: false, duckDBEdit: .artIndex)
            let editor = try #require(workspace.structureEditor)
            let baseline = try #require(editor.baseline, Comment(rawValue: editor.error ?? "No ART baseline"))
            #expect(editor.isDuckDBARTIndex && editor.canOpenDraft && !editor.canSaveDraft && !editor.canPreview && editor.duckDBARTIndexColumn == "payload")
            #expect(editor.duckDBUniqueARTIndexAvailable == unique)
            editor.setDuckDBARTIndexUnique(true)
            #expect(!editor.canPreview)
            editor.setDuckDBARTIndexName("payload_idx")
            #expect((editor.draft.indexes?.first?.unique == true) == unique)
            if unique {
                await editor.preparePreview()
                #expect(editor.preview != nil)
                editor.setDuckDBARTIndexUnique(false)
                #expect(editor.preview == nil && editor.draft.indexes?.first?.name == "payload_idx")
                editor.setDuckDBARTIndexUnique(true)
            }
            await editor.preparePreview()
            let plan = try #require(editor.preview, Comment(rawValue: editor.error ?? "No ART preview"))
            let prefix = unique ? "CREATE UNIQUE INDEX" : "CREATE INDEX"
            #expect(plan.sql == [prefix + #" "payload_idx" ON "owned art index"."main"."witness" USING ART ("payload");"#])
            await editor.apply()
            #expect(decisions == 1 && editor.outcome == nil && editor.preview == plan)
            if unique { #expect(latest?.generatedPreview?.contains(DuckDBARTIndexAdmission.uniqueRisk) == true) }
            let request = CatalogRequest(kind: "indexes", schema: "main", object: "witness", objectKind: "table")
            let untouched = try await workspace.catalog(request, profileID: profile.id)
            #expect(untouched.catalogRecords.isEmpty)
            confirmed = true
            await editor.apply()
            let outcome = try #require(editor.outcome, Comment(rawValue: editor.error ?? "No ART receipt"))
            #expect(decisions == 2 && outcome.state == "applied" && outcome.observed?.indexes?.map(\.name) == ["payload_idx"])
            #expect(outcome.observed?.indexes?.first?.unique == unique)
            #expect(outcome.observed?.duckDBARTIndexTableIdentity == baseline.duckDBARTIndexTableIdentity)
            await editor.checkExecutionStatus()
            #expect(editor.outcome == outcome && editor.canCheckExecutionStatus && editor.error == nil)
            await editor.load()
            #expect(editor.outcome == outcome && editor.baseline == nil)
            let current = try await workspace.catalog(request, profileID: profile.id)
            #expect(current.catalogRecords.map { $0["name"] } == ["payload_idx"])
            #expect(workspace.services[profile.id]?.sessionId == session)
            let sql = "SELECT id, payload FROM main.witness ORDER BY id"
            let document = workspace.newDocument(profileID: profile.id, text: sql)
            await workspace.run(document, sql: sql)
            let expectedRows: [[String?]] = [["-9223372036854775808", "7"], ["2", unique ? "8" : "7"], ["9223372036854775807", "-9"]]
            #expect(document.runtime?.result?.rows == expectedRows)
            await workspace.closeTableStructure()

            #expect(workspace.canRemoveDuckDBARTIndex(table))
            confirmed = false
            await workspace.openTableStructure(table, create: false, duckDBEdit: .artIndexDrop)
            let removal = try #require(workspace.structureEditor)
            let indexed = try #require(removal.baseline, Comment(rawValue: removal.error ?? "No original index"))
            #expect(indexed.indexes?.first?.unique == unique)
            #expect(removal.duckDBARTIndexToRemove == "payload_idx" && !removal.canPreview)
            removal.setDuckDBARTIndexRemoval(true)
            await removal.preparePreview()
            let drop = try #require(removal.preview, Comment(rawValue: removal.error ?? "No removal preview"))
            #expect(drop.sql == [#"DROP INDEX "owned art index"."main"."payload_idx";"#] && drop.destructive == true)
            await removal.apply()
            #expect(decisions == 3 && removal.outcome == nil && removal.preview == drop)
            #expect(latest?.assessment.decision == "confirm" && latest?.assessment.operations.first?.kind == "destructive")
            if unique { #expect(latest?.generatedPreview?.contains(DuckDBARTIndexAdmission.uniqueDropLimitation) == true) }
            let stillIndexed = try await workspace.catalog(request, profileID: profile.id)
            #expect(stillIndexed.catalogRecords.map { $0["name"] } == ["payload_idx"])

            confirmed = true
            await removal.apply()
            let removed = try #require(removal.outcome, Comment(rawValue: removal.error ?? "No removal receipt"))
            #expect(decisions == 4 && removed.state == "applied" && removed.observed?.indexes == [])
            #expect(removed.observed?.duckDBARTIndexTableIdentity == indexed.duckDBARTIndexTableIdentity)
            await removal.checkExecutionStatus()
            #expect(removal.outcome == removed && removal.error == nil)
            let remaining = try await workspace.catalog(request, profileID: profile.id)
            #expect(remaining.catalogRecords.isEmpty && workspace.services[profile.id]?.sessionId == session)
            await workspace.run(document, sql: sql)
            #expect(document.runtime?.result?.rows == expectedRows)
            await workspace.closeTableStructure()
        } catch {
            await workspace.closeTableStructure()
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
    private var fixtureURL: URL { repository.appendingPathComponent("protocol/fixtures/duckdb-reviewed-art-index-v1.json") }
    private func fixtures() throws -> Fixture { try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: fixtureURL)) }
}
