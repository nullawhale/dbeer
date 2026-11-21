import Foundation

enum DuckDBColumnAppendAdmission {
    static let capability = "duckdbColumnAppendV1"
    static let limitation = "Append one nullable BIGINT column with no default to a plain two-column table."
    static let risk = "Existing rows receive NULL in the new column. Apply verifies the original table and exact values. BIGINT Grid editing is unavailable after the append."

    static func target(_ target: StructureTarget) -> Bool {
        target.schema == "main" && StructureTarget.identifier(target.table) && !target.create && target.reconcile == nil
    }

    private static func folded(_ name: String) -> [UInt8] {
        name.utf8.map { (65...90).contains($0) ? $0 + 32 : $0 }
    }

    static func validBaselineShape(_ baseline: StructureBaseline) -> Bool {
        let columns = baseline.columns
        guard baseline.engine == "duckdb", target(baseline.target),
              let catalog = baseline.duckDBCatalog, (1...256).contains(catalog.utf8.count), !catalog.utf8.contains(0),
              baseline.duckDBColumnAppendTableIdentity.map(StructureBaseline.digest) == true,
              baseline.duckDBPayloadWidenTableIdentity == nil, baseline.duckDBARTIndexTableIdentity == nil,
              baseline.advanced == nil, baseline.dependencyProof == false,
              baseline.mariaDBNumericRebuildAvailable == nil, baseline.mariaDBMixedRebuildAvailable == nil,
              baseline.mariaDBTimestampHistory == nil, baseline.mariaDBTimestampHistoryAppendAvailable == nil,
              baseline.limitations == [limitation], baseline.indexes == [], (2...3).contains(columns.count),
              Set(columns.map { folded($0.name) }).count == columns.count,
              let keys = baseline.keys, keys.count == 1, let key = keys.first, key.columns.count == 1, let primary = key.columns.first,
              key == .init(kind: "primary", name: "PRIMARY", columns: [primary], supported: false),
              columns.prefix(2).contains(where: { StructureTarget.sameIdentifier($0.name, primary) }) else { return false }
        return columns.allSatisfy { column in
            StructureTarget.identifier(column.name) &&
                column == .init(name: column.name, nativeType: "BIGINT",
                    nullable: !StructureTarget.sameIdentifier(column.name, primary), canModify: false)
        }
    }

    static func draft(name: String) -> StructureDraft {
        .init(columns: [.init(name: name, type: .init(kind: "bigint"), nullable: true, default: .init(kind: "none"))])
    }

    static func admitsLoad(_ baseline: StructureBaseline) -> Bool {
        baseline.columns.count == 2 && validBaselineShape(baseline)
    }

    static func validDraft(_ draft: StructureDraft, for baseline: StructureBaseline) -> Bool {
        guard admitsLoad(baseline), let column = draft.columns.first, draft.valid,
              draft == self.draft(name: column.name) else { return false }
        return !baseline.columns.contains { folded($0.name) == folded(column.name) }
    }

    static func matchesPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        guard validDraft(draft, for: baseline), let catalog = baseline.duckDBCatalog, let column = draft.columns.first,
              plan.baselineId.utf8.elementsEqual(baseline.id.utf8), plan.target == baseline.target,
              plan.sql.count == 1, plan.risks == [risk], plan.destructive != true, plan.resultTarget == nil,
              !plan.droppedTarget, plan.consequences.isEmpty, plan.validationChecks.isEmpty else { return false }
        func quote(_ name: String) -> String { "\"" + name.replacingOccurrences(of: "\"", with: "\"\"") + "\"" }
        let qualified = [catalog, plan.target.schema, plan.target.table].map(quote).joined(separator: ".")
        let expected = "ALTER TABLE \(qualified) ADD COLUMN \(quote(column.name)) BIGINT;"
        return plan.sql[0].utf8.elementsEqual(expected.utf8)
    }

    static func observes(_ observed: StructureBaseline, target: StructureTarget, draft: StructureDraft,
                         original: StructureBaseline?) -> Bool {
        guard observed.valid, validBaselineShape(observed), observed.target == target, observed.columns.count == 3,
              let column = draft.columns.first,
              StructureTarget.sameIdentifier(column.name, observed.columns[2].name) else { return false }
        guard let original else {
            // The workspace callback receives an outcome already matched against the original baseline.
            var prefix = observed
            prefix.columns.removeLast()
            return validDraft(draft, for: prefix)
        }
        guard validDraft(draft, for: original), original.target == observed.target, original.fingerprint != observed.fingerprint,
              original.duckDBColumnAppendTableIdentity == observed.duckDBColumnAppendTableIdentity,
              original.duckDBCatalog?.utf8.elementsEqual(observed.duckDBCatalog?.utf8 ?? "".utf8) == true else { return false }
        return StructureTarget.intentBytes(original.columns) == StructureTarget.intentBytes(Array(observed.columns.prefix(2))) &&
            StructureTarget.intentBytes(original.keys) == StructureTarget.intentBytes(observed.keys)
    }
}
