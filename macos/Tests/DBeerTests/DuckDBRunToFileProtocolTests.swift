import Foundation
import Testing
@testable import DBeer

struct DuckDBRunToFileProtocolTests {
    @Test func sharedNewDestinationContract() throws {
        struct Fixture: Decodable {
            struct Entry: Decodable { let admitted: Bool; let export: ExportRequest }
            let capability: String
            let requests: [Entry]
        }
        let repository = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let path = repository.appendingPathComponent("protocol/fixtures/duckdb-run-to-file-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: path))
        #expect(fixture.capability == DuckDBRunToFileAdmission.capability && fixture.requests.count == 5)
        for entry in fixture.requests {
            #expect(DuckDBRunToFileAdmission.admits(entry.export) == entry.admitted)
        }
    }

    @Test(arguments: ["missing-owner", "missing-hello", "changed-path", "changed-count", "disconnected-receipt", "publication-unknown", "terminal-missing", "success"])
    func rejectsMissingNegotiationOrAlteredFinalEvidence(_ mode: String) async throws {
        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", #"""
        import json,sys
        mode=sys.argv[1]
        for line in sys.stdin:
            c=json.loads(line)
            r={'requestId':c['requestId']}
            if c['type']=='hello':
                caps=['duckdbReadOnlyV1','capturedExportV1','nativeResultValuesV1']
                if mode!='missing-hello': caps+=['duckdbRunToFileV1']
                r.update(type='hello.ack',protocolVersion=6,capabilities=caps)
            elif c['type']=='connect':
                caps=['duckdbReadOnlyV1','nativeResultValuesV1']
                if mode!='missing-owner': caps+=['duckdbRunToFileV1']
                r.update(type='connect.result',engine='duckdb',sessionId='owner',transactionStatus='idle',capabilities=caps)
                policy=c['connection']['policy']
            elif c['type']=='operation.assess':
                assert mode not in ('missing-owner','missing-hello')
                requested=c['operations'][0]
                assert requested['export']['destination']=={'exists':False,'size':0,'sha256':'','parentIdentity':'1:2'}
                r.update(type='operation.assessment',sessionId='owner',queryId=c['queryId'],
                    assessment={'policy':policy,'decision':'allow','authorization':'original','operations':[
                    {'kind':'read','statements':[{'start':0,'end':8,'kind':'read','reason':'read'}]}]})
            elif c['type']=='execute':
                assert c['authorization']=='original' and c['resultValues']=='nativeV1'
                r.update(sessionId='owner',queryId=c['queryId'])
                print(json.dumps(dict(r,type='query.started')),flush=True)
                if mode=='terminal-missing': sys.exit(0)
                if mode=='publication-unknown':
                    r.update(type='error',category='export',message='Publication could not be verified.',
                        sqlCompleted=True,exportPublication='unknown',transactionStatus='idle',connected=True,outcomeUnknown=False)
                else:
                    r.update(type='query.result',columns=[{'name':'x','index':0}],rows=[],nativeValues=[],rowCount=0,
                        displayedRowCount=0,truncated=False,commandTag='SELECT',transactionStatus='idle',durationMs=0,
                        exportPath='/synthetic/different.json' if mode=='changed-path' else c['export']['path'],
                        exportFormat='json',exportRowCount=1 if mode=='changed-count' else 0)
                    if mode=='disconnected-receipt':
                        r['connected']=False
            elif c['type']=='shutdown':
                r.update(type='shutdown.ack')
            else: sys.exit(42)
            print(json.dumps(r),flush=True)
            if c['type']=='shutdown': break
        """#, mode])
        try await client.start()
        let settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: "/synthetic/fixture.duckdb"))
        if mode == "missing-hello" {
            await #expect(throws: BackendTransportError(.invalidMessage)) { try await client.request(.connect(settings)) }
        } else {
            let connection = try await client.request(.connect(settings))
            let session = try #require(connection.sessionId)
            let export = ExportRequest(path: "/synthetic/empty.json", format: "json",
                destination: .init(exists: false, parentIdentity: "1:2", size: 0, sha256: ""))
            let assessment = BackendCommand.assess(sessionId: session,
                operations: [OperationRequest(type: "execute", sql: "SELECT 1", export: export)])
            if mode == "missing-owner" {
                #expect(!(await client.supportsDuckDBRunToFile(sessionId: session)))
                await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(assessment) }
            } else {
                let reviewed = try await client.request(assessment)
                var request = BackendCommand.runToFile(sessionId: session, sql: "SELECT 1", export: export)
                request.authorization = try #require(reviewed.assessment?.authorization)
                let original = request
                switch mode {
                case "changed-path", "changed-count", "disconnected-receipt":
                    await #expect(throws: BackendTransportError(.invalidMessage, outcomeUnknown: true)) {
                        try await client.request(original)
                    }
                case "publication-unknown":
                    do {
                        _ = try await client.request(original)
                        Issue.record("Unverified publication was reported as success.")
                    } catch let error as BackendRemoteError {
                        #expect(error.reply.exportPublication == "unknown" && error.reply.sqlCompleted == true)
                    }
                case "terminal-missing":
                    do {
                        _ = try await client.request(original)
                        Issue.record("Missing final response was reported as success.")
                    } catch let error as BackendTransportError {
                        #expect(error.outcomeUnknown)
                    }
                default:
                    let reply = try await client.request(original)
                    #expect(reply.exportPath == export.path && reply.exportFormat == "json" && reply.exportRowCount == 0)
                }
            }
        }
        _ = await client.shutdown()
    }
}
