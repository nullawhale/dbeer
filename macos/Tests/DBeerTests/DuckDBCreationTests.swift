import Foundation
import Testing
@testable import DBeer

/// Disposable helpers and files only. No AppKit panels or application activation.
@MainActor
struct DuckDBCreationTests {
    private struct Fixture {
        let directory: URL
        let client: BackendClient
        var destination: String { directory.appendingPathComponent("new file.duckdb").path }
        var trace: [String] {
            (try? String(contentsOf: directory.appendingPathComponent("trace"), encoding: .utf8))?
                .split(separator: "\n").map(String.init) ?? []
        }
        func remove() { try? FileManager.default.removeItem(at: directory) }
    }

    private enum Reply: String, CaseIterable {
        case success, legacy, rejected, cancelled, unknown, lost, invalidSuccess, invalidError
    }

    private func directory() throws -> URL {
        let url = FileManager.default.temporaryDirectory.appendingPathComponent("dbeer-duckdb-create-" + UUID().uuidString)
        try FileManager.default.createDirectory(at: url, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        return url
    }

    private func fixture(mode: String) throws -> Fixture {
        let directory = try directory()
        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", #"""
        import json, sys, time
        from pathlib import Path
        directory, mode = Path(sys.argv[1]), sys.argv[2]
        for line in sys.stdin:
            command = json.loads(line)
            kind = command['type']
            with (directory / 'trace').open('a') as trace:
                trace.write(kind + '\n')
            reply = {'requestId': command['requestId']}
            if kind == 'hello':
                capabilities = ['duckdbReadOnlyV1']
                if mode != 'legacy':
                    capabilities.append('duckdbCreateV1')
                reply.update(type='hello.ack', protocolVersion=6, capabilities=capabilities)
            elif kind == 'duckdb.create':
                assert set(command) == {'type', 'requestId', 'connection'}
                settings = command['connection']
                assert settings == {'engine':'duckdb','host':'','port':0,'database':'','user':'','password':'',
                    'sslMode':'disable','duckdb':{'path':str(directory / 'new file.duckdb')},
                    'policy':{'readOnly':True,'environment':'unspecified'}}
                if mode == 'late':
                    (directory / 'entered').touch()
                    deadline = time.monotonic() + 5
                    while not (directory / 'release').exists() and time.monotonic() < deadline:
                        time.sleep(.005)
                if mode == 'lost':
                    sys.exit(0)
                if mode in ('rejected', 'cancelled', 'unknown', 'invalidError'):
                    reply.update(type='error', category='cancelled' if mode == 'cancelled' else 'connection',
                        message='Test publication error.', connected=False, outcomeUnknown=mode == 'unknown')
                    if mode == 'invalidError':
                        reply['queryId'] = 'foreign-query'
                else:
                    reply.update(type='duckdb.create.result')
                    if mode == 'invalidSuccess':
                        reply['sessionId'] = 'unexpected-session'
            elif kind == 'shutdown':
                reply.update(type='shutdown.ack')
            else:
                sys.exit(42)
            print(json.dumps(reply), flush=True)
            if kind == 'shutdown':
                break
        """#, directory.path, mode])
        return Fixture(directory: directory, client: client)
    }

    private func settings(at path: String) -> ConnectionSettings {
        ConnectionSettings(host: "", port: 0, database: "", user: "", password: "", sslMode: "disable",
                           engine: .duckdb, policy: .init(readOnly: true), duckdb: .init(path: path))
    }

    @Test(arguments: Reply.allCases)
    private func terminalStateGatesSelectionAndNeverConnects(mode: Reply) async throws {
        let fixture = try fixture(mode: mode.rawValue)
        defer { fixture.remove() }
        let tester = ConnectionTester(helperFactory: { fixture.client })
        let previous = fixture.directory.appendingPathComponent("previous.duckdb").path
        let selected = await tester.createDuckDBDatabase(at: fixture.destination) ?? previous
        #expect(!tester.isTesting)
        #expect(selected == (mode == .success ? fixture.destination : previous))
        switch mode {
        case .success:
            #expect(tester.state == .succeeded)
            #expect(fixture.trace == ["hello", "duckdb.create", "shutdown"])
        case .legacy:
            #expect(tester.state == .failed(BackendRequestError.unsupportedDuckDBCreation.localizedDescription))
            #expect(fixture.trace == ["hello", "shutdown"])
        case .rejected:
            #expect(tester.state == .failed("Test publication error."))
            #expect(fixture.trace == ["hello", "duckdb.create", "shutdown"])
        case .cancelled:
            #expect(tester.state == .cancelled)
            #expect(fixture.trace == ["hello", "duckdb.create", "shutdown"])
        case .unknown:
            #expect(tester.state == .outcomeUnknown)
            #expect(fixture.trace == ["hello", "duckdb.create", "shutdown"])
        case .lost, .invalidSuccess, .invalidError:
            #expect(tester.state == .outcomeUnknown)
            #expect(fixture.trace == ["hello", "duckdb.create"])
        }
    }

    @Test func nonlocalOrMixedCommandNeverDispatches() async throws {
        let fixture = try fixture(mode: "success")
        defer { fixture.remove() }
        let client = fixture.client
        try await client.start()
        var mixed = BackendCommand.duckDBCreate(settings(at: fixture.destination))
        mixed.sessionId = "foreign-session"
        var nonlocal = settings(at: fixture.destination)
        nonlocal.host = "fixture.invalid"
        var writable = settings(at: fixture.destination)
        writable.policy.readOnly = false
        for invalid in [mixed, .duckDBCreate(nonlocal), .duckDBCreate(writable)] {
            await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(invalid) }
        }
        _ = await client.shutdown()
        #expect(fixture.trace == ["hello", "shutdown"])
    }

    @Test func cancellationBeforeDispatchDoesNotLaunchAHelper() async {
        var launches = 0
        let tester = ConnectionTester(helperFactory: { launches += 1; return BackendClient() })
        let operation = Task { await tester.createDuckDBDatabase(at: "/fixture/new.duckdb") }
        operation.cancel()
        #expect(await operation.value == nil && launches == 0 && tester.state == .cancelled)
    }

    @Test(arguments: [false, true])
    func acknowledgedPublicationSurvivesLateCancellation(stopInEditor: Bool) async throws {
        let fixture = try fixture(mode: "late")
        defer { fixture.remove() }
        let tester = ConnectionTester(helperFactory: { fixture.client })
        let entered = fixture.directory.appendingPathComponent("entered").path
        let release = fixture.directory.appendingPathComponent("release").path
        let operation = Task { await tester.createDuckDBDatabase(at: fixture.destination) }
        let deadline = ContinuousClock.now.advanced(by: .seconds(5))
        while !FileManager.default.fileExists(atPath: entered), ContinuousClock.now < deadline {
            try await Task.sleep(for: .milliseconds(5))
        }
        try #require(FileManager.default.fileExists(atPath: entered))
        if stopInEditor {
            tester.cancel()
            #expect(tester.state == .cancelling)
        } else {
            operation.cancel()
        }
        FileManager.default.createFile(atPath: release, contents: Data())
        #expect(await operation.value == fixture.destination)
        #expect(tester.state == .succeeded && fixture.trace == ["hello", "duckdb.create", "shutdown"])
    }

    @Test(.enabled(if: ProcessInfo.processInfo.environment["DBEER_REQUIRE_DUCKDB_CREATE"] == "1"))
    func explicitlyCreatedFileOpensThroughTheRegularReadOnlyHelperAndCannotBeReplaced() async throws {
        let directory = try directory()
        defer { try? FileManager.default.removeItem(at: directory) }
        let destination = directory.appendingPathComponent("Created fixture.duckdb")
        let environment = ProcessInfo.processInfo.environment
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let executable = environment["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? root.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let tester = ConnectionTester(helperFactory: { BackendClient(executableURL: executable) })
        let connection = settings(at: destination.path)

        await tester.test(connection)
        guard case .failed = tester.state else { Issue.record("A regular connection unexpectedly opened a missing file"); return }
        #expect(!FileManager.default.fileExists(atPath: destination.path))

        try #require(await tester.createDuckDBDatabase(at: destination.path) == destination.path)
        #expect(tester.state == .succeeded)
        let original = try Data(contentsOf: destination)
        try #require(!original.isEmpty)
        await tester.test(connection)
        #expect(tester.state == .succeeded)
        #expect(await tester.createDuckDBDatabase(at: destination.path) == nil)
        guard case .failed = tester.state else { Issue.record("An occupied path did not return a known refusal"); return }
        #expect(try Data(contentsOf: destination) == original)
        #expect(try FileManager.default.contentsOfDirectory(atPath: directory.path) == [destination.lastPathComponent])
    }
}
