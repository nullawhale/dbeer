import Foundation
import Testing
@testable import DBeer

struct DuckDBSchemaWatchTests {
    @Test func sharedWatchScopeRequiresOriginalOwnerAndPollOnly() throws {
        struct Fixture: Decodable {
            let capability: String
            let connect: BackendCommand
            let poll: BackendCommand
            let observation: SchemaObservation
        }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let file = root.appendingPathComponent("protocol/fixtures/duckdb-schema-watch-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: file))
        #expect(fixture.capability == DuckDBSchemaWatchAdmission.capability)
        #expect(fixture.poll.validSchemaObservationCommand && fixture.observation.valid)
        #expect(fixture.poll.schemaObservation?.tables == fixture.observation.tables && fixture.observation.mode == "fingerprint")
        var settings = try #require(fixture.connect.connection)
        #expect(settings.hasValidNativeFields && settings.duckdbSchemaWatchSource == "original-managed-service")
        settings.sessionPurpose = nil
        #expect(!settings.hasValidNativeFields)
    }
}
