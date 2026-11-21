import Foundation
import Testing
@testable import DBeer

struct SchemaMariaDBDatabaseOptionsTests {
    private var repository: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
    }

    @Test func sharedMariaDBDatabaseOptionsRequireScopeAndKeepEmptyComment() throws {
        struct Wire: Decodable { let version: Int; let capability: String; let commands: [BackendCommand]; let difference: SchemaDifference }
        let data = try Data(contentsOf: repository.appendingPathComponent("protocol/fixtures/schema-mariadb-database-options-v1.json"))
        let fixture = try JSONDecoder().decode(Wire.self, from: data)
        #expect(fixture.version == BackendProtocol.version && fixture.capability == "schemaMariaDBDatabaseOptionsV1")
        try #require(fixture.commands.count == 2)
        for command in fixture.commands {
            var request = try #require(command.schemaComparison)
            #expect(request.mariaDBDatabaseOptions == true && request.valid(for: command.type))
            #expect(!request.valid(for: "schema.status"))
            request.mariaDBDatabaseOptions = false
            #expect(!request.valid(for: command.type))
            request.mariaDBDatabaseOptions = nil
            #expect(request.valid(for: command.type))
            #expect(!String(decoding: try JSONEncoder().encode(request), as: UTF8.self).contains("mariaDBDatabaseOptions"))
            request.mariaDBDatabaseOptions = true
            request.source?.connection?.engine = .mysql
            #expect(!request.valid(for: command.type))
        }
        #expect(fixture.difference.valid && fixture.difference.sourceRef?.kind == "schema")
        #expect(fixture.difference.property == "databaseOptions.comment" && fixture.difference.planning == "manual")
        #expect(fixture.difference.sourcePreview?.text == "\"\"")
    }

    @Test(.enabled(if: !(ProcessInfo.processInfo.environment["DBEER_TEST_MARIADB_PORT"] ?? "").isEmpty || ProcessInfo.processInfo.environment["DBEER_REQUIRE_MARIADB"] == "1"))
    func mariaDBDatabaseRootBundleUsesNegotiatedHelper() async throws {
        let env = ProcessInfo.processInfo.environment
        let schema = try #require(env["DBEER_TEST_MARIADB_DATABASE"])
        let settings = ConnectionSettings(host: env["DBEER_TEST_MARIADB_HOST"] ?? "localhost",
            port: try #require(Int(env["DBEER_TEST_MARIADB_PORT"] ?? "")), database: schema,
            user: try #require(env["DBEER_TEST_MARIADB_ADMIN_USER"]), password: try #require(env["DBEER_TEST_MARIADB_ADMIN_PASSWORD"]),
            sslMode: "verify-full", sslRootCert: env["DBEER_TEST_MARIADB_CA_FILE"], engine: .mariadb, policy: .init(readOnly: true))
        let helper = env["DBEER_TEST_HELPER"].map { URL(fileURLWithPath: $0) }
            ?? repository.appendingPathComponent("build/DBeer.app/Contents/Helpers/dbeer-core")
        let backend = SchemaBundleHelperBackend(owner: UUID(), client: BackendClient(executableURL: helper))
        do {
            let request = SchemaComparisonRequest(source: .init(connection: settings), schemas: [schema])
            var status = try await backend.start(request)
            let job = status.jobId
            let deadline = ContinuousClock.now.advanced(by: .seconds(10))
            while status.state.isWorking && ContinuousClock.now < deadline {
                try await Task.sleep(for: .milliseconds(25))
                status = try await backend.request("status", .init(jobId: job))
            }
            try #require(status.state == .completed && status.jobId == job)
            let summary = try #require(status.bundleSummary)
            #expect(summary.formatVersion == 2)
            let receipt = try await backend.request("export", .init(jobId: job, maxBytes: 1_048_576, valueRef: "manifest"))
            let manifest = try SchemaBundleManifest.parse(try #require(receipt.export?.data), summary: summary)
            #expect(manifest.formatVersion == 2)
            let root = try #require(manifest.objects.first { $0.ref.kind == "schema" && $0.ref.name == schema })
            #expect(root.state == "included")
            let capture = try await backend.request("export", .init(jobId: job, maxBytes: 1_048_576, valueRef: "capture"))
            let data = try #require(capture.export?.data)
            let payload = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
            let inventories = try #require(payload["inventories"] as? [[String: Any]])
            let options = try #require(inventories.first?["mariaDBDatabaseOptions"] as? [String: String])
            #expect(options["charset"]?.isEmpty == false && options["collation"]?.isEmpty == false && options["comment"] == "")
            _ = try await backend.request("close", .init(jobId: job))
        } catch {
            await backend.shutdown()
            throw error
        }
        await backend.shutdown()
    }
}
