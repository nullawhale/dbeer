import Foundation
import Testing
@testable import DBeer

/// Private framed peer and value-only assertions. No database, windows or presenters.
struct MariaDBNumericReorderAdmissionTests {
    private let target = StructureTarget(schema: "demo", table: "digits", create: false)
    private let order = ["id", "b", "a"]
    private let exactSQL = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE `demo`.`digits` MODIFY COLUMN `b` int(11) DEFAULT NULL AFTER `id`, FORCE, ALGORITHM=INPLACE, LOCK=NONE;"

    @Test(arguments: [(false, true), (true, false), (true, true)])
    func exactReorderRequiresHelperAndOwnerCapability(_ capabilities: (Bool, Bool)) async throws {
        let client = peer(hello: capabilities.0, owner: capabilities.1)
        try await client.start()
        let settings = ConnectionSettings(host: "synthetic.invalid", port: 3306, database: "demo", user: "user", password: "", sslMode: "disable", engine: .mariadb)
        _ = try await client.request(.connect(settings))
        let load = BackendCommand(type: "structure.load", requestId: "load", sessionId: "owner", queryId: "load-q", structure: .init(target: target))
        let loaded = try await client.request(load)
        let baseline = try #require(loaded.structure?.baseline)
        #expect(baseline.admitsMariaDBNumericReorder)
        let draft = StructureDraft(columns: [], allowDestructive: true, authoringVersion: 5, columnOrder: order)
        let preview = BackendCommand(type: "structure.preview", requestId: "review", sessionId: "owner", queryId: "review-q", structure: .init(baselineId: baseline.id, draft: draft))
        if capabilities.0 && capabilities.1 {
            let response = try await client.request(preview)
            let plan = try #require(response.structure?.plan)
            #expect(plan.sql == [exactSQL] && plan.matchesMariaDBNumericReorder(draft, baseline: baseline))
            var wrong = plan
            wrong.sql[0] = wrong.sql[0].replacingOccurrences(of: " AFTER `id`", with: " FIRST")
            #expect(!wrong.matchesMariaDBNumericReorder(draft, baseline: baseline))
            wrong = plan
            wrong.sql[0] = wrong.sql[0].replacingOccurrences(of: " DEFAULT NULL", with: " DEFAULT 9")
            #expect(!wrong.matchesMariaDBNumericReorder(draft, baseline: baseline))
        } else {
            do {
                _ = try await client.request(preview)
                Issue.record("The legacy helper received a numeric reorder without its paired capability.")
            } catch { #expect(error as? BackendRequestError == .invalidCommand) }
        }
        let shutdown = await client.shutdown()
        #expect(shutdown.acknowledged && !shutdown.forced)
    }

    private func peer(hello: Bool, owner: Bool) -> BackendClient {
        BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        cap='tableStructureMariaDBNumericReorderV1'
        hello=\(hello ? "True" : "False");owner=\(owner ? "True" : "False")
        target=dict(schema='demo',table='digits',create=False)
        columns=[dict(name=n,nativeType='int(11)',nullable=n!='id') for n in ['id','a','b']]
        keys=[dict(kind='primary',name='PRIMARY',columns=['id'],supported=True)]
        baseline=dict(id='baseline',engine='mariadb',target=target,fingerprint='a'*64,columns=columns,limitations=[],keys=keys,indexes=[],dependencyProof=True)
        plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=target,sql=[sys.argv[1]],risks=[],destructive=True,consequences=[dict(kind='locking',object='demo.digits',message='Verified rebuild')],validationChecks=[])
        def send(v): print(json.dumps(v),flush=True)
        for ln in sys.stdin:
            c=json.loads(ln);typ=c['type'];b=dict(requestId=c['requestId'])
            if typ=='hello': send(dict(b,type='hello.ack',protocolVersion=6,capabilities=['tableStructureAuthoringV2']+([cap] if hello else [])));continue
            if typ=='connect': send(dict(b,type='connect.result',sessionId='owner',engine='mariadb',connected=True,transactionStatus='idle',capabilities=['tableStructureEditorV1','tableStructureAuthoringV2']+([cap] if owner else [])));continue
            if typ=='shutdown': send(dict(b,type='shutdown.ack'));break
            b.update(sessionId=c['sessionId'],queryId=c['queryId'])
            send(dict(b,type='query.started'))
            if typ=='structure.load': send(dict(b,type=typ+'.result',connected=True,transactionStatus='idle',structure=dict(baseline=baseline)));continue
            if typ=='structure.preview': send(dict(b,type=typ+'.result',connected=True,transactionStatus='idle',structure=dict(plan=plan)));continue
        """, exactSQL])
    }
}
