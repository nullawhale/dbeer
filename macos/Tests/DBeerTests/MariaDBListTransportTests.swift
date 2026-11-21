import Foundation
import Testing
@testable import DBeer

@MainActor
struct MariaDBListTransportTests {
    private let target = StructureTarget(schema: "fixture", table: "sample", create: false)

    private func command(_ operation: String, _ physical: StructurePhysicalRequest) -> BackendCommand {
        .init(type: "structure.physical." + operation, requestId: UUID().uuidString, sessionId: "owner", queryId: UUID().uuidString,
              structure: .init(physical: physical))
    }

    private var draft: StructurePhysicalDraft {
        func group(_ name: String, _ values: [String]) -> StructurePhysicalPartitionDefinition {
            .init(name: name, bound: .init(kind: "list", values: values.map { [.init(kind: "integer", value: $0)] }))
        }
        return .init(version: 1, target: target, intent: .init(kind: structureMariaDBListCreateOperation,
             definitions: [group("p_neg", ["-7"]), group("p_main", ["0", "7"])], columns: ["id"]))
    }

    private func connect(_ fault: String) async throws -> BackendClient {
        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        fault='\(fault)'
        base='tableStructurePhysicalV1'
        list_cap='tableStructureMariaDBListV1'
        target=dict(schema='fixture',table='sample',create=False)
        obj=dict(target=target,identity='a'*64,kind='table',storageEngine='InnoDB',fingerprint='c'*64,definition='observed native declaration',
            columns=[dict(name='id',nativeType='bigint(20)',nullable=False)],
            indexes=[dict(name='PRIMARY',valid=True,ready=True,live=True)],partitions=[],limitations=[],mariaDBFiniteRangeColumn='id')
        for line in sys.stdin:
            command=json.loads(line)
            kind=command['type']
            def send(name,**fields):
                print(json.dumps(dict(type=name,requestId=command['requestId'],**fields)),flush=True)
            if kind=='hello':
                send('hello.ack',protocolVersion=6,capabilities=[base]+([] if fault=='hello' else [list_cap])); continue
            if kind=='connect':
                send('connect.result',sessionId='owner',engine='mariadb',connected=True,
                    transactionStatus='idle',capabilities=[base]+([] if fault=='owner' else [list_cap])); continue
            if kind=='shutdown':
                send('shutdown.ack'); break
            wire=dict(sessionId=command['sessionId'],queryId=command['queryId'])
            send('query.started',**wire)
            physical=command['structure']['physical']
            if kind=='structure.physical.inspect':
                body=dict(inspection=dict(version=1,engine='mariadb',serverVersion=101109,objects=[obj],operations=['onlineIndex','mariaDBListCreate']))
            elif kind=='structure.physical.preview':
                draft=physical['draft']
                member='8' if fault=='forged-key' else '7'
                sql='SET STATEMENT lock_wait_timeout=5 FOR\\nALTER TABLE `fixture`.`sample` ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY LIST (`id`) (PARTITION `p_neg` VALUES IN (-7), PARTITION `p_main` VALUES IN (0,'+member+'));'
                effect='Rebuilds the table into the reviewed LIST groups. Every existing and future key must belong to one reviewed group.'
                plan=dict(id='plan',digest='b'*64,draft=draft,engine='mariadb',serverVersion=101109,sql=[sql],objects=[obj],
                    prerequisites=[],risks=[],consequences=[dict(kind='partitionLayout',object='sample',message=effect)],
                    transactionMode='implicitCommit',locking="Apply holds the original owner's WRITE lock until exact row and dictionary verification finishes. Lock waits are bounded to five seconds.",destructive=True)
                body=dict(draft=draft,plan=plan)
            else:
                raise RuntimeError('unexpected test request')
            send(kind+'.result',**wire,connected=True,transactionStatus='idle',structure=dict(physical=body))
        """])
        try await client.start()
        var settings = ConnectionSettings(host: "fixture.invalid", port: 3306, database: target.schema, user: "fixture",
                                          password: "", sslMode: "disable", engine: .mariadb)
        settings.sessionPurpose = fault == "generic" ? nil : "structure"
        _ = try await client.request(.connect(settings))
        return client
    }

    @Test(arguments: ["hello", "owner", "generic", "unsolicited"])
    func requiresDedicatedNegotiationAndExplicitOptIn(_ fault: String) async throws {
        let client = try await connect(fault)
        if fault == "unsolicited" {
            await #expect(throws: BackendTransportError.self) {
                try await client.request(command("inspect", .init(target: target)))
            }
        } else {
            await #expect(throws: BackendRequestError.invalidCommand) {
                try await client.request(command("inspect", .init(mariaDBList: true, target: target)))
            }
        }
        _ = await client.shutdown()
    }

    @Test(arguments: ["", "forged-key"])
    func admitsOnlyExactReviewedLiteralSets(_ fault: String) async throws {
        let client = try await connect(fault)
        let preview = command("preview", .init(draft: draft))
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(preview) }
        let observed = try await client.request(command("inspect", .init(mariaDBList: true, target: target)))
        #expect(observed.structure?.physical?.inspection?.operations.contains(structureMariaDBListCreateOperation) == true)
        if fault == "forged-key" {
            await #expect(throws: BackendTransportError.self) { try await client.request(preview) }
        } else {
            let plan = try await client.request(preview).structure?.physical?.plan
            #expect(plan?.matchesMariaDBList == true)
        }
        _ = await client.shutdown()
    }

    @Test func sharedTypedContractAndIntentRoundTrip() throws {
        struct Fixture: Decodable { let legacy: BackendCommand; let valid: [BackendCommand]; let invalid: [String] }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/mariadb-list-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: data)
        #expect(fixture.legacy.structure?.physical?.mariaDBList == nil)
        for requested in fixture.valid {
            #expect(requested.structure?.valid(for: requested.type) == true)
            #expect(try JSONDecoder().decode(BackendCommand.self, from: JSONEncoder().encode(requested)) == requested)
        }
        for raw in fixture.invalid {
            var accepted = false
            do {
                let frame = Data(raw.utf8)
                _ = try GPUIProductBuildIdentity.optionalFromFrame(frame, maximumFrameBytes: BackendProtocol.maxFrameBytes)
                let decoded = try JSONDecoder().decode(BackendCommand.self, from: frame)
                accepted = decoded.structure?.valid(for: decoded.type) == true
            } catch {}
            #expect(!accepted)
        }
        let intent = PhysicalStructureIntentDocument(engine: .mariadb, draft: draft)
        let portable = try intent.encoded()
        #expect(try PhysicalStructureIntentDocument.decode(portable) == intent)
        #expect(!portable.contains("planId") && !portable.contains("mariaDBList\""))
    }
}
