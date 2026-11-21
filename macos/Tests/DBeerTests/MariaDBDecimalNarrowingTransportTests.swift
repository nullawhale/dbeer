import Foundation
import Testing
@testable import DBeer

@MainActor
struct MariaDBDecimalNarrowingTransportTests {
    private let target = StructureTarget(schema: "fixture", table: "samples", create: false)
    private let draft = StructureDraft(columns: [], changes: [.init(name: "amount", type: .init(kind: "numeric", precision: 40, scale: 18))],
                                       allowDestructive: true, authoringVersion: 4, mariaDBDecimalNarrowing: true)

    private func command(_ action: String, _ request: StructureRequest, authorization: String? = nil) -> BackendCommand {
        .init(type: "structure." + action, requestId: UUID().uuidString, sessionId: "owner", queryId: UUID().uuidString,
              authorization: authorization, structure: request)
    }

    private func connect(hello: Bool = true, owner: Bool = true, dedicated: Bool = true, fault: String = "") async throws -> BackendClient {
        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        cap='tableStructureMariaDBDecimalNarrowingV1'
        fault='\(fault)'
        target=dict(schema='fixture',table='samples',create=False)
        baseline=dict(id='baseline',engine='mariadb',target=target,fingerprint='a'*64,limitations=[],keys=[],indexes=[],dependencyProof=True)
        column=dict(name='amount',nativeType='decimal(50,20)',nullable=True,defaultExpression='NULL',editableType=dict(kind='numeric',precision=50,scale=20))
        outcome=None
        for line in sys.stdin:
            command=json.loads(line)
            kind=command['type']
            def send(name,**fields):
                print(json.dumps(dict(type=name,requestId=command['requestId'],**fields)),flush=True)
            if kind=='hello':
                send('hello.ack',protocolVersion=6,capabilities=[cap] if \(hello ? "True" : "False") else []); continue
            if kind=='connect':
                send('connect.result',sessionId='owner',engine='mariadb',connected=True,transactionStatus='idle',capabilities=[cap] if \(owner ? "True" : "False") else []); continue
            if kind=='shutdown':
                send('shutdown.ack'); break
            wire=dict(sessionId=command['sessionId'],queryId=command['queryId'])
            send('query.started',**wire)
            request=command['structure']
            if kind=='structure.load':
                observed=dict(column)
                if request.get('observeMariaDBDecimalNarrowing') or fault=='unsolicited':
                    observed['mariaDBDecimalNarrowingAvailable']=True
                body=dict(baseline=dict(baseline,columns=[observed]))
            elif kind=='structure.preview':
                ddl='SET STATEMENT lock_wait_timeout=5 FOR\\nALTER TABLE `fixture`.`samples` MODIFY COLUMN `amount` decimal(40,18) DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE;'
                scale='19' if fault=='wrong-scan' else '18'
                check='SET STATEMENT lock_wait_timeout=5, max_statement_time=30 FOR\\nSELECT CAST(COUNT(*) AS CHAR) FROM `fixture`.`samples` WHERE `amount` <= -10000000000000000000000 OR `amount` >= 10000000000000000000000 OR `amount` <> TRUNCATE(`amount`,'+scale+');'
                effect='Future writes use the narrower DECIMAL range or scale. MariaDB can round even in strict mode. Apply refuses existing values requiring truncation or rounding and verifies exact retained values.'
                body=dict(plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=target,sql=[ddl],risks=[],destructive=True,
                    consequences=[dict(kind='typeConversion',object='samples.amount',message=effect)],
                    validationChecks=[dict(id='mariadb-decimal-range',summary='Exact decimal representability',sql=check,risks=[])]))
            elif kind=='structure.apply':
                apply=request['apply']
                after=dict(baseline,fingerprint='c'*64,columns=[dict(column,nativeType='decimal(40,18)',editableType=dict(kind='numeric',precision=40,scale=(19 if fault=='wrong-apply-scale' else 18)))])
                outcome=dict(executionId=apply['executionId'],planId=apply['planId'],state='applied',steps=[dict(state='applied')],observed=after)
                body=dict(outcome=outcome)
            elif kind=='structure.status':
                retained=json.loads(json.dumps(outcome))
                if fault=='wrong-receipt':
                    retained['executionId']='substitute'
                if fault=='wrong-status-precision':
                    retained['observed']['columns'][0]['editableType']['precision']=39
                body=dict(outcome=retained)
            else:
                raise RuntimeError('unexpected fixture request')
            connected=kind not in ('structure.apply','structure.status')
            if connected:
                wire['transactionStatus']='idle'
            send(kind+'.result',**wire,connected=connected,structure=body)
        """])
        try await client.start()
        var settings = ConnectionSettings(host: "fixture.invalid", port: 3306, database: target.schema, user: "fixture",
                                          password: "", sslMode: "disable", engine: .mariadb)
        settings.sessionPurpose = dedicated ? "structure" : nil
        _ = try await client.request(.connect(settings))
        return client
    }

    @Test(arguments: ["hello", "owner", "generic", "unsolicited"])
    func refusesUnsupportedMarkerOrOwner(_ fault: String) async throws {
        let client = try await connect(hello: fault != "hello", owner: fault != "owner", dedicated: fault != "generic", fault: fault)
        if fault == "unsolicited" {
            await #expect(throws: BackendTransportError.self) { try await client.request(command("load", .init(target: target))) }
        } else {
            let legacy = try await client.request(command("load", .init(target: target)))
            #expect(legacy.structure?.baseline?.hasMariaDBDecimalNarrowingEvidence == false)
            await #expect(throws: BackendRequestError.invalidCommand) {
                try await client.request(command("load", .init(target: target, observeMariaDBDecimalNarrowing: true)))
            }
        }
        _ = await client.shutdown()
    }

    @Test(arguments: ["", "wrong-scan", "wrong-receipt", "wrong-apply-scale", "wrong-status-precision"])
    func admitsOnlyReviewedPlanAndOriginalReceipt(_ fault: String) async throws {
        let client = try await connect(fault: fault)
        let preview = command("preview", .init(baselineId: "baseline", draft: draft))
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(preview) }
        let load = try await client.request(command("load", .init(target: target, observeMariaDBDecimalNarrowing: true)))
        #expect(load.structure?.baseline?.mariaDBDecimalNarrowingColumns.map(\.name) == ["amount"])
        if fault == "wrong-scan" {
            await #expect(throws: BackendTransportError.self) { try await client.request(preview) }
        } else {
            let planned = try await client.request(preview)
            let plan = try #require(planned.structure?.plan)
            let invocation = StructureApply(planId: plan.id, digest: plan.digest, executionId: "original")
            let apply = command("apply", .init(apply: invocation), authorization: "grant")
            if fault == "wrong-apply-scale" {
                await #expect(throws: BackendTransportError.self) { try await client.request(apply) }
                _ = await client.shutdown()
                return
            }
            let outcome = try await client.request(apply)
            #expect(outcome.structure?.outcome?.observed?.columns.first?.nativeType == "decimal(40,18)")
            await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(apply) }
            if fault == "wrong-receipt" || fault == "wrong-status-precision" {
                await #expect(throws: BackendTransportError.self) { try await client.request(command("status", .init())) }
            } else {
                let retained = try await client.request(command("status", .init()))
                #expect(retained.structure?.outcome == outcome.structure?.outcome)
            }
        }
        _ = await client.shutdown()
    }

    @Test func sharedScopeRequiresOneChangeAndDraftContainsNoAuthority() throws {
        struct Fixture: Decodable { let legacy: BackendCommand; let valid: [BackendCommand]; let invalid: [String] }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/mariadb-decimal-narrowing-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        #expect(fixture.legacy.structure?.valid(for: fixture.legacy.type) == true && fixture.legacy.structure?.observeMariaDBDecimalNarrowing == nil)
        for request in fixture.valid {
            #expect(request.structure?.valid(for: request.type) == true)
            #expect(try JSONDecoder().decode(BackendCommand.self, from: JSONEncoder().encode(request)) == request)
        }
        for raw in fixture.invalid {
            var accepted = false
            do {
                let frame = Data(raw.utf8)
                _ = try GPUIProductBuildIdentity.optionalFromFrame(frame, maximumFrameBytes: BackendProtocol.maxFrameBytes)
                let command = try JSONDecoder().decode(BackendCommand.self, from: frame)
                accepted = command.structure?.valid(for: command.type) == true
            } catch {}
            #expect(!accepted)
        }
        let document = StructureDraftDocument(engine: .mariadb, target: target, draft: draft)
        #expect(document.formatVersion == StructureDraftDocument.mariaDBDecimalNarrowingFormatVersion)
        let encoded = try StructureDraftStore.text(document)
        #expect(try JSONDecoder().decode(StructureDraftDocument.self, from: Data(encoded.utf8)) == document)
        #expect(!encoded.contains("allowDestructive") && !encoded.contains("planId"))
        var old = try #require(JSONSerialization.jsonObject(with: Data(encoded.utf8)) as? [String: Any])
        old["formatVersion"] = 11
        #expect(throws: (any Error).self) {
            try JSONDecoder().decode(StructureDraftDocument.self, from: JSONSerialization.data(withJSONObject: old))
        }
    }
}
