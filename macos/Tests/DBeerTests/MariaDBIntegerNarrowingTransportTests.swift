import Foundation
import Testing
@testable import DBeer

/// Framed subprocess only. No workspace windows or application activation.
@MainActor
struct MariaDBIntegerNarrowingTransportTests {
    private let target = StructureTarget(schema: "fixture", table: "amounts", create: false)
    private func draft(charset: Bool) -> StructureDraft {
        .init(columns: [], changes: [charset ? MariaDBStructureCharset.latin1.change(column: "n") : .init(name: "n", type: .init(kind: "integer"))],
              allowDestructive: true, authoringVersion: 4)
    }
    private func loadRequest(charset: Bool) -> StructureRequest {
        .init(target: target, observeMariaDBIntegerNarrowing: charset ? nil : true, observeMariaDBCharset: charset ? true : nil)
    }

    private func peer(charset: Bool, hello: Bool = true, owner: Bool = true, unsolicited: Bool = false, bad: String = "") -> BackendClient {
        BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        charset=\(charset ? "True" : "False")
        cap='tableStructureMariaDBCharsetConversionV1' if charset else 'tableStructureMariaDBIntegerNarrowingV1'
        sibling=['tableStructureMariaDBIntegerNarrowingV1'] if charset else []
        marker='observeMariaDBCharset' if charset else 'observeMariaDBIntegerNarrowing'
        check_id='mariadb-charset-roundtrip' if charset else 'mariadb-bigint-int-range'
        target=dict(schema='fixture',table='amounts',create=False)
        baseline=dict(id='baseline',engine='mariadb',target=target,fingerprint='a'*64,limitations=[],keys=[],indexes=[],dependencyProof=True)
        column=dict(name='n',nativeType='varchar(40)' if charset else 'bigint(20)',nullable=True,defaultExpression='NULL')
        definition="`n` varchar(40) CHARACTER SET latin1 COLLATE latin1_bin DEFAULT NULL" if charset else "`n` INT DEFAULT NULL COMMENT 'retained'"
        report=None
        applied=None
        for line in sys.stdin:
            command=json.loads(line)
            kind=command['type']
            def send(name,**fields):
                print(json.dumps(dict(type=name,requestId=command['requestId'],**fields)),flush=True)
            if kind=='hello':
                send('hello.ack',protocolVersion=6,capabilities=sibling+([cap] if \(hello ? "True" : "False") else [])); continue
            if kind=='connect':
                send('connect.result',sessionId='owner',engine='mariadb',connected=True,transactionStatus='idle',capabilities=sibling+([cap] if \(owner ? "True" : "False") else [])); continue
            if kind=='shutdown':
                send('shutdown.ack'); break
            wire=dict(sessionId=command['sessionId'],queryId=command['queryId'])
            send('query.started',**wire)
            request=command['structure']
            bad='\(bad)'
            if kind=='structure.load':
                observed=dict(column)
                if \(unsolicited ? "True" : "False") or request.get(marker):
                    if charset:
                        observed['mariaDBCharset']='utf8mb4'
                    else:
                        observed['mariaDBIntegerNarrowingDefinition']=definition
                body=dict(baseline=dict(baseline,columns=[observed]))
            elif kind=='structure.preview':
                q="`fixture`.`amounts`"
                sql='SET STATEMENT lock_wait_timeout=5 FOR\\nALTER TABLE '+q+' MODIFY COLUMN '+definition+', ALGORITHM=COPY, LOCK='+('NONE' if bad=='ddl' else 'EXCLUSIVE')+';'
                upper='2147483648' if bad=='range' else '2147483647'
                condition="NOT (BINARY HEX(`n`) <=> BINARY HEX(CONVERT(CONVERT(`n` USING latin1) USING "+('latin1' if bad=='range' else 'utf8mb4')+")))" if charset else "CAST(`n` AS DECIMAL(20,0)) NOT BETWEEN -2147483648 AND "+upper
                check='SET STATEMENT lock_wait_timeout=5, max_statement_time=30 FOR\\nSELECT CAST(COUNT(*) AS CHAR) FROM '+q+' WHERE '+condition+';'
                effect="This column changes character set and binary collation. Apply requires exact round-trip representability and verifies the resulting encoded bytes. Future writes use the target character set and may have different comparison and sort order." if charset else "Reviewed conversion."
                body=dict(plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=target,sql=[sql],risks=[],destructive=True,
                    consequences=[dict(kind='typeConversion',object='amounts.n',message=effect)],
                    validationChecks=[dict(id=check_id,summary='Representability',sql=check,risks=[])]))
            elif kind=='structure.validate':
                v=request['validation']
                report=dict(planId=v['planId'],digest=v['digest'],executionId=v['executionId'],state='completed',
                    checks=[dict(id=check_id,state='passed',invalidRows='0')])
                body=dict(validation=report)
            elif kind=='structure.apply':
                a=request['apply']
                after=dict(baseline,fingerprint='d'*64,columns=[dict(column,nativeType='varchar(40)' if charset else 'int(11)')])
                applied=dict(executionId=a['executionId'],planId=a['planId'],state='applied',steps=[dict(state='applied')],observed=after)
                body=dict(outcome=applied)
            elif kind=='structure.status':
                body=dict(outcome=dict(applied,executionId='substitute') if bad=='receipt' else applied,
                    validation=dict(report,executionId='substitute') if bad=='validation' else report)
            else:
                raise RuntimeError('unexpected fixture request')
            connected=kind not in ('structure.apply','structure.status')
            if connected:
                wire['transactionStatus']='idle'
            send(kind+'.result',**wire,connected=connected,structure=body)
        """])
    }

    private func connect(_ client: BackendClient, dedicated: Bool = true) async throws {
        try await client.start()
        var settings = ConnectionSettings(host: "fixture.invalid", port: 3306, database: target.schema, user: "fixture",
                                          password: "", sslMode: "disable", engine: .mariadb)
        settings.sessionPurpose = dedicated ? "structure" : nil
        _ = try await client.request(.connect(settings))
    }

    private func command(_ operation: String, _ request: StructureRequest, authorization: String? = nil) -> BackendCommand {
        .init(type: "structure." + operation, requestId: UUID().uuidString, sessionId: "owner", queryId: UUID().uuidString,
              authorization: authorization, structure: request)
    }

    @Test(arguments: [true, false], [true, false])
    func loadRequiresBothCapabilities(hello: Bool, owner: Bool) async throws {
        for charset in [false, true] {
            try await checkCapability(charset: charset, hello: hello, owner: owner)
        }
    }
    private func checkCapability(charset: Bool, hello: Bool, owner: Bool) async throws {
        let client = peer(charset: charset, hello: hello, owner: owner)
        try await connect(client)
        let load = command("load", loadRequest(charset: charset))
        if hello && owner {
            let reply = try await client.request(load)
            let baseline = try #require(reply.structure?.baseline)
            let candidates = charset ? baseline.mariaDBCharsetColumns : baseline.mariaDBIntegerNarrowingColumns
            #expect(candidates.map(\.name) == ["n"])
        } else {
            await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(load) }
        }
        _ = await client.shutdown()
    }

    @Test(arguments: [false, true])
    func evidenceRequiresOptInAndDedicatedOwner(charset: Bool) async throws {
        let legacy = peer(charset: charset, unsolicited: true)
        try await connect(legacy)
        await #expect(throws: BackendTransportError.self) {
            try await legacy.request(command("load", .init(target: target)))
        }
        _ = await legacy.shutdown()
        let generic = peer(charset: charset)
        try await connect(generic, dedicated: false)
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await generic.request(command("load", loadRequest(charset: charset)))
        }
        _ = await generic.shutdown()
    }

    @Test(arguments: ["ddl", "range"], [false, true])
    func previewMatchesExactCopyAndReadOnlyCheck(bad: String, charset: Bool) async throws {
        let client = peer(charset: charset, bad: bad)
        let draft = draft(charset: charset)
        try await connect(client)
        _ = try await client.request(command("load", loadRequest(charset: charset)))
        await #expect(throws: BackendTransportError.self) {
            try await client.request(command("preview", .init(baselineId: "baseline", draft: draft)))
        }
        _ = await client.shutdown()
    }

    @Test(arguments: ["", "receipt", "validation"], [false, true])
    func retainedStatusUsesTheOriginalExecutionAndValidation(bad: String, charset: Bool) async throws {
        let client = peer(charset: charset, bad: bad)
        let draft = draft(charset: charset)
        try await connect(client)
        _ = try await client.request(command("load", loadRequest(charset: charset)))
        var mixed = draft
        mixed.changes?.append(.init(name: "other", type: .init(kind: "integer")))
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(command("preview", .init(baselineId: "baseline", draft: mixed)))
        }
        let preview = try await client.request(command("preview", .init(baselineId: "baseline", draft: draft)))
        let plan = try #require(preview.structure?.plan)
        let requested = StructureApply(planId: plan.id, digest: plan.digest, executionId: "reviewed")
        let foreign = StructureApply(planId: plan.id, digest: String(repeating: "c", count: 64), executionId: "reviewed")
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(command("validate", .init(validation: foreign), authorization: "grant"))
        }
        let validation = try await client.request(command("validate", .init(validation: requested), authorization: "grant"))
        let apply = StructureApply(planId: plan.id, digest: plan.digest, executionId: "applied")
        let terminal = try await client.request(command("apply", .init(apply: apply), authorization: "grant"))
        #expect(terminal.connected == false && terminal.structure?.outcome?.observed?.columns.first?.nativeType == (charset ? "varchar(40)" : "int(11)"))
        if bad.isEmpty {
            let status = try await client.request(command("status", .init()))
            #expect(status.structure?.outcome == terminal.structure?.outcome)
            #expect(status.structure?.validation == validation.structure?.validation)
        } else {
            await #expect(throws: BackendTransportError.self) { try await client.request(command("status", .init())) }
        }
        _ = await client.shutdown()
    }

    @Test func sharedCharsetLoadMarkerRequiresAnExistingTable() throws {
        struct Fixture: Decodable { let valid: [BackendCommand]; let invalid: [String] }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: root.appendingPathComponent("protocol/fixtures/mariadb-charset-conversion-v1.json")))
        for request in fixture.valid {
            #expect(request.structure?.valid(for: request.type) == true && request.structure?.observeMariaDBCharset == true)
            #expect(try JSONDecoder().decode(BackendCommand.self, from: JSONEncoder().encode(request)) == request)
        }
        for raw in fixture.invalid {
            let data = Data(raw.utf8)
            var accepted = false
            do {
                _ = try GPUIProductBuildIdentity.optionalFromFrame(data, maximumFrameBytes: BackendProtocol.maxFrameBytes)
                let command = try JSONDecoder().decode(BackendCommand.self, from: data)
                accepted = command.structure?.valid(for: command.type) == true
            } catch {}
            #expect(!accepted)
        }
    }

    @Test func portableCharsetDraftRetainsIntentWithoutAuthority() throws {
        let value = StructureDraftDocument(engine: .mariadb, target: target, draft: draft(charset: true))
        let encoded = try StructureDraftStore.text(value)
        #expect(try JSONDecoder().decode(StructureDraftDocument.self, from: Data(encoded.utf8)) == value)
        #expect(!encoded.contains("observeMariaDBCharset") && !encoded.contains("planId") && value.draft.allowDestructive == nil)
        let older = encoded.replacingOccurrences(of: "\"formatVersion\" : 5", with: "\"formatVersion\" : 3")
        try #require(older != encoded)
        #expect(throws: (any Error).self) {
            _ = try JSONDecoder().decode(StructureDraftDocument.self, from: Data(older.utf8))
        }
    }
}
