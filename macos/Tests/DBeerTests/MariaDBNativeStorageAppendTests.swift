import Foundation
import Testing
@testable import DBeer

/// Framed subprocess and injected model decisions only.
@MainActor
struct MariaDBNativeStorageAppendTests {
    private let target = StructureTarget(schema: "fixture", table: "samples", create: false)
    private let draft = StructureDraft(columns: [.init(name: "extra", type: .init(kind: "integer"), nullable: true, default: .init(kind: "null"))],
                                       allowDestructive: true, authoringVersion: 4)

    private func peer(hello: Bool = true, owner: Bool = true, wrongPlan: Bool = false, wrongStatus: Bool = false, ordinary: Bool = false) -> BackendClient {
        BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        cap='tableStructureMariaDBNativeStorageAppendV1'
        target=dict(schema='fixture',table='samples',create=False)
        advanced=dict(kinds=['mariaDBAria'],scope='operation',familyCount=1,nontransactional=True,
            operations=[dict(kind=k,available=False,reason='Outside the scoped workflow') for k in 'renameTable renameColumn addColumn dropColumn default nullable type index key foreignKey generation reconstruction hierarchy'.split()],
            relations=[dict(target=target,kind='table',persistence='permanent',partitionMember=False,storageEngine='Aria',parents=[],rowSecurity=False,forceRowSecurity=False,policies=[])])
        baseline=dict(id='baseline',target=target,engine='mariadb',fingerprint='a'*64,limitations=[],dependencyProof=True,
            columns=[dict(name='id',nativeType='bigint(20)',nullable=True,defaultExpression='NULL')])
        if not \(ordinary ? "True" : "False"):
            baseline['advanced']=advanced
        retained=None
        for line in sys.stdin:
            c=json.loads(line)
            kind=c['type']
            def send(name,**fields):
                print(json.dumps(dict(type=name,requestId=c['requestId'],**fields)),flush=True)
            if kind=='hello':
                send('hello.ack',protocolVersion=6,capabilities=[cap] if \(hello ? "True" : "False") else []); continue
            if kind=='connect':
                send('connect.result',sessionId='owner',engine='mariadb',transactionStatus='idle',connected=True,capabilities=[cap] if \(owner ? "True" : "False") else []); continue
            if kind=='disconnect':
                send('disconnect.ack',sessionId=c['sessionId']); continue
            if kind=='shutdown':
                send('shutdown.ack'); break
            wire=dict(sessionId=c['sessionId'],queryId=c['queryId'])
            send('query.started',**wire)
            connected=kind not in ('structure.apply','structure.status')
            if connected:
                wire['transactionStatus']='idle'
            if kind=='structure.load':
                body=dict(baseline=baseline)
            elif kind=='structure.preview':
                lock='NONE' if \(wrongPlan ? "True" : "False") else 'EXCLUSIVE'
                sql='SET STATEMENT lock_wait_timeout=5 FOR\\nALTER TABLE `fixture`.`samples` ADD COLUMN `extra` INT NULL DEFAULT NULL, ALGORITHM=COPY, LOCK='+lock+';'
                body=dict(plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=target,sql=[sql],risks=[],destructive=True,
                    consequences=[dict(kind='storageRebuild',object='samples',message='Native rebuild.')]))
            elif kind=='structure.apply':
                a=c['structure']['apply']
                observed=dict(baseline,columns=baseline['columns']+[dict(name='extra',nativeType='int(11)',nullable=True,defaultExpression='NULL')])
                retained=dict(executionId=a['executionId'],planId=a['planId'],state='applied',steps=[dict(state='applied')],observed=observed)
                body=dict(outcome=retained)
            elif kind=='structure.status':
                body=dict(outcome=dict(retained,executionId='different') if \(wrongStatus ? "True" : "False") else retained)
            else:
                raise RuntimeError('unexpected fixture request')
            send(kind+'.result',**wire,connected=connected,structure=body)
        """])
    }

    private func settings(purpose: String? = "structure") -> ConnectionSettings {
        var settings = ConnectionSettings(host: "synthetic.invalid", port: 3306, database: target.schema, user: "synthetic", password: "", sslMode: "disable", engine: .mariadb)
        settings.sessionPurpose = purpose
        return settings
    }

    private func connect(_ client: BackendClient, purpose: String? = "structure") async throws -> String {
        try await client.start()
        let reply = try await client.request(.connect(settings(purpose: purpose)))
        return try #require(reply.sessionId)
    }

    private func command(_ operation: String, _ request: StructureRequest, authorization: String? = nil) -> BackendCommand {
        .init(type: "structure." + operation, requestId: UUID().uuidString, sessionId: "owner", queryId: UUID().uuidString,
              authorization: authorization, structure: request)
    }

    @Test(arguments: [false, true], [false, true])
    func storageLoadRequiresBothCapabilities(hello: Bool, owner: Bool) async throws {
        let client = peer(hello: hello, owner: owner)
        _ = try await connect(client)
        let load = command("load", .init(target: target, observeMariaDBNativeStorageAppend: true))
        if hello && owner {
            #expect(try await client.request(load).structure?.baseline?.mariaDBNativeStorageAppendEngine == "Aria")
        } else {
            await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(load) }
        }
        _ = await client.shutdown()
    }

    @Test(arguments: [false, true])
    func storageObservationRequiresAnOptedDedicatedOwner(dedicated: Bool) async throws {
        let client = peer()
        _ = try await connect(client, purpose: dedicated ? "structure" : nil)
        if dedicated {
            await #expect(throws: BackendTransportError.self) { try await client.request(command("load", .init(target: target))) }
        } else {
            await #expect(throws: BackendRequestError.invalidCommand) {
                try await client.request(command("load", .init(target: target, observeMariaDBNativeStorageAppend: true)))
            }
        }
        _ = await client.shutdown()
    }

    @Test func ordinaryObservationRemainsOrdinaryWithOptIn() async throws {
        let client = peer(ordinary: true)
        _ = try await connect(client)
        let loaded = try await client.request(command("load", .init(target: target, observeMariaDBNativeStorageAppend: true)))
        #expect(loaded.structure?.baseline?.advanced == nil)
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(command("preview", .init(baselineId: "baseline", draft: draft)))
        }
        _ = await client.shutdown()
    }

    @Test func previewRejectsAnUnlockedSubstitute() async throws {
        let client = peer(wrongPlan: true)
        _ = try await connect(client)
        _ = try await client.request(command("load", .init(target: target, observeMariaDBNativeStorageAppend: true)))
        await #expect(throws: BackendTransportError.self) {
            try await client.request(command("preview", .init(baselineId: "baseline", draft: draft)))
        }
        _ = await client.shutdown()
    }

    @Test(arguments: [false, true])
    func editorReviewsAndRetainsTheOriginalStorageReceipt(wrongStatus: Bool) async throws {
        let client = peer(wrongStatus: wrongStatus)
        var allowed = false, approve = false, confirmations = 0, authorizations = 0
        let model = TableStructureEditorModel(profile: .init(name: "Synthetic", settings: settings()), schema: target.schema, table: target.table, create: false,
            connect: {
                let session = try await connect(client)
                allowed = await client.supportsMariaDBNativeStorageAppend(sessionId: session)
                return session
            }, send: { try await client.request($0) }, authorize: { _, _, _ in authorizations += 1; return "grant" }, bindingIsCurrent: { true },
            mariaDBNativeStorageAppendSupported: { allowed }, confirmPlan: { _, _ in confirmations += 1; return approve }, changed: { _ in })
        await model.load()
        try #require(model.mariaDBNativeStorageAppendAvailable && model.baseline?.advanced?.permits("addColumn") == false)
        model.draft = draft
        #expect(model.canPreview && model.draft.authoringVersion == 4 && !model.destructiveAvailable)
        await model.preparePreview()
        let plan = try #require(model.preview)
        var bad = StructureApply(planId: plan.id, digest: plan.digest, executionId: "substitute")
        bad.digest = String(repeating: "c", count: 64)
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(command("apply", .init(apply: bad), authorization: "grant"))
        }
        await model.apply()
        #expect(confirmations == 1 && authorizations == 0 && model.preview == plan)
        approve = true
        await model.apply()
        let receipt = try #require(model.outcome)
        #expect(confirmations == 2 && authorizations == 1 && receipt.state == "applied" && receipt.observed?.columns.last?.name == "extra")
        await model.checkExecutionStatus()
        #expect(model.outcome == receipt)
        #expect((model.error != nil) == wrongStatus)
        _ = await client.shutdown()
    }

    @Test func portableIntentRetainsV4ButDropsApproval() throws {
        let saved = StructureDraftDocument(engine: .mariadb, target: target, draft: draft)
        let encoded = try JSONEncoder().encode(saved)
        #expect(saved.formatVersion == StructureDraftDocument.mariaDBNativeStorageAppendFormatVersion)
        #expect(try JSONDecoder().decode(StructureDraftDocument.self, from: encoded) == saved)
        #expect(saved.draft.isMariaDBNativeStorageAppend && saved.draft.authoringVersion == 4 && saved.draft.allowDestructive == nil)
    }
}
