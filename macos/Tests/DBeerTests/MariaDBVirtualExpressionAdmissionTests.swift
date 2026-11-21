import Foundation
import Testing
@testable import DBeer

struct MariaDBVirtualExpressionAdmissionTests {
    private let target = StructureTarget(schema: "fixture", table: "owned", create: false)
    private let settings = ConnectionSettings(host: "synthetic.invalid", port: 3306, database: "fixture", user: "fixture", password: "", sslMode: "disable", engine: .mariadb)
    private var draft: StructureDraft {
        .init(columns: [], changes: [.init(name: "g", generated: .init(storage: "virtual", expression: "`n` + 2"))], authoringVersion: 2)
    }
    private var baseline: StructureBaseline {
        .init(id: "baseline", target: target, engine: "mariadb", fingerprint: String(repeating: "a", count: 64),
              columns: [.init(name: "n", nativeType: "int(11)", nullable: true),
                        .init(name: "g", nativeType: "bigint(20)", nullable: true, mariaDBVirtualExpression: "`n` + 1")],
              limitations: [], dependencyProof: true)
    }
    private var reviewedSQL: String {
        "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE `fixture`.`owned` MODIFY COLUMN `g` BIGINT(20) GENERATED ALWAYS AS ((`n` + 2)) VIRTUAL, ALGORITHM=INSTANT, LOCK=NONE;"
    }

    @Test func exactSQLAndSingletonTypedDraft() {
        let original = StructurePlan(id: "plan", baselineId: baseline.id, digest: String(repeating: "b", count: 64),
            target: target, sql: [reviewedSQL], risks: [], destructive: true,
            consequences: [.init(kind: "valueGeneration", object: "owned.g", message: "Recompute this column.")])
        #expect(original.matchesMariaDBVirtualExpression(draft, baseline: baseline))
        for replacement in [("`fixture`", "`other`"), ("`g`", "`other`"), ("+ 2", "+ 3"),
                            ("BIGINT(20)", "INT(11)"), ("VIRTUAL", "STORED"), ("INSTANT", "COPY"),
                            (" VIRTUAL", " VIRTUAL COMMENT 'injected'")] {
            var plan = original
            plan.sql = [reviewedSQL.replacingOccurrences(of: replacement.0, with: replacement.1)]
            #expect(!plan.matchesMariaDBVirtualExpression(draft, baseline: baseline))
        }
        var mixed = draft
        mixed.changes?[0].nullable = false
        #expect(mixed.mariaDBVirtualExpressionColumn(in: baseline) == nil)
        mixed = draft
        mixed.columns = [.init(name: "added", type: .init(kind: "integer"), nullable: true, default: .init(kind: "none"))]
        #expect(mixed.mariaDBVirtualExpressionColumn(in: baseline) == nil)
        for expression in ["`n` + 1", "`g` + 2", "`unknown` + 2", "`n` + 2); DROP TABLE owned", "`n` -- 2", "`n` + (2"] {
            var malformed = draft
            malformed.changes?[0].generated?.expression = expression
            #expect(malformed.mariaDBVirtualExpressionColumn(in: baseline) == nil)
        }
        var unsupported = baseline
        unsupported.dependencyProof = false
        #expect(draft.mariaDBVirtualExpressionColumn(in: unsupported) == nil)
        unsupported = baseline
        unsupported.columns[1].mariaDBVirtualExpression = nil
        #expect(draft.mariaDBVirtualExpressionColumn(in: unsupported) == nil)
    }

    @Test(arguments: [(true, true), (true, false), (false, true)])
    func transportRequiresHelloAndOriginalOwner(flags: (Bool, Bool)) async throws {
        let client = peer(hello: flags.0, owner: flags.1)
        do {
            try await client.start()
            let first = try #require(await client.request(.connect(settings)).sessionId)
            let second = try #require(await client.request(.connect(settings)).sessionId)
            let admitted = flags.0 && flags.1
            for (session, support) in [(first, admitted), (second, false)] {
                #expect(await client.supportsMariaDBVirtualExpression(sessionId: session) == support)
                let reply = try await client.request(command("load", session, .init(target: target)))
                #expect((reply.structure?.baseline?.mariaDBVirtualExpressionColumn != nil) == support)
                let request = command("preview", session, .init(baselineId: "baseline", draft: draft))
                if support {
                    #expect(try await client.request(request).structure?.plan?.sql == [reviewedSQL])
                } else {
                    await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(request) }
                }
            }
            _ = await client.shutdown()
        } catch {
            _ = await client.shutdown()
            throw error
        }
    }

    @Test(arguments: ["wrongTarget", "unexpectedObservation"])
    func transportRejectsUnreviewedReplies(mode: String) async throws {
        let client = peer(hello: true, owner: mode == "wrongTarget", mode: mode)
        do {
            try await client.start()
            let session = try #require(await client.request(.connect(settings)).sessionId)
            let load = command("load", session, .init(target: target))
            if mode == "wrongTarget" {
                _ = try await client.request(load)
                let request = command("preview", session, .init(baselineId: "baseline", draft: draft))
                await #expect(throws: BackendTransportError.self) { try await client.request(request) }
            } else {
                await #expect(throws: BackendTransportError.self) { try await client.request(load) }
            }
            _ = await client.shutdown()
        } catch {
            _ = await client.shutdown()
            throw error
        }
    }

    private func command(_ operation: String, _ session: String, _ request: StructureRequest) -> BackendCommand {
        .init(type: "structure." + operation, requestId: UUID().uuidString, sessionId: session,
              queryId: UUID().uuidString, structure: request)
    }

    private func peer(hello: Bool, owner: Bool, mode: String = "") -> BackendClient {
        BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        hello,owner,mode,sql=sys.argv[1:]
        cap='tableStructureMariaDBVirtualExpressionV1'
        serial=0
        def send(v): print(json.dumps(v),flush=True)
        for line in sys.stdin:
            c=json.loads(line);typ=c['type'];base=dict(requestId=c['requestId'])
            if typ=='hello':
                send(dict(base,type='hello.ack',protocolVersion=6,capabilities=[cap] if hello=='1' else []));continue
            if typ=='shutdown':
                send(dict(base,type='shutdown.ack'));break
            if typ=='connect':
                serial+=1
                send(dict(base,type='connect.result',engine='mariadb',sessionId='owner-'+str(serial),transactionStatus='idle',connected=True,
                          capabilities=[cap] if owner=='1' and serial==1 else []));continue
            base.update(sessionId=c['sessionId'],queryId=c['queryId'])
            send(dict(base,type='query.started'))
            if typ=='structure.load':
                opted=c['structure'].get('observeMariaDBVirtualExpression') is True
                if opted != (hello==owner=='1' and base['sessionId']=='owner-1'): raise RuntimeError('Incorrect projection opt-in')
                g=dict(name='g',nativeType='bigint(20)',nullable=True)
                if opted or mode=='unexpectedObservation': g['mariaDBVirtualExpression']='`n` + 1'
                columns=[dict(name='n',nativeType='int(11)',nullable=True),g]
                baseline=dict(id='baseline',target=c['structure']['target'],engine='mariadb',fingerprint='a'*64,
                              columns=columns,limitations=[],dependencyProof=True)
                send(dict(base,type=typ+'.result',connected=True,transactionStatus='idle',structure=dict(baseline=baseline)));continue
            if typ=='structure.preview':
                target=dict(schema='fixture',table='owned',create=False)
                if mode=='wrongTarget': sql=sql.replace('`owned`','`unreviewed`')
                plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=target,sql=[sql],risks=[],destructive=True,
                          consequences=[dict(kind='valueGeneration',object='owned.g',message='Recompute this column.')])
                send(dict(base,type=typ+'.result',connected=True,transactionStatus='idle',structure=dict(plan=plan)));continue
            raise RuntimeError('Unexpected command')
        """, hello ? "1" : "0", owner ? "1" : "0", mode, reviewedSQL])
    }
}
