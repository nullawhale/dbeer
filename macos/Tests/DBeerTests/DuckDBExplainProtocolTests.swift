import Foundation
import Testing
@testable import DBeer

struct DuckDBExplainProtocolTests {
    @Test func typedJSONPlanCarriesNativeTimeScopeAndExactRaw() throws {
        let support = ExplainSupport(engine: .duckdb, serverVersion: "v2.0.0", format: "json", modes: [.plan, .analyze])
        #expect(support.valid)
        let time = ExplainMetric(value: "1.234e-5", unit: "ms", basis: "total")
        let node = ExplainNode(id: "1", children: [], operation: "TABLE_SCAN", details: [:],
                               execution: "executed", metrics: ["operatorTime": time])
        let raw = #"{"operator":[{"type":"TABLE_SCAN","timing":1.234e-8}]}"#
        let plan = ExplainResult(support: support, mode: .analyze, status: "tree", raw: raw, complete: true,
                                 roots: ["1"], nodes: [node], metrics: [:], format: "json")
        #expect(plan.valid)
        let decoded = try JSONDecoder().decode(ExplainResult.self, from: JSONEncoder().encode(plan))
        #expect(decoded == plan && decoded.raw == raw)
        #expect(ExplainMetricPresentation.title("operatorTime") == "Operator time across threads")
        #expect(decoded.nodes.first?.metrics["totalTime"] == nil)
        #expect(ExplainRanking(decoded).entries.isEmpty)
    }

    @Test func flameLanesKeepDuckDBTotalsSeparateFromWallTimeAndPlannerCost() throws {
        var support = ExplainSupport(engine: .duckdb, serverVersion: "v2.0.0", format: "json", modes: [.plan, .analyze])
        let precise = ExplainMetric(value: "1.234e-5", unit: "ms", basis: "total")
        var observed = ExplainNode(id: "2", children: [], operation: "TABLE_SCAN", details: [:], execution: "executed",
            metrics: ["operatorTime": precise, "operatorRows": .init(value: "42", unit: "rows", basis: "total"),
                      "rowsScanned": .init(value: "0", unit: "rows", basis: "total"),
                      "estimatedCardinality": .init(value: "43", unit: "rows", basis: "total"),
                      "loops": .init(value: "999", unit: "count", basis: "total")])
        let root = ExplainNode(id: "1", children: ["2"], operation: "PROJECTION", details: [:],
            execution: "executed", metrics: ["operatorTime": .init(value: "70", unit: "ms", basis: "total")])
        var plan = ExplainResult(support: support, mode: .analyze, status: "tree", raw: "{}", complete: true,
            roots: ["1"], nodes: [root, observed], metrics: [:], format: "json")
        #expect(ExplainFlameBasis.selection(.inclusiveTime, for: plan) == .operatorTime)
        #expect(ExplainFlameBasis.operatorTime.metric(observed) == precise)
        #expect(ExplainFlameBasis.operatorRows.metric(observed)?.value == "42")
        #expect(ExplainFlameBasis.rowsScanned.metric(observed)?.value == "0")
        #expect(ExplainFlameBasis.estimatedCardinality.metric(observed)?.value == "43")
        #expect(ExplainFlameBasis.exclusiveTime.metric(observed) == nil)
        #expect(ExplainFlameBasis.inclusiveTime.metric(observed) == nil)
        #expect(ExplainRanking(plan).entries.map(\.id) == ["2"])
        #expect(ExplainRanking(plan).entries.first?.score == precise.decimal)
        observed.metrics["operatorTime"]?.basis = "perInvocation"
        #expect(ExplainFlameBasis.operatorTime.metric(observed) == nil)
        observed.metrics["operatorTime"] = .init(value: "2", unit: "rows", basis: "total")
        #expect(ExplainFlameBasis.operatorTime.metric(observed) == nil)
        observed.metrics["operatorTime"] = precise
        observed.execution = "estimated"
        #expect(ExplainFlameBasis.operatorTime.metric(observed) == nil)
        plan.mode = .plan
        #expect(ExplainFlameBasis.choices(for: plan) == [.estimatedCardinality])
        #expect(ExplainFlameBasis.selection(.operatorTime, for: plan) == .estimatedCardinality)
        #expect(ExplainRanking(plan).entries.isEmpty)
        support.engine = .postgresql
        plan.support = support
        #expect(!ExplainFlameBasis.choices(for: plan).contains(.operatorTime))
    }

    @Test func operatorRowsCompareOnlyTheSameCompleteDuckDBRead() throws {
        let support = ExplainSupport(engine: .duckdb, serverVersion: "v2.0.0", format: "json", modes: [.plan, .analyze])
        let root = ExplainNode(id: "1", children: ["2"], operation: "EXPLAIN_ANALYZE", details: [:], execution: "unknown", metrics: [:])
        let filter = ExplainNode(id: "2", children: ["3"], operation: "FILTER", details: [:], execution: "executed",
            metrics: ["estimatedCardinality": .init(value: "20", unit: "rows", basis: "total"),
                      "operatorRows": .init(value: "5", unit: "rows", basis: "total")])
        var scan = ExplainNode(id: "3", children: [], operation: "TABLE_SCAN", details: [:], execution: "executed",
            metrics: ["estimatedCardinality": .init(value: "5", unit: "rows", basis: "total"),
                      "operatorRows": .init(value: "10", unit: "rows", basis: "total"),
                      "rowsScanned": .init(value: "18446744073709551615", unit: "rows", basis: "total")])
        var plan = ExplainResult(support: support, mode: .analyze, status: "tree", raw: "{}", complete: true,
            roots: ["1"], nodes: [root, filter, scan], metrics: [:], format: "json")
        try #require(plan.valid)
        let proof = ExplainOperatorRows(plan)
        #expect(proof.badge(root) == nil)
        #expect(proof.badge(filter) == "Overestimated ≈4×")
        #expect(proof.badge(scan) == "Underestimated ≈2×")
        #expect(proof.label(scan).contains("actual 10 rows"))
        #expect(!proof.label(scan).contains("18446744073709551615"))
        for op in ["LIMIT", "TOP_N", "STREAMING_LIMIT", "SEMI_JOIN", "HASH_JOIN", "UNION", "CTE", "NEW_OPERATOR"] {
            var partial = plan
            partial.nodes[1].operation = op
            #expect(ExplainOperatorRows(partial).badge(scan) == nil)
        }
        var incomplete = plan
        incomplete.complete = false
        #expect(ExplainOperatorRows(incomplete).badge(scan) == nil)
        for actual in ["-1", "2.5", "00", "1e2", "18446744073709551616"] {
            var invalid = plan
            invalid.nodes[2].metrics["operatorRows"]?.value = actual
            #expect(ExplainOperatorRows(invalid).badge(invalid.nodes[2]) == nil)
        }
        for field in ["operatorRows", "estimatedCardinality"] {
            var mixed = plan
            mixed.nodes[2].metrics[field]?.basis = "perInvocation"
            #expect(ExplainOperatorRows(mixed).badge(mixed.nodes[2]) == nil)
        }
        scan.metrics["operatorRows"]?.value = "0"
        #expect(proof.badge(scan) == nil)
        plan.nodes[2] = scan
        #expect(ExplainOperatorRows(plan).badge(scan) == "No output from a positive estimate")
        scan.execution = "unknown"
        plan.nodes[2] = scan
        #expect(ExplainOperatorRows(plan).badge(scan) == nil)
        scan.execution = "executed"
        scan.metrics["loops"] = .init(value: "2", unit: "count", basis: "total")
        plan.nodes[2] = scan
        #expect(ExplainOperatorRows(plan).badge(scan) == nil)
    }

    @Test func DuckDBAllowlistRequiresPinnedJSONModes() {
        var support = ExplainSupport(engine: .duckdb, serverVersion: "v2.0.0", format: "json", modes: [.plan, .analyze])
        #expect(!validExplainSelection(support: support, options: nil, mode: .plan, format: nil))
        support.serverVersion = "v2.0.1"
        #expect(!support.valid)
        support.serverVersion = "v2.0.0"
        support.modes = [.plan]
        #expect(!support.valid)
    }

    @Test(arguments: ["owner-missing", "hello-missing", "changed-wrapper", "unreviewed-analyze",
                      "managed-owner", "agent-owner", "managed-false-claim", "agent-false-claim"])
    func pairedTransportRejectsMissingOrAlteredExplainEvidence(mode: String) async throws {
        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", #"""
        import json,sys
        mode=sys.argv[1]
        managed,agent=mode.startswith('managed-'),mode.startswith('agent-')
        support={'engine':'duckdb','serverVersion':'v2.0.0','format':'json','modes':['plan','analyze']}
        for line in sys.stdin:
            c=json.loads(line)
            r={'requestId':c['requestId']}
            if c['type']=='hello':
                caps=['duckdbReadOnlyV1'] if mode=='hello-missing' else ['duckdbReadOnlyV1','duckdbExplainV1']
                if managed: caps.append('duckdbReviewedWriteV1')
                if agent: caps.append('duckdbAgentFileIdentityV1')
                r.update(type='hello.ack',protocolVersion=6,capabilities=caps)
            elif c['type']=='connect':
                assert c['connection']['engine']=='duckdb' and c['connection']['policy']['readOnly'] is not managed
                assert c['connection']['duckdb'].get('reviewedWrites',False) is managed
                assert ('duckdbFileIdentity' in c['connection']) is agent
                r.update(type='connect.result',engine='duckdb',sessionId='owner',transactionStatus='idle',capabilities=['duckdbReadOnlyV1'])
                if managed: r['capabilities']=['duckdbReviewedWriteV1','gridEditing']
                if agent: r['capabilities'].append('duckdbAgentFileIdentityV1')
                if mode not in ('owner-missing','managed-owner','agent-owner'):
                    r['capabilities']+=['duckdbExplainV1','visualExplainV1']
                    r['explainSupport']=support
                policy=c['connection']['policy']
            elif c['type']=='operation.assess':
                assert mode in ('changed-wrapper','unreviewed-analyze')
                original=c['operations'][0]['explain']
                assert original['sql']=='SELECT 1' and original['context']['sessionId']=='owner' and original['mode']=='analyze'
                sql='SELECT 2' if mode=='changed-wrapper' else original['sql']
                preview={'mode':'analyze','format':'json','support':support,'sql':'EXPLAIN (ANALYZE, FORMAT JSON)\n'+sql}
                assessment={'decision':'allow' if mode=='unreviewed-analyze' else 'confirm','policy':policy,'authorization':'reviewed',
                    'operations':[{'kind':'read','statements':[{'kind':'read','start':0,'end':8,'reason':'read'}],'explain':preview}]}
                r.update(type='operation.assessment',assessment=assessment,sessionId='owner',queryId=c['queryId'])
            elif c['type']=='shutdown':
                r.update(type='shutdown.ack')
            else: sys.exit(42)
            print(json.dumps(r),flush=True)
            if c['type']=='shutdown': break
        """#, mode])
        try await client.start()
        let managed = mode.hasPrefix("managed-")
        var settings = ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
            engine: .duckdb, policy: .init(readOnly: !managed),
            duckdb: .init(path: "/synthetic/explain.duckdb", reviewedWrites: managed))
        if mode.hasPrefix("agent-") {
            settings.duckdbFileIdentity = .init(device: "1", inode: "2")
        }
        let profile = settings
        #expect(SavedConnection(name: "DuckDB fixture", settings: profile).supportsExplain(.plan) == !managed)
        let invalid = BackendTransportError(.invalidMessage)
        if mode == "hello-missing" || mode.hasSuffix("-false-claim") {
            await #expect(throws: invalid) { try await client.request(.connect(profile)) }
        } else {
            _ = try await client.request(.connect(profile))
            let request = ExplainRequest(sql: "SELECT 1", mode: .analyze, context: .init(documentId: "doc", targetDocumentId: "doc",
                rangeLocation: 0, rangeLength: 8, profileId: "profile", sessionId: "owner", transactionStatus: "idle"))
            let command = BackendCommand.assess(sessionId: "owner", operations: [OperationRequest(type: "explain.run", explain: request)])
            if ["owner-missing", "managed-owner", "agent-owner"].contains(mode) {
                #expect(!(await client.supportsDuckDBExplain(sessionId: "owner")))
                await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(command) }
            } else {
                #expect(await client.supportsDuckDBExplain(sessionId: "owner"))
                await #expect(throws: invalid) { try await client.request(command) }
            }
        }
        _ = await client.shutdown()
    }
}
