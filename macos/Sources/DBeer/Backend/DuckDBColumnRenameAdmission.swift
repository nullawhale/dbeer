import Foundation

enum DuckDBColumnRenameAdmission {
    static let capability = "duckdbColumnRenameV1"
    static let limitation = "Rename the nullable BIGINT payload on a plain two-column table."
    static let risk = "Queries using the original column name must be updated. Apply verifies the original table and exact row values."

    static func draft(column: String, newName: String) -> StructureDraft {
        .init(columns: [], changes: [.init(name: column, renameTo: newName)], authoringVersion: 2)
    }

    private static func folded(_ name: String) -> [UInt8] {
        name.utf8.map { (65...90).contains($0) ? $0 + 32 : $0 }
    }

    static func validBaselineShape(_ baseline: StructureBaseline) -> Bool {
        var ordinary = baseline
        ordinary.duckDBColumnRenameTableIdentity = nil
        ordinary.limitations = [DuckDBStructureCreateAdmission.limitation]
        return baseline.engine == "duckdb" && DuckDBColumnAppendAdmission.target(baseline.target) &&
            baseline.duckDBColumnRenameTableIdentity.map(StructureBaseline.digest) == true &&
            baseline.limitations == [limitation] && baseline.columns.count == 2 &&
            baseline.columns.filter(\.nullable).count == 1 &&
            baseline.columns.allSatisfy { $0.nativeType == "BIGINT" } &&
            DuckDBStructureCreateAdmission.validBaselineShape(ordinary)
    }

    static func payload(_ baseline: StructureBaseline) -> String? {
        guard validBaselineShape(baseline) else { return nil }
        return baseline.columns.first(where: \.nullable)?.name
    }

    static func validDraft(_ draft: StructureDraft, for baseline: StructureBaseline) -> Bool {
        guard let column = payload(baseline), let newName = draft.changes?.first?.renameTo,
              draft.valid, draft == self.draft(column: column, newName: newName) else { return false }
        return !baseline.columns.contains { folded($0.name) == folded(newName) }
    }

    static func matchesPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        guard validDraft(draft, for: baseline), let change = draft.changes?.first, let newName = change.renameTo,
              let catalog = baseline.duckDBCatalog, plan.baselineId.utf8.elementsEqual(baseline.id.utf8),
              plan.target == baseline.target, plan.sql.count == 1, plan.risks == [risk], plan.destructive != true,
              plan.resultTarget == nil, !plan.droppedTarget, plan.consequences.isEmpty, plan.validationChecks.isEmpty else { return false }
        func quote(_ name: String) -> String { "\"" + name.replacingOccurrences(of: "\"", with: "\"\"") + "\"" }
        let qualified = [catalog, plan.target.schema, plan.target.table].map(quote).joined(separator: ".")
        let sql = "ALTER TABLE \(qualified) RENAME COLUMN \(quote(change.name)) TO \(quote(newName));"
        return plan.sql[0].utf8.elementsEqual(sql.utf8)
    }

    static func observes(_ observed: StructureBaseline, target: StructureTarget, draft: StructureDraft,
                         original: StructureBaseline?) -> Bool {
        guard observed.valid, validBaselineShape(observed), observed.target == target,
              let change = draft.changes?.first, let newName = change.renameTo,
              let index = observed.columns.firstIndex(where: \.nullable),
              StructureTarget.sameIdentifier(observed.columns[index].name, newName) else { return false }
        var before = observed
        before.columns[index].name = change.name
        guard validDraft(draft, for: before) else { return false }
        guard let original else { return true }
        return validDraft(draft, for: original) && original.target == observed.target &&
            original.duckDBColumnRenameTableIdentity == observed.duckDBColumnRenameTableIdentity &&
            original.duckDBCatalog?.utf8.elementsEqual(observed.duckDBCatalog?.utf8 ?? "".utf8) == true &&
            original.fingerprint != observed.fingerprint &&
            StructureTarget.intentBytes(original.columns) == StructureTarget.intentBytes(before.columns) &&
            StructureTarget.intentBytes(original.keys) == StructureTarget.intentBytes(observed.keys)
    }
}
