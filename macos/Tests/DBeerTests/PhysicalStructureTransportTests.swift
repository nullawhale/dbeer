import Foundation
import Testing
@testable import DBeer

/// Private framed Python peers only. No credentials, real databases, native
/// presenters, views, windows, preferences or application activation.
struct PhysicalStructureTransportTests {
    private func client(hello: Bool = true, owner: Bool = true, malformedApply: Bool = false, statusIdentity: String = "normal", rangeTail: (hello: Bool, owner: Bool)? = nil, disconnectRangeTailApply: Bool = false, dropRangeTail: Bool = false, extraneousStructure: Bool = false) -> BackendClient {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let fixture = root.appendingPathComponent("protocol/fixtures/table-structure-physical-v1.json")
        return BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        cap='tableStructurePhysicalV1';serial=0;status_identity='\(statusIdentity)'
        hello=\(hello ? "True" : "False");owner=\(owner ? "True" : "False");malformed=\(malformedApply ? "True" : "False")
        range_cap='\(dropRangeTail ? "tableStructureMariaDBRangeTailDropV1" : "tableStructureMariaDBRangeTailV1")';engine='\(rangeTail == nil ? "postgresql" : "mariadb")'
        range_hello=\(rangeTail?.hello == true ? "True" : "False");range_owner=\(rangeTail?.owner == true ? "True" : "False")
        fixture=json.load(open(sys.argv[1]))
        plan=next(x['structure']['physical']['plan'] for x in fixture['validReplies'] if x['type']=='structure.physical.preview.result')
        range_loss=\(disconnectRangeTailApply ? "True" : "False");retained=None
        if range_loss:
            operation='\(dropRangeTail ? "mariaDBRangeTailDrop" : "mariaDBRangeTailAppend")'
            range_plan=next(x['structure']['physical']['plan'] for x in fixture['validReplies'] if x['type']=='structure.physical.preview.result' and x['structure']['physical']['plan']['draft']['intent']['kind']==operation)
        def send(v): print(json.dumps(v),flush=True)
        for line in sys.stdin:
            c=json.loads(line);typ=c['type'];base=dict(requestId=c['requestId'])
            if typ=='hello':send(dict(base,type='hello.ack',protocolVersion=6,capabilities=([cap] if hello else [])+([range_cap] if range_hello else [])));continue
            if typ=='shutdown':send(dict(base,type='shutdown.ack'));break
            if typ=='connect':
                serial+=1;send(dict(base,type='connect.result',sessionId='owner-'+str(serial),engine=engine,transactionStatus='idle',connected=True,capabilities=([cap] if owner and serial==1 else [])+([range_cap] if range_owner and serial==1 else [])));continue
            base['sessionId']=c['sessionId']
            if typ=='disconnect':send(dict(base,type='disconnect.ack'));continue
            base['queryId']=c['queryId']
            if typ!='structure.physical.status':send(dict(base,type='query.started'))
            if range_loss and typ=='structure.physical.preview':
                structure=dict(physical=dict(draft=range_plan['draft'],plan=range_plan))
                if \(extraneousStructure ? "True" : "False"):
                    structure['baseline']=dict(id='extra',engine='mariadb',target=range_plan['draft']['target'],fingerprint='a'*64,columns=[],limitations=[])
                send(dict(base,type=typ+'.result',transactionStatus='idle',connected=True,structure=structure));continue
            if range_loss and typ=='structure.physical.apply':
                apply=c['structure']['physical']['apply']
                outcome=dict(executionId=apply['executionId'],planId=apply['planId'],state='outcomeUnknown',phase='finished',steps=[dict(state='unknown')],reconciled=False)
                retained=dict(draft=range_plan['draft'],outcome=outcome)
                send(dict(base,type=typ+'.result',connected=False,structure=dict(physical=retained)));continue
            if range_loss and typ=='structure.physical.status' and retained:
                send(dict(base,type=typ+'.result',connected=False,structure=dict(physical=retained)));continue
            if typ=='structure.physical.apply' and malformed:
                apply=c['structure']['physical']['apply']
                outcome=dict(executionId='wrong-execution',planId=apply['planId'],state='applied',phase='finished',steps=[dict(state='applied')],reconciled=True)
                send(dict(base,type=typ+'.result',transactionStatus='idle',connected=True,structure=dict(physical=dict(draft=plan['draft'],outcome=outcome))));continue
            if typ not in ['structure.physical.status','structure.physical.close']:
                send(dict(base,type='error',category='syntheticUnexpectedCommand',message='Unexpected command reached peer',connected=True,outcomeUnknown=False,sqlNotExecuted=True));continue
            if typ=='structure.physical.status' and status_identity!='normal':
                if status_identity=='request':base.pop('requestId')
                elif status_identity=='session':base['sessionId']='different-owner'
                else:base['queryId']='different-query'
            send(dict(base,type=typ+'.result',connected=False,structure=dict(physical={})))
        """, fixture.path])
    }
    private var settings: ConnectionSettings { .init(host: "synthetic.invalid", port: 5432, database: "synthetic", user: "synthetic", password: "", sslMode: "disable") }
    private func command(_ operation: String, owner: String = "owner-1", payload: StructurePhysicalRequest = .init()) -> BackendCommand {
        .init(type: "structure.physical." + operation, requestId: UUID().uuidString, sessionId: owner, queryId: UUID().uuidString, structure: .init(physical: payload))
    }
    @Test(arguments: [(false, true), (true, false)])
    func bothHelperAndOriginalLogicalOwnerMustAdvertisePhysicalCapability(_ capabilities: (Bool, Bool)) async throws {
        let client = client(hello: capabilities.0, owner: capabilities.1)
        try await client.start(); _ = try await client.request(.connect(settings))
        do { _ = try await client.request(command("status")); Issue.record("Physical request without paired capability was sent.") }
        catch { #expect(error as? BackendRequestError == .invalidCommand) }
        let shutdown = await client.shutdown(); #expect(shutdown.acknowledged && !shutdown.forced)
    }
    @Test(arguments: [(false, true), (true, false), (true, true)])
    func mariaDBRangeTailRequiresSpecificHelloAndOwnerCapability(_ caps: (Bool, Bool)) async throws {
        let client = client(rangeTail: caps)
        var native = settings
        native.engine = .mariadb
        try await client.start()
        _ = try await client.request(.connect(native))
        let target = StructureTarget(schema: "fixture", table: "ranges", create: false)
        let inspect = command("inspect", payload: .init(mariaDBRangeTail: true, target: target))
        do {
            _ = try await client.request(inspect)
            Issue.record("Synthetic RANGE inspection unexpectedly succeeded.")
        } catch {
            if caps.0 && caps.1 { #expect((error as? BackendRemoteError)?.reply.category == "syntheticUnexpectedCommand") }
            else { #expect(error as? BackendRequestError == .invalidCommand) }
        }
        let shutdown = await client.shutdown()
        #expect(shutdown.acknowledged && !shutdown.forced)
    }

    @Test func disconnectedMariaDBRangeTailPreservesStructuredApplyAndStatus() async throws {
        let client = client(rangeTail: (true, true), disconnectRangeTailApply: true)
        var native = settings
        native.engine = .mariadb
        try await client.start()
        _ = try await client.request(.connect(native))
        let target = StructureTarget(schema: "app", table: "ranges", create: false)
        let draft = StructurePhysicalDraft(version: 1, target: target, intent: .init(kind: structureMariaDBRangeTailOperation, definitions: [
            .init(name: "p_tail", bound: .init(kind: "range", to: [.init(kind: "integer", value: "30")]))
        ]))
        let preview = try await client.request(command("preview", payload: .init(draft: draft)))
        let plan = try #require(preview.structure?.physical?.plan)
        let apply = StructureApply(planId: plan.id, digest: plan.digest, executionId: "native-range-tail")
        let request = command("apply", payload: .init(apply: apply))
        let terminal = try await client.request(request)
        let retained = try #require(terminal.structure?.physical?.outcome)
        #expect(terminal.connected == false && terminal.structure?.physical?.draft == draft)
        #expect(retained.state == "outcomeUnknown" && retained.executionId == apply.executionId && retained.steps.map(\.state) == ["unknown"])
        let status = try await client.request(command("status"))
        #expect(status.connected == false && status.structure?.physical?.draft == draft && status.structure?.physical?.outcome == retained)
        do {
            _ = try await client.request(command("apply", payload: .init(apply: apply)))
            Issue.record("Retired MariaDB owner allowed another ALTER request.")
        } catch { #expect(error as? BackendRequestError == .invalidCommand) }
        let shutdown = await client.shutdown()
        #expect(shutdown.acknowledged && !shutdown.forced)
    }

    @Test(arguments: [(false, true), (true, false), (true, true)])
    func mariaDBRangeTailDropRequiresItsOwnHelloAndOriginalOwner(_ caps: (Bool, Bool)) async throws {
        let client = client(rangeTail: caps, dropRangeTail: true)
        var native = settings
        native.engine = .mariadb
        try await client.start()
        _ = try await client.request(.connect(native))
        let target = StructureTarget(schema: "app", table: "ranges", create: false)
        #expect(await client.supportsMariaDBRangeTailDrop(sessionId: "owner-1") == (caps.0 && caps.1))
        let drop = command("inspect", payload: .init(mariaDBRangeTailDrop: true, target: target))
        do {
            _ = try await client.request(drop)
            Issue.record("Synthetic DROP inspection unexpectedly succeeded.")
        } catch {
            if caps.0 && caps.1 { #expect((error as? BackendRemoteError)?.reply.category == "syntheticUnexpectedCommand") }
            else { #expect(error as? BackendRequestError == .invalidCommand) }
        }
        let append = command("inspect", payload: .init(mariaDBRangeTail: true, target: target))
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(append) }
        _ = await client.shutdown()
    }

    @Test func disconnectedRangeTailDropKeepsOriginalUnknownReceiptAndRejectsReplay() async throws {
        let client = client(rangeTail: (true, true), disconnectRangeTailApply: true, dropRangeTail: true)
        var native = settings
        native.engine = .mariadb
        try await client.start()
        _ = try await client.request(.connect(native))
        let target = StructureTarget(schema: "app", table: "ranges", create: false)
        let draft = StructurePhysicalDraft(version: 1, target: target, intent: .init(kind: structureMariaDBRangeTailDropOperation, partitions: ["p_high"]))
        let preview = try await client.request(command("preview", payload: .init(draft: draft)))
        let plan = try #require(preview.structure?.physical?.plan)
        let apply = StructureApply(planId: plan.id, digest: plan.digest, executionId: "native-range-drop")
        let terminal = try await client.request(command("apply", payload: .init(apply: apply)))
        let retained = try #require(terminal.structure?.physical?.outcome)
        #expect(terminal.connected == false && retained.steps.map(\.state) == ["unknown"])
        #expect(await client.supportsMariaDBRangeTailDrop(sessionId: "owner-1") == false)
        #expect(await client.supportsMariaDBRangeTailDrop(sessionId: "owner-1", retainedStatus: true))
        let status = try await client.request(command("status"))
        #expect(status.structure?.physical?.draft == draft && status.structure?.physical?.outcome == retained)
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(command("apply", payload: .init(apply: apply))) }
        _ = await client.shutdown()
    }

    @Test func scopedRangeTailDropStillRejectsExtraOuterStructurePayloads() async throws {
        let client = client(rangeTail: (true, true), disconnectRangeTailApply: true, dropRangeTail: true, extraneousStructure: true)
        var native = settings
        native.engine = .mariadb
        try await client.start()
        _ = try await client.request(.connect(native))
        let target = StructureTarget(schema: "app", table: "ranges", create: false)
        let draft = StructurePhysicalDraft(version: 1, target: target, intent: .init(kind: structureMariaDBRangeTailDropOperation, partitions: ["p_high"]))
        await #expect(throws: BackendTransportError.self) { try await client.request(command("preview", payload: .init(draft: draft))) }
        _ = await client.shutdown()
    }

    @Test func disconnectedPhysicalOwnerRetainsOnlyLocalStatusAndClose() async throws {
        let client = client()
        try await client.start(); _ = try await client.request(.connect(settings))
        let first = try await client.request(command("status"))
        #expect(first.connected == false && first.structure?.physical != nil)
        _ = try await client.request(command("status"))
        let apply = StructureApply(planId: "plan", digest: String(repeating: "a", count: 64), executionId: "execution")
        let target = StructureTarget(schema: "app", table: "p", create: false)
        let draft = StructurePhysicalDraft(version: 1, target: target, intent: .init(kind: "concurrentIndex", index: .init(action: "drop", name: "index")))
        for payload in [("apply", StructurePhysicalRequest(apply: apply)), ("preview", .init(draft: draft)), ("inspect", .init(target: target)), ("reconcile", .init())] {
            do { _ = try await client.request(command(payload.0, payload: payload.1)); Issue.record("Retired owner admitted active physical work.") }
            catch { #expect(error as? BackendRequestError == .invalidCommand) }
        }
        do { _ = try await client.request(.assess(sessionId: "owner-1", operations: [.init(type: "structure.physical.apply", structure: apply)])); Issue.record("Retired owner admitted assessment.") }
        catch { #expect(error as? BackendRequestError == .invalidCommand) }
        _ = try await client.request(.connect(settings))
        do { _ = try await client.request(command("status", owner: "owner-2")); Issue.record("New owner inherited old physical capability.") }
        catch { #expect(error as? BackendRequestError == .invalidCommand) }
        _ = try await client.request(command("close")); _ = try await client.request(command("status"))
        _ = try await client.request(.disconnect(sessionId: "owner-1"))
        do { _ = try await client.request(command("status")); Issue.record("Positively disconnected owner kept status admission.") }
        catch { #expect(error as? BackendRequestError == .invalidCommand) }
        let shutdown = await client.shutdown(); #expect(shutdown.acknowledged && !shutdown.forced)
    }
    @Test(arguments: ["request", "session", "query"])
    func retainedStatusWithoutStartedStillRequiresEveryOriginalIdentifier(_ identity: String) async throws {
        let client = client(statusIdentity: identity)
        try await client.start(); _ = try await client.request(.connect(settings))
        do { _ = try await client.request(command("status")); Issue.record("Mismatched retained status identity was accepted.") }
        catch let failure as BackendTransportError { #expect(failure.code == .invalidMessage && !failure.outcomeUnknown) }
        _ = await client.shutdown()
    }
    @Test func wrongExecutionTerminalFailsClosedWithPossibleApplyOutcome() async throws {
        let client = client(malformedApply: true)
        try await client.start(); _ = try await client.request(.connect(settings))
        let apply = StructureApply(planId: "plan", digest: String(repeating: "a", count: 64), executionId: "exact-execution")
        do { _ = try await client.request(command("apply", payload: .init(apply: apply))); Issue.record("Wrong execution ID was accepted.") }
        catch let failure as BackendTransportError { #expect(failure.code == .invalidMessage && failure.outcomeUnknown) }
        _ = await client.shutdown()
    }
}
