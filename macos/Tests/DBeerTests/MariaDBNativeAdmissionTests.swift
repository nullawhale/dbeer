import Foundation
import Testing
@testable import DBeer

/// Pure values and private framed Python peers only; no databases, stores or native UI.
struct MariaDBNativeAdmissionTests {
    private var target: StructureTarget { .init(schema: "fixture", table: "owned", create: false) }
    private func numericDraft(scale: Int, change: Bool = false) -> StructureDraft {
        let type = StructureDataType(kind: "numeric", precision: 65, scale: scale)
        return change
            ? .init(columns: [], changes: [.init(name: "amount", type: type)])
            : .init(columns: [.init(name: "amount", type: type, nullable: true, default: .init(kind: "none"))])
    }
    private func physicalDraft(engine: String = "InnoDB", algorithm: String = "INPLACE") -> StructurePhysicalDraft {
        .init(version: 1, target: target, intent: .init(kind: "storageEngine", engine: engine, algorithm: algorithm, lock: "SHARED"))
    }
    private func preview(session: String, draft: StructureDraft) -> BackendCommand {
        .init(type: "structure.preview", requestId: UUID().uuidString, sessionId: session, queryId: UUID().uuidString,
              structure: .init(baselineId: "baseline", draft: draft))
    }
    private func physical(_ operation: String, session: String, draft: StructurePhysicalDraft? = nil) -> BackendCommand {
        .init(type: "structure.physical." + operation, requestId: UUID().uuidString, sessionId: session, queryId: UUID().uuidString,
              structure: .init(physical: .init(draft: draft)))
    }
    private func settings(_ engine: DatabaseEngine) -> ConnectionSettings {
        .init(host: "synthetic.invalid", port: engine.defaultPort, database: "synthetic", user: "synthetic", password: "",
              sslMode: "disable", engine: engine, sqlite: engine == .sqlite ? .init(path: "/synthetic/unused.sqlite") : nil)
    }
    private func client(baselineScale: Int = 30, mariaDBGeneratedColumns: Bool = false, mariaDBAutoIncrementCreate: Bool = false,
                        mariaDBDropColumn: Bool = false, rangeSupport: (helper: Bool, owner: Bool, broad: Bool)? = nil,
                        explicitCreate: (hello: Bool, owner: Bool)? = nil) -> BackendClient {
        BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        cap='tableStructurePhysicalV1';owners={};serial=0;scale=int(sys.argv[1])
        virtual=sys.argv[2]=='1';virtual_cap='tableStructureMariaDBGeneratedColumnsV1'
        identity=sys.argv[3]=='1';identity_cap='tableStructureMariaDBAutoIncrementCreateV1'
        drop=sys.argv[4]=='1';drop_cap='tableStructureMariaDBDropColumnV1'
        send_range,range_helper,range_owner,broader,create_hello,create_owner=[v=='1' for v in sys.argv[5:]]
        create_cap='tableStructureMariaDBExplicitCreateEngineV1'
        range_cap='tableStructureMariaDBRangeAppendV1'
        operations=['renameTable','renameColumn','addColumn','dropColumn','default','nullable','type','index','key','foreignKey','generation','reconstruction','hierarchy']
        def send(v): print(json.dumps(v),flush=True)
        for line in sys.stdin:
            c=json.loads(line);typ=c['type'];base=dict(requestId=c['requestId'])
            if typ=='hello':send(dict(base,type='hello.ack',protocolVersion=6,capabilities=[cap]+([range_cap] if range_helper else [])+([create_cap] if create_hello else [])));continue
            if typ=='shutdown':send(dict(base,type='shutdown.ack'));break
            if typ=='connect':
                serial+=1;session='owner-'+str(serial);engine=c['connection']['engine'];owners[session]=engine
                caps=[cap] if engine!='sqlite' else []
                if virtual and engine=='mariadb' and serial==1:caps.append(virtual_cap)
                if identity and engine=='mariadb' and serial==1:caps.append(identity_cap)
                if drop and engine=='mariadb' and serial==1:caps.append(drop_cap)
                if range_owner and engine=='mariadb' and serial==1:caps.append(range_cap)
                if create_owner and engine=='mariadb' and serial==1:caps.append(create_cap)
                send(dict(base,type='connect.result',sessionId=session,engine=engine,transactionStatus='idle',connected=True,capabilities=caps));continue
            base['sessionId']=c['sessionId']
            if typ=='disconnect':send(dict(base,type='disconnect.ack'));continue
            base['queryId']=c['queryId']
            if typ!='structure.physical.status':send(dict(base,type='query.started'))
            if typ in ['structure.physical.status','structure.physical.close']:
                send(dict(base,type=typ+'.result',connected=False,structure=dict(physical={})));continue
            if typ=='structure.load':
                column=dict(name='amount',nativeType='numeric(65,'+str(scale)+')',nullable=True,editableType=dict(kind='numeric',precision=65,scale=scale))
                baseline=dict(id='baseline',target=c['structure']['target'],engine=owners[c['sessionId']],fingerprint='a'*64,columns=[] if c['structure']['target']['create'] else [column],limitations=[])
                if send_range:
                    baseline['dependencyProof']=True
                    baseline['advanced']=dict(kinds=['mariaDBPartitions'],scope='operation',familyCount=1,nontransactional=False,
                        operations=[dict(kind=op,available=(op=='addColumn' or broader and op=='index'),reason='fixture') for op in operations],
                        relations=[dict(target=baseline['target'],kind='partitionedTable',persistence='permanent',partitionMember=False,
                            storageEngine='InnoDB',parents=[],rowSecurity=False,forceRowSecurity=False,policies=[])])
                send(dict(base,type=typ+'.result',connected=True,transactionStatus='idle',structure=dict(baseline=baseline)));continue
            send(dict(base,type='error',category='syntheticPreviewReached',message='Typed preview reached private peer',connected=True,outcomeUnknown=False,sqlNotExecuted=True))
        """, String(baselineScale), mariaDBGeneratedColumns ? "1" : "0", mariaDBAutoIncrementCreate ? "1" : "0", mariaDBDropColumn ? "1" : "0"] +
            [rangeSupport != nil, rangeSupport?.helper == true, rangeSupport?.owner == true, rangeSupport?.broad == true, explicitCreate?.hello == true, explicitCreate?.owner == true].map { $0 ? "1" : "0" })
    }
    private func expectPreview(_ client: BackendClient, _ command: BackendCommand, admitted: Bool) async throws {
        if admitted {
            do { _ = try await client.request(command); Issue.record("Private preview peer did not report its admission marker.") }
            catch let error as BackendRemoteError {
                #expect(error.reply.category == "syntheticPreviewReached" && error.reply.sqlNotExecuted == true)
            }
        } else {
            do { _ = try await client.request(command); Issue.record("Foreign or unknown owner admitted MariaDB structure syntax.") }
            catch { #expect(error as? BackendRequestError == .invalidCommand) }
        }
    }

    @Test(arguments: [(true, true, false), (false, true, false), (true, false, false), (true, true, true)])
    func mariaDBRangeAppendRequiresBothCapabilitiesAndExactShape(flags: (Bool, Bool, Bool)) async throws {
        let client = client(rangeSupport: (flags.0, flags.1, flags.2))
        do {
            try await client.start()
            let session = try #require(await client.request(.connect(settings(.mariadb))).sessionId)
            let command = BackendCommand(type: "structure.load", requestId: UUID().uuidString, sessionId: session,
                queryId: UUID().uuidString, structure: .init(target: target))
            let supported = flags.0 && flags.1 && !flags.2
            do {
                let reply = try await client.request(command)
                #expect(supported && reply.structure?.baseline?.admitsMariaDBRangeAppend == true)
                if supported {
                    let wrong = numericDraft(scale: 20)
                    try await expectPreview(client, preview(session: session, draft: wrong), admitted: false)
                    let column = StructureColumn(name: "added", type: .init(kind: "integer"), nullable: true, default: .init(kind: "none"))
                    try await expectPreview(client, preview(session: session, draft: .init(columns: [column])), admitted: true)
                }
            } catch {
                #expect(!supported && error is BackendTransportError)
            }
            _ = await client.shutdown()
        } catch { _ = await client.shutdown(); throw error }
    }

    @Test(arguments: [(true, true), (false, true), (true, false)])
    func explicitMariaDBCreateRequiresBothCapabilitiesAndAbsentTarget(flags: (Bool, Bool)) async throws {
        let client = client(explicitCreate: flags)
        do {
            try await client.start()
            let session = try #require(await client.request(.connect(settings(.mariadb))).sessionId)
            let draft = StructureDraft(columns: [.init(name: "n", type: .init(kind: "integer"), nullable: true, default: .init(kind: "none"))],
                authoringVersion: 2, mariaDBCreateEngine: "Aria")
            func load(_ target: StructureTarget) async throws {
                _ = try await client.request(.init(type: "structure.load", requestId: UUID().uuidString, sessionId: session,
                    queryId: UUID().uuidString, structure: .init(target: target)))
            }
            try await load(target)
            try await expectPreview(client, preview(session: session, draft: draft), admitted: false)
            try await load(.init(schema: target.schema, table: target.table, create: true))
            try await expectPreview(client, preview(session: session, draft: draft), admitted: flags.0 && flags.1)
            var unsafe = draft
            unsafe.columns[0].default = .init(kind: "numeric", value: "1")
            try await expectPreview(client, preview(session: session, draft: unsafe), admitted: false)
            #expect(await client.shutdown().acknowledged)
        } catch { _ = await client.shutdown(); throw error }
    }

    @Test func explicitMariaDBCreatePortableIntentAndExactPlan() throws {
        let created = StructureTarget(schema: "fixture", table: "quoted`table", create: true)
        let draft = StructureDraft(columns: [
            .init(name: "z", type: .init(kind: "integer"), nullable: false, default: .init(kind: "none")),
            .init(name: "a`b", type: .init(kind: "bigint"), nullable: true, default: .init(kind: "none"))
        ], authoringVersion: 2, mariaDBCreateEngine: "MyISAM")
        let document = StructureDraftDocument(engine: .mariadb, target: created, draft: draft)
        let text = try StructureDraftStore.text(document)
        #expect(try JSONDecoder().decode(StructureDraftDocument.self, from: Data(text.utf8)) == document)
        #expect(throws: (any Error).self) {
            try JSONDecoder().decode(StructureDraftDocument.self, from: Data(text.replacingOccurrences(of: "\"formatVersion\" : 6", with: "\"formatVersion\" : 5").utf8))
        }
        let plan = StructurePlan(id: "plan", baselineId: "baseline", digest: String(repeating: "a", count: 64), target: created,
            sql: ["SET STATEMENT lock_wait_timeout=5 FOR\nCREATE TABLE `fixture`.`quoted``table` (`z` INT NOT NULL, `a``b` BIGINT) ENGINE=MyISAM ROW_FORMAT=FIXED;"],
            risks: [], destructive: true, consequences: [.init(kind: "storageEngine", object: "MyISAM", message: "Reviewed storage kind.")])
        #expect(plan.matchesMariaDBExplicitCreate(draft, target: created))
        var substituted = plan
        substituted.sql[0] = plan.sql[0].replacingOccurrences(of: "ENGINE=MyISAM", with: "ENGINE=InnoDB")
        #expect(!substituted.matchesMariaDBExplicitCreate(draft, target: created))
    }

    @Test(arguments: [DatabaseEngine.postgresql, .mysql, .mariadb, .sqlite])
    func observedNumericScaleUsesTheBaselineEngine(_ engine: DatabaseEngine) throws {
        for scale in [30, 31, 38, 39] {
            let baseline = StructureBaseline(id: "baseline", target: target, engine: engine.rawValue,
                fingerprint: String(repeating: "a", count: 64),
                columns: [.init(name: "amount", nativeType: "numeric", nullable: true, editableType: .init(kind: "numeric", precision: 65, scale: scale))], limitations: [])
            let expected = scale <= (engine == .mariadb ? 38 : 30)
            #expect(baseline.valid == expected)
            let decoded = try JSONDecoder().decode(StructureBaseline.self, from: JSONEncoder().encode(baseline))
            #expect(decoded.valid == expected && decoded == baseline)
        }
    }

    @Test func unknownOwnersRetainOnlyThePreviousSyntaxBounds() {
        for change in [false, true] {
            #expect(numericDraft(scale: 30, change: change).valid(for: nil))
            #expect(!numericDraft(scale: 31, change: change).valid(for: nil))
            #expect(!numericDraft(scale: 38, change: change).valid(for: nil))
        }
        #expect(physicalDraft().valid(for: nil))
        #expect(!physicalDraft(algorithm: "NOCOPY").valid(for: nil))
        #expect(!physicalDraft(engine: "Aria").valid(for: nil))
    }

    @Test(arguments: [DatabaseEngine.postgresql, .mysql, .mariadb, .sqlite])
    func directNumericPreviewRequiresTheExactLiveMariaDBOwner(_ engine: DatabaseEngine) async throws {
        let client = client()
        do {
            try await client.start()
            _ = try await client.request(.connect(settings(engine == .mariadb ? .mysql : .mariadb)))
            let session = try #require(await client.request(.connect(settings(engine))).sessionId)
            for change in [false, true] {
                for scale in [30, 31, 38, 39] {
                    try await expectPreview(client, preview(session: session, draft: numericDraft(scale: scale, change: change)),
                        admitted: scale <= (engine == .mariadb ? 38 : 30))
                }
            }
            #expect(await client.shutdown().acknowledged)
        } catch { _ = await client.shutdown(); throw error }
    }

    @Test func directUnknownOwnerPreservesLegacyNumericPreview() async throws {
        let client = client()
        do {
            try await client.start()
            for otherOwnerExists in [false, true] {
                if otherOwnerExists { _ = try await client.request(.connect(settings(.mariadb))) }
                for change in [false, true] {
                    for scale in [30, 31, 38] {
                        try await expectPreview(client, preview(session: "unrecorded-owner", draft: numericDraft(scale: scale, change: change)), admitted: scale == 30)
                    }
                }
                try await expectPreview(client, physical("preview", session: "unrecorded-owner", draft: physicalDraft(engine: "Aria", algorithm: "NOCOPY")), admitted: false)
            }
            #expect(await client.shutdown().acknowledged)
        } catch { _ = await client.shutdown(); throw error }
    }

    @Test(arguments: [true, false])
    func mariaDBGeneratedColumnsRequireTheirOwnLiveCapability(_ supported: Bool) async throws {
        let client = client(mariaDBGeneratedColumns: supported)
        do {
            try await client.start()
            let session = try #require(await client.request(.connect(settings(.mariadb))).sessionId)
            let otherSession = try #require(await client.request(.connect(settings(.mariadb))).sessionId)
            let column = StructureColumn(name: "total", type: .init(kind: "integer"), nullable: true, default: .init(kind: "none"),
                                         generated: .init(storage: "virtual", expression: "1 + 2"))
            let draft = StructureDraft(columns: [column], authoringVersion: 2)
            try await expectPreview(client, preview(session: session, draft: draft), admitted: supported)
            try await expectPreview(client, preview(session: otherSession, draft: draft), admitted: false)
            var stored = draft
            stored.columns[0].generated?.storage = "stored"
            try await expectPreview(client, preview(session: session, draft: stored), admitted: supported)
            #expect(!stored.mariaDBColumnAuthoringPermitted(generatedColumnsSupported: supported, allowStoredGeneration: false, autoIncrementCreateSupported: false))
            let existing = StructureDraft(columns: [], changes: [.init(name: "total", generated: column.generated)], authoringVersion: 2)
            try await expectPreview(client, preview(session: session, draft: existing), admitted: false)
            #expect(await client.shutdown().acknowledged)
        } catch { _ = await client.shutdown(); throw error }
    }

    @Test(arguments: [true, false])
    func mariaDBColumnDropCapabilityAdmitsOnlyOneIndependentDrop(_ supported: Bool) async throws {
        let client = client(mariaDBDropColumn: supported)
        do {
            try await client.start()
            let session = try #require(await client.request(.connect(settings(.mariadb))).sessionId)
            let other = try #require(await client.request(.connect(settings(.mariadb))).sessionId)
            let exact = StructureDraft(columns: [], changes: [.init(name: "unused", drop: true)], allowDestructive: true, authoringVersion: 4)
            try await expectPreview(client, preview(session: session, draft: exact), admitted: supported)
            try await expectPreview(client, preview(session: other, draft: exact), admitted: false)
            var mixed = exact
            mixed.changes?.append(.init(name: "other", drop: true))
            var unselected = exact
            unselected.allowDestructive = nil
            let table = StructureDraft(columns: [], allowDestructive: true, authoringVersion: 4, dropTable: true)
            let conversion = StructureDraft(columns: [], changes: [.init(name: "unused", type: .init(kind: "text"))], allowDestructive: true, authoringVersion: 4)
            for draft in [mixed, unselected, table, conversion] {
                try await expectPreview(client, preview(session: session, draft: draft), admitted: false)
            }
            #expect(await client.shutdown().acknowledged)
        } catch { _ = await client.shutdown(); throw error }
    }

    @Test func mariaDBColumnDropReplyCannotSubstituteTheDropTargetOrAddValidation() {
        let draft = StructureDraft(columns: [], changes: [.init(name: "quoted`name", drop: true)], allowDestructive: true, authoringVersion: 4)
        let exact = StructurePlan(id: "plan", baselineId: "baseline", digest: String(repeating: "0", count: 64), target: target,
            sql: ["SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE `fixture`.`owned` DROP COLUMN `quoted``name`, ALGORITHM=INSTANT, LOCK=NONE;"],
            risks: [], destructive: true, consequences: [.init(kind: "dataLoss", object: "owned.quoted`name", message: "Explicit removal.")])
        #expect(exact.matchesMariaDBColumnDrop(draft))
        var otherSQL = exact
        otherSQL.sql[0] = "DROP TABLE `fixture`.`owned`;"
        #expect(!otherSQL.matchesMariaDBColumnDrop(draft))
        var validation = exact
        validation.validationChecks = [.init(id: "synthetic", summary: "Unrelated check", risks: [], unavailableReason: "Unavailable.")]
        #expect(!validation.matchesMariaDBColumnDrop(draft))
        var otherColumn = draft
        otherColumn.changes?[0].name = "other"
        #expect(!exact.matchesMariaDBColumnDrop(otherColumn))
    }

    @Test(arguments: [true, false])
    func mariaDBCreateIdentityRequiresItsOwnCapabilityAndExplicitKey(_ supported: Bool) async throws {
        let client = client(mariaDBGeneratedColumns: true, mariaDBAutoIncrementCreate: supported)
        do {
            try await client.start()
            let session = try #require(await client.request(.connect(settings(.mariadb))).sessionId)
            let otherSession = try #require(await client.request(.connect(settings(.mariadb))).sessionId)
            let column = StructureColumn(name: "id", type: .init(kind: "bigint"), nullable: false, default: .init(kind: "none"),
                                         identity: .init(kind: "autoIncrement"))
            let key = StructureKeyEdit(action: "add", kind: "primary", name: "PRIMARY", columns: ["id"])
            let draft = StructureDraft(columns: [column], keys: [key], authoringVersion: 2)
            try await expectPreview(client, preview(session: session, draft: draft), admitted: supported)
            try await expectPreview(client, preview(session: otherSession, draft: draft), admitted: false)
            var missing = draft
            missing.keys = nil
            try await expectPreview(client, preview(session: session, draft: missing), admitted: false)
            #expect(await client.shutdown().acknowledged)
        } catch { _ = await client.shutdown(); throw error }
    }

    @Test(arguments: [DatabaseEngine.postgresql, .mysql, .mariadb])
    func directPhysicalPreviewRequiresTheExactLiveMariaDBOwner(_ engine: DatabaseEngine) async throws {
        let client = client()
        do {
            try await client.start()
            _ = try await client.request(.connect(settings(engine == .mariadb ? .mysql : .mariadb)))
            let session = try #require(await client.request(.connect(settings(engine))).sessionId)
            try await expectPreview(client, physical("preview", session: session, draft: physicalDraft()), admitted: engine != .mariadb)
            for draft in [physicalDraft(algorithm: "NOCOPY"), physicalDraft(engine: "Aria"), physicalDraft(engine: "Aria", algorithm: "NOCOPY")] {
                try await expectPreview(client, physical("preview", session: session, draft: draft), admitted: false)
            }
            #expect(await client.shutdown().acknowledged)
        } catch { _ = await client.shutdown(); throw error }
    }

    @Test(arguments: [(DatabaseEngine.postgresql, 38), (.mysql, 38), (.mariadb, 38), (.mariadb, 39), (.sqlite, 38), (.mysql, 30)])
    func directBaselineAdmissionUsesItsObservedEngine(_ input: (DatabaseEngine, Int)) async throws {
        let client = client(baselineScale: input.1)
        do {
            try await client.start()
            let session = try #require(await client.request(.connect(settings(input.0))).sessionId)
            let command = BackendCommand(type: "structure.load", requestId: UUID().uuidString, sessionId: session,
                queryId: UUID().uuidString, structure: .init(target: target))
            if input.1 <= (input.0 == .mariadb ? 38 : 30) {
                #expect(try await client.request(command).structure?.baseline?.valid == true)
            } else {
                do { _ = try await client.request(command); Issue.record("Baseline admitted numeric scale outside its engine contract.") }
                catch let error as BackendTransportError { #expect(error.code == .invalidMessage) }
            }
            _ = await client.shutdown()
        } catch { _ = await client.shutdown(); throw error }
    }

    @Test func physicalLossRetiresMariaDBExtensionsAndPreservesStatusUntilDisconnectAcknowledgement() async throws {
        let client = client()
        do {
            try await client.start()
            let session = try #require(await client.request(.connect(settings(.mariadb))).sessionId)
            #expect(try await client.request(physical("status", session: session)).connected == false)
            try await expectPreview(client, preview(session: session, draft: numericDraft(scale: 38)), admitted: false)
            try await expectPreview(client, physical("preview", session: session, draft: physicalDraft(engine: "Aria", algorithm: "NOCOPY")), admitted: false)
            #expect(try await client.request(physical("status", session: session)).connected == false)
            _ = try await client.request(physical("close", session: session))
            _ = try await client.request(physical("status", session: session))
            _ = try await client.request(.disconnect(sessionId: session))
            do { _ = try await client.request(physical("status", session: session)); Issue.record("Disconnect acknowledgement retained physical status admission.") }
            catch { #expect(error as? BackendRequestError == .invalidCommand) }
            #expect(await client.shutdown().acknowledged)
        } catch { _ = await client.shutdown(); throw error }
    }

    @Test func explainOptionDecodersRejectUnusedMariaDBEnvelopes() throws {
        for raw in [#"{"mysql":{"format":"json"}}"#, #"{"postgresql":{"buffers":false}}"#] {
            let options = try JSONDecoder().decode(ExplainOptions.self, from: Data(raw.utf8))
            #expect(options.valid)
            for foreign in [#"{}"#, #"{"unknown":true}"#, "null"] {
                let mixed = String(raw.dropLast()) + #", "mariadb":"# + foreign + "}"
                #expect(throws: (any Error).self) { try JSONDecoder().decode(ExplainOptions.self, from: Data(mixed.utf8)) }
            }
        }
        for raw in [#"{"mysql":{"plan":["json"],"analyze":[],"jsonAnalyzeRequiresVersion2":false}}"#,
                    #"{"postgresql":{"plan":[],"analyze":[]}}"#] {
            let support = try JSONDecoder().decode(ExplainOptionSupport.self, from: Data(raw.utf8))
            #expect(support.valid(engine: support.mysql == nil ? .postgresql : .mysql))
            for foreign in [#"{}"#, #"{"unknown":true}"#, "null"] {
                let mixed = String(raw.dropLast()) + #", "mariadb":"# + foreign + "}"
                #expect(throws: (any Error).self) { try JSONDecoder().decode(ExplainOptionSupport.self, from: Data(mixed.utf8)) }
            }
        }
        #expect(throws: (any Error).self) { try JSONDecoder().decode(ExplainOptions.self, from: Data(#"{"mariadb":{}}"#.utf8)) }
        #expect(throws: (any Error).self) { try JSONDecoder().decode(ExplainOptionSupport.self, from: Data(#"{"mariadb":{}}"#.utf8)) }
    }
}
