import Foundation
import Testing
@testable import DBeer

/// Uses injected approval and isolated helpers. No desktop or agent socket.
@MainActor
struct DuckDBAgentAccessTests {
    private static func localSettings(at path: String) -> ConnectionSettings {
        .init(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
              engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: path))
    }

    private static func request(_ profile: SavedConnection, method: String = "query", sql: String? = nil,
                                kind: String? = nil, schema: String? = nil, object: String? = nil) -> AgentRequest {
        .init(id: UUID().uuidString, method: method, profileId: profile.id.uuidString, sql: sql,
              queryId: UUID().uuidString, kind: kind, schema: schema, object: object)
    }

    @MainActor private final class Fixture {
        let directory: URL
        let path: String
        let profile: SavedConnection
        let mode: String
        var replaceDuringApproval = false
        var launches = 0
        var confirmationCount = 0
        var approvalProfiles: [UUID] = []

        init(mode: String = "success") throws {
            self.mode = mode
            directory = FileManager.default.temporaryDirectory.appendingPathComponent("dbeer-duckdb-agent-" + UUID().uuidString)
            try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
            path = directory.appendingPathComponent("approved file.duckdb").path
            try Data([1]).write(to: URL(fileURLWithPath: path))
            profile = SavedConnection(name: "Approved DuckDB", settings: DuckDBAgentAccessTests.localSettings(at: path))
        }

        func remove() { try? FileManager.default.removeItem(at: directory) }

        func replace() throws {
            try FileManager.default.moveItem(atPath: path, toPath: directory.appendingPathComponent("original.duckdb").path)
            try Data([2]).write(to: URL(fileURLWithPath: path))
        }

        var trace: [String] {
            (try? String(contentsOf: directory.appendingPathComponent("trace"), encoding: .utf8))?
                .split(separator: "\n").map(String.init) ?? []
        }

        func coordinator() -> AgentAccessCoordinator {
            var invalid = profile
            invalid.id = UUID()
            invalid.duckdb = .init(path: directory.appendingPathComponent("missing.duckdb").path)
            return AgentAccessCoordinator(profiles: { [self] in [profile, invalid] },
                settings: { $0.settings(password: "") },
                backendFactory: { [self] in
                    launches += 1
                    let identity = try #require(DuckDBAgentFileLease.open(at: path)?.identity)
                    let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: [
                        "-u", "-c", Self.helper, directory.path, path, identity.device, identity.inode, mode
                    ])
                    try await client.start()
                    return client
                }, approve: { [self] _, profiles in
                    approvalProfiles = profiles.map(\.id)
                    if replaceDuringApproval { try? replace() }
                    return [profile.id: true]
                }, confirm: { [self] _ in
                    confirmationCount += 1
                    return false
                })
        }

        private static let helper = #"""
        import json, sys
        from pathlib import Path
        folder, path, device, inode, mode = sys.argv[1:]
        owner = 'duckdb-owner'
        readonly, catalog, native, witness = ('duckdbReadOnlyV1','duckdbCatalogV1','nativeResultValuesV1','duckdbAgentFileIdentityV1')
        for line in sys.stdin:
            command = json.loads(line)
            kind = command['type']
            with (Path(folder) / 'trace').open('a') as trace:
                trace.write(kind + '\n')
            reply = {'requestId':command['requestId']}
            if kind == 'hello':
                caps = [readonly,catalog] + ([] if mode == 'legacy-native' else [native])
                if mode != 'legacy-witness': caps.append(witness)
                reply.update(type='hello.ack', protocolVersion=6, capabilities=caps)
            elif kind == 'connect':
                c = command['connection']
                assert c['engine'] == 'duckdb' and c['policy']['readOnly'] is True
                assert c['duckdb'] == {'path':path} and c['duckdbFileIdentity'] == {'device':device,'inode':inode}
                assert all(c[k] == '' for k in ['host','database','user','password'])
                caps = [readonly,native,'execute','serverReadOnly','operationAssessment','executionPolicy']
                if mode != 'owner-catalog': caps.extend(['catalog',catalog])
                if mode != 'owner-witness': caps.append(witness)
                policy = c['policy']
                reply.update(type='connect.result', engine='duckdb', sessionId=owner, transactionStatus='idle', capabilities=caps)
            elif kind == 'operation.assess':
                assert command['sessionId'] == owner and len(command['operations']) == 1
                op = command['operations'][0]
                assert op == {'type':'execute','sql':'SELECT 9223372036854775807::BIGINT'}
                decision = 'confirm' if mode == 'confirm' else 'allow'
                reply.update(type='operation.assessment', sessionId=owner, queryId=command['queryId'],
                    assessment={'policy':policy,'decision':decision,'authorization':'read-authorization','operations':[{
                        'kind':'read','statements':[{'start':0,'end':len(op['sql']),'kind':'read','reason':'fixture'}]}]})
            elif kind in ('execute','catalog'):
                assert command['sessionId'] == owner and 'export' not in command and 'parameters' not in command
                request = command.get('catalog')
                if request:
                    assert request['kind'] in ('schemas','objects','columns')
                    if request['kind'] == 'objects': assert request == {'kind':'objects','schema':'main','objectKind':'table'}
                    if request['kind'] == 'columns': assert request == {'kind':'columns','schema':'main','object':'events'}
                else:
                    assert command['authorization'] == 'read-authorization' and command['resultValues'] == 'nativeV1'
                    assert 'stream' not in command
                    assert command['sql'] == 'SELECT 9223372036854775807::BIGINT'
                print(json.dumps(dict(reply, type='query.started', sessionId=owner, queryId=command['queryId'])), flush=True)
                label = 'VARCHAR' if request else 'BIGINT'
                values = ['first','second'] if request else ['9223372036854775807','9007199254740993']
                reply.update(type='query.result', sessionId=owner, queryId=command['queryId'], transactionStatus='idle',
                    durationMs=1, columns=[{'index':0,'engine':'duckdb','name':'value','nativeType':label}],
                    commandTag='SELECT', rows=[[v] for v in values], rowCount=2, displayedRowCount=2, truncated=False)
                if not request:
                    reply['nativeValues'] = [[{'kind':'integer','engine':'sqlite' if mode == 'foreign-values' else 'duckdb',
                                                'nativeType':label,'value':v}] for v in values]
            elif kind == 'disconnect':
                reply.update(type='disconnect.ack', sessionId=owner)
            elif kind == 'shutdown':
                reply.update(type='shutdown.ack')
            else:
                sys.exit(42)
            print(json.dumps(reply), flush=True)
            if kind == 'shutdown': break
        """#
    }

    private func approve(_ coordinator: AgentAccessCoordinator, client: UUID) async -> AgentResponse {
        await coordinator.handle(clientID: client, request: .init(id: "hello", method: "hello", clientName: "Headless test agent"))
    }

    @Test func approvedProfileUsesExactReadAndCatalogEvidenceWithoutWriteAuthority() async throws {
        let fixture = try Fixture()
        defer { fixture.remove() }
        let coordinator = fixture.coordinator(), client = UUID()
        let queryID = Self.request(fixture.profile, sql: "SELECT 9223372036854775807::BIGINT")
        #expect(!(await coordinator.handle(clientID: client, request: queryID)).ok && fixture.launches == 0)
        let connections = await approve(coordinator, client: client)
        let listed = try #require(connections.connections?.first)
        #expect(connections.ok && fixture.approvalProfiles == [fixture.profile.id])
        #expect(listed.engine == "duckdb" && listed.readOnly && listed.readOnlyEnforcement == "localAndServer")
        #expect(coordinator.clients.first?.readOnly == true)
        #expect(!String(decoding: try JSONEncoder().encode(connections), as: UTF8.self).contains(fixture.path))
        var bounded = queryID
        bounded.maxRows = 1
        let output = await coordinator.handle(clientID: client, request: bounded)
        let row = try #require(output.results?.first)
        #expect(output.ok && row.truncated && row.rows == [["9223372036854775807"]])
        #expect(row.nativeValues?.first?.first?.value == "9223372036854775807")
        #expect(row.nativeValues?.first?.first?.engine == "duckdb")
        for request in [
            Self.request(fixture.profile, method: "catalog", kind: "schemas"),
            Self.request(fixture.profile, method: "catalog", kind: "tables", schema: "main"),
            Self.request(fixture.profile, method: "catalog", kind: "columns", schema: "main", object: "events")
        ] {
            #expect((await coordinator.handle(clientID: client, request: request)).ok)
        }
        var forbidden = Self.request(fixture.profile, method: "command")
        forbidden.nativeCommand = NativeCommand(name: "READ", arguments: [])
        #expect(!(await coordinator.handle(clientID: client, request: forbidden)).ok)
        #expect(!(await coordinator.handle(clientID: client, request: Self.request(fixture.profile, method: "duckdb.create"))).ok)
        #expect(fixture.launches == 4 && fixture.confirmationCount == 0)
        #expect(fixture.trace.filter { $0 == "execute" }.count == 1 && fixture.trace.filter { $0 == "catalog" }.count == 3)
        await coordinator.revoke(clientID: client)
        #expect(!(await coordinator.handle(clientID: client, request: Self.request(fixture.profile, sql: "SELECT 1"))).ok)
    }

    @Test(arguments: ["legacy-witness", "owner-witness", "legacy-native", "owner-catalog", "confirm", "foreign-values"])
    func missingOrMalformedPairedEvidenceNeverFallsBack(mode: String) async throws {
        let fixture = try Fixture(mode: mode)
        defer { fixture.remove() }
        let coordinator = fixture.coordinator(), client = UUID()
        try #require((await approve(coordinator, client: client)).ok)
        let request = mode == "owner-catalog" ? Self.request(fixture.profile, method: "catalog", kind: "schemas")
            : Self.request(fixture.profile, sql: "SELECT 9223372036854775807::BIGINT")
        let response = await coordinator.handle(clientID: client, request: request)
        #expect(!response.ok && response.results == nil && fixture.confirmationCount == 0)
        if mode == "legacy-witness" { #expect(!fixture.trace.contains("connect")) }
        #expect(fixture.trace.contains("execute") == (mode == "foreign-values"))
        #expect(!fixture.trace.contains("catalog"))
        await coordinator.shutdown()
    }

    @Test(arguments: [false, true])
    func replacingSelectedPathCannotAcquireAnExistingApproval(duringApproval: Bool) async throws {
        let fixture = try Fixture()
        defer { fixture.remove() }
        fixture.replaceDuringApproval = duringApproval
        let coordinator = fixture.coordinator(), client = UUID()
        let listed = await approve(coordinator, client: client)
        #expect(listed.ok == !duringApproval)
        if !duringApproval { try fixture.replace() }
        let response = await coordinator.handle(clientID: client, request: Self.request(fixture.profile, sql: "SELECT 1"))
        #expect(!response.ok && fixture.launches == 0)
        await coordinator.shutdown()
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_AGENT"] == "1"))
    func normalNativeHelperReadsSelectedDatabaseAndRejectsExternalOperations() async throws {
        let environment = ProcessInfo.processInfo.environment
        let path = try #require(environment["DBEER_TEST_DUCKDB_CATALOG_PATH"])
        let profile = SavedConnection(name: "Catalog fixture", settings: Self.localSettings(at: path))
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let executable = environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let coordinator = AgentAccessCoordinator(profiles: { [profile] }, settings: { $0.settings(password: "") },
            backendFactory: {
                let backend = BackendClient(executableURL: executable)
                try await backend.start()
                return backend
            }, approve: { _, _ in [profile.id: true] }, confirm: { _ in
                Issue.record("DuckDB must never request write confirmation in MCP.")
                return false
            })
        let client = UUID()
        try #require((await approve(coordinator, client: client)).ok)
        let count = await coordinator.handle(clientID: client, request: Self.request(profile,
            sql: #"SELECT count(*)::BIGINT FROM "g2 fixtures"."g2 Parent""#))
        try #require(count.ok, Comment(rawValue: count.error ?? "DuckDB agent query failed"))
        #expect(count.results?.first?.rows == [["250"]])
        #expect(count.results?.first?.nativeValues?.first?.first?.value == "250")
        let catalog = await coordinator.handle(clientID: client, request: Self.request(profile, method: "catalog",
            kind: "columns", schema: "g2 fixtures", object: "g2 View"))
        try #require(catalog.ok)
        #expect(catalog.results?.first?.rows.map { $0[0] } == ["a", "b", "label"])
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("dbeer-duckdb-agent-" + UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: directory) }
        let exported = directory.appendingPathComponent("export.csv")
        let external = directory.appendingPathComponent("external.csv")
        try Data("id\n7\n".utf8).write(to: external)
        for sql in ["SELECT 1; SELECT 2", "ATTACH ':memory:' AS extra", "CREATE TABLE forbidden (id INT)",
                    "COPY (SELECT 1) TO '\(exported.path)'", "SELECT * FROM read_csv_auto('\(external.path)')"] {
            #expect(!(await coordinator.handle(clientID: client, request: Self.request(profile, sql: sql))).ok)
        }
        #expect(!FileManager.default.fileExists(atPath: exported.path))
        await coordinator.shutdown()
    }
}
