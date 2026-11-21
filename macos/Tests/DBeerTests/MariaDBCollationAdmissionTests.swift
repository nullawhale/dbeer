import Foundation
import Testing
@testable import DBeer

struct MariaDBCollationAdmissionTests {
    private let target = StructureTarget(schema: "fixture", table: "owned", create: false)
    private let settings = ConnectionSettings(host: "synthetic.invalid", port: 3306, database: "fixture", user: "fixture", password: "", sslMode: "disable", engine: .mariadb)
    private let effect = "String comparisons and sort order use the new collation. The column retains its character set and stored bytes."
    private var draft: StructureDraft {
        .init(columns: [], changes: [.init(name: "label", collation: .init(schema: "", name: "utf8mb4_unicode_ci"))],
              allowDestructive: true, authoringVersion: 4)
    }
    private var baseline: StructureBaseline {
        .init(id: "baseline", target: target, engine: "mariadb", fingerprint: String(repeating: "a", count: 64),
              columns: [.init(name: "label", nativeType: "varchar(32)", nullable: true, defaultExpression: "NULL", mariaDBCollation: "utf8mb4_bin")],
              limitations: [], dependencyProof: true)
    }
    private var reviewedSQL: String {
        "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE `fixture`.`owned` MODIFY COLUMN `label` varchar(32) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL, ALGORITHM=INSTANT, LOCK=NONE;"
    }

    @Test func exactPlanPreservesTypeCharsetDefaultAndComparisonEffect() {
        let original = StructurePlan(id: "plan", baselineId: baseline.id, digest: String(repeating: "b", count: 64),
            target: target, sql: [reviewedSQL], risks: [], destructive: true,
            consequences: [.init(kind: "typeConversion", object: "owned.label", message: effect)])
        #expect(original.matchesMariaDBCollation(draft, baseline: baseline))
        for replacement in [("`fixture`", "`other`"), ("`label`", "`other`"), ("utf8mb4 ", "utf8 "),
                            ("COLLATE utf8mb4_unicode_ci", "COLLATE latin1_bin"), ("varchar(32)", "varchar(33)"),
                            ("DEFAULT NULL", "DEFAULT 'NULL'"), ("INSTANT", "COPY"), ("LOCK=NONE", "LOCK=EXCLUSIVE")] {
            var plan = original
            plan.sql = [reviewedSQL.replacingOccurrences(of: replacement.0, with: replacement.1)]
            #expect(!plan.matchesMariaDBCollation(draft, baseline: baseline))
        }
        var omittedEffect = original
        omittedEffect.consequences[0].message = "Change the column."
        #expect(!omittedEffect.matchesMariaDBCollation(draft, baseline: baseline))
        var mixed = draft
        mixed.changes?[0].charset = "utf8mb4"
        #expect(mixed.mariaDBCollationColumn(in: baseline) == nil)
        mixed = draft
        mixed.changes?[0].collation?.name = "utf8mb4_bin"
        #expect(mixed.mariaDBCollationColumn(in: baseline) == nil)
        mixed.changes?[0].collation?.name = "utf8mb4_general_ci"
        #expect(mixed.mariaDBCollationColumn(in: baseline) == nil)
        var unsupported = baseline
        unsupported.columns[0].defaultExpression = "'NULL'"
        #expect(draft.mariaDBCollationColumn(in: unsupported) == nil)
        unsupported = baseline
        unsupported.dependencyProof = false
        #expect(draft.mariaDBCollationColumn(in: unsupported) == nil)
    }

    @Test(arguments: [(true, true), (true, false), (false, true)])
    func negotiationAndExactBaselineBelongToOriginalOwner(flags: (Bool, Bool)) async throws {
        let client = peer(hello: flags.0, owner: flags.1)
        do {
            try await client.start()
            let first = try #require(await client.request(.connect(settings)).sessionId)
            let second = try #require(await client.request(.connect(settings)).sessionId)
            for (session, support) in [(first, flags.0 && flags.1), (second, false)] {
                #expect(await client.supportsMariaDBCollation(sessionId: session) == support)
                let reply = try await client.request(command("load", session, .init(target: target)))
                #expect((reply.structure?.baseline?.mariaDBCollationColumns.count == 1) == support)
                let request = command("preview", session, .init(baselineId: "baseline", draft: draft))
                if support {
                    let stale = command("preview", session, .init(baselineId: "stale", draft: draft))
                    await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(stale) }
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

    @Test(arguments: ["wrongCharset", "unexpectedObservation"])
    func transportRejectsUnreviewedReplies(mode: String) async throws {
        let client = peer(hello: true, owner: mode == "wrongCharset", mode: mode)
        do {
            try await client.start()
            let session = try #require(await client.request(.connect(settings)).sessionId)
            let load = command("load", session, .init(target: target))
            if mode == "wrongCharset" {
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
        hello,owner,mode,sql,effect=sys.argv[1:]
        cap='tableStructureMariaDBCollationV1'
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
                opted=c['structure'].get('observeMariaDBCollation') is True
                if opted != (hello==owner=='1' and base['sessionId']=='owner-1'): raise RuntimeError('Incorrect collation projection opt-in')
                col=dict(name='label',nativeType='varchar(32)',nullable=True,defaultExpression='NULL')
                if opted or mode=='unexpectedObservation': col['mariaDBCollation']='utf8mb4_bin'
                baseline=dict(id='baseline',target=c['structure']['target'],engine='mariadb',fingerprint='a'*64,
                              columns=[col],limitations=[],dependencyProof=True)
                send(dict(base,type=typ+'.result',connected=True,transactionStatus='idle',structure=dict(baseline=baseline)));continue
            if typ=='structure.preview':
                target=dict(schema='fixture',table='owned',create=False)
                if mode=='wrongCharset': sql=sql.replace('CHARACTER SET utf8mb4','CHARACTER SET utf8')
                plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=target,sql=[sql],risks=[],destructive=True,
                          consequences=[dict(kind='typeConversion',object='owned.label',message=effect)])
                send(dict(base,type=typ+'.result',connected=True,transactionStatus='idle',structure=dict(plan=plan)));continue
            raise RuntimeError('Unexpected command')
        """, hello ? "1" : "0", owner ? "1" : "0", mode, reviewedSQL, effect])
    }
}
