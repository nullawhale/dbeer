import Darwin
import Foundation

/// One approved DuckDB step can contain several statements. Keep their
/// reviewed spelling, including quoted names and the private staging name.
enum DuckDBStructureSQLExport {
    static func text(_ plan: StructurePlan, scope: DuckDBStructureScope, baseline: StructureBaseline,
                     draft: StructureDraft) throws -> String {
        guard baseline.valid, scope.admitsLoad(baseline), plan.valid, scope.matchesPlan(plan, draft, baseline),
              plan.sql.count == 1, let sql = plan.sql.first, sql.hasSuffix(";") else {
            throw StructureDraftFileError.changedDraft
        }
        var lines = [
            "-- DBeer reviewed DuckDB structure SQL for manual execution.",
            "-- Verify the database, schema, dependencies and data in a fresh session before running this transaction.",
            "-- This script omits DBeer's file, data and dependency checks, approval and outcome tracking.",
            "-- Stop on the first error and roll back. Inspect an uncertain commit before any retry."
        ]
        if plan.destructive == true { lines.append("-- Warning: This operation requires explicit review and can change or remove data.") }
        for risk in plan.risks {
            lines += risk.components(separatedBy: .newlines).map { "-- Warning: " + $0 }
        }
        lines += ["BEGIN TRANSACTION;", sql, "COMMIT;"]
        return lines.joined(separator: "\n") + "\n"
    }

    struct Destination: Sendable {
        let url: URL
        private let parent: SQLFileIdentity

        init(_ url: URL) throws {
            self.url = url
            parent = try SQLFileBinding.parentIdentity(of: url)
            try requireNewFile()
        }

        private func requireNewFile() throws {
            var info = stat()
            guard url.pathExtension.lowercased() == "sql", lstat(url.path, &info) == -1, errno == ENOENT else {
                throw ExecutionPolicyError(message: "Choose a new .sql file. DuckDB exports cannot replace an existing file.")
            }
        }

        func write(_ text: String, database: String, revision: String) throws {
            func check() throws {
                try requireNewFile()
                guard try SQLFileBinding.parentIdentity(of: url) == parent,
                      DuckDBStructureDraftBinding.revision(of: database) == revision else {
                    throw StructureDraftFileError.changedDraft
                }
            }
            try check()
            _ = try SQLFileBinding.write(text, to: url, expectedVersion: nil, expectedParent: parent,
                                         maximumBytes: 8 * 1_024 * 1_024) { stage, _ in
                if stage == .willPublish { try check() }
            }
        }
    }
}
