import Foundation
import Testing
@testable import DBeer

@MainActor
struct DuckDBColumnRenameTests {
    private struct Fixture: Decodable {
        let version: Int
        let capability: String
        let connection: BackendCommand
        let preview: BackendCommand
        let baseline: StructureBaseline
        let plan: StructurePlan
        let outcome: StructureOutcome
        let unknown: StructureOutcome
    }

    @Test func sharedRenameVerifiesExactSQLAndStableTableIdentity() throws {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let url = root.appendingPathComponent("protocol/fixtures/duckdb-reviewed-column-rename-v1.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        let scope = DuckDBStructureScope.columnRename
        let draft = try #require(fixture.preview.structure?.draft)
        let observed = try #require(fixture.outcome.observed)
        #expect(fixture.version == 1 && fixture.capability == scope.capability)
        #expect(fixture.connection.connection?.sessionPurpose == scope.rawValue)
        #expect(fixture.baseline.valid && observed.valid && fixture.unknown.valid)
        #expect(scope.admitsLoad(fixture.baseline) && !DuckDBStructureScope.columnAppend.admitsLoad(fixture.baseline))
        #expect(scope.matchesPlan(fixture.plan, draft, fixture.baseline))
        #expect(scope.observes(observed, target: fixture.plan.target, draft: draft, original: fixture.baseline))
        #expect(scope.observes(observed, target: fixture.plan.target, draft: draft))
        #expect(!scope.validDraft(DuckDBColumnRenameAdmission.draft(column: "payload", newName: "ID"), for: fixture.baseline))
        #expect(!scope.validDraft(DuckDBColumnRenameAdmission.draft(column: "id", newName: "other"), for: fixture.baseline))
        var substituted = observed
        substituted.duckDBColumnRenameTableIdentity = String(repeating: "b", count: 64)
        #expect(substituted.valid && !scope.observes(substituted, target: fixture.plan.target, draft: draft, original: fixture.baseline))
        var reordered = observed
        reordered.columns.reverse()
        #expect(!scope.observes(reordered, target: fixture.plan.target, draft: draft, original: fixture.baseline))
        var wrongSQL = fixture.plan
        wrongSQL.sql[0] += " "
        #expect(!scope.matchesPlan(wrongSQL, draft, fixture.baseline))
    }
}
