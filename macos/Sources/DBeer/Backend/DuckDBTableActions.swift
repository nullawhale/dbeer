import Foundation

enum DuckDBTableActions {
    static let capability = "duckdbTableActionsV1"
    static let limitation = "Review one table rename or removal. DuckDB checks the original file, table definition and every row before applying the change."
    static let renameRisk = "The original name will no longer resolve. Update any external queries that use it."
    static let dropRisk = "This permanently removes the table, its constraints and all of its rows. DuckDB will refuse the removal if it finds dependencies."
    static let indexesRisk = "All listed ART indexes belong to this table and will also be removed."

    static func validBaseline(_ baseline: StructureBaseline) -> Bool {
        guard baseline.limitations.count == 2, baseline.limitations[0] == limitation,
              let keys = baseline.keys, !keys.contains(where: { $0.kind == "foreign" }) else { return false }
        let count = baseline.limitations[1].split(separator: " ")
        guard count.count == 3, let rows = Int(count[1]), (0...1000).contains(rows),
              baseline.limitations[1] == (rows == 1 ? "Reviewed 1 row." : "Reviewed \(rows) rows.") else { return false }
        var shape = baseline
        shape.limitations = [keys.first?.kind == "primary" ? DuckDBReconstructionAdmission.limitation :
            DuckDBReconstructionAdmission.keylessLimitation]
        return DuckDBReconstructionAdmission.validBaselineShape(shape)
    }

    static func rename(_ name: String) -> StructureDraft {
        .init(columns: [], allowDestructive: true, renameTable: name, authoringVersion: 2)
    }

    static var drop: StructureDraft {
        .init(columns: [], allowDestructive: true, authoringVersion: 4, dropTable: true)
    }

    static func validIntent(_ draft: StructureDraft, target: StructureTarget) -> Bool {
        guard draft.valid, DuckDBColumnAppendAdmission.target(target) else { return false }
        if draft.dropTable { return draft == drop }
        guard let name = draft.renameTable,
              DuckDBReconstructionAdmission.folded(name) != DuckDBReconstructionAdmission.folded(target.table) else { return false }
        return draft == rename(name)
    }

    static func validDraft(_ draft: StructureDraft, for baseline: StructureBaseline) -> Bool {
        validBaseline(baseline) && validIntent(draft, target: baseline.target) &&
            (draft.dropTable || baseline.indexes == [])
    }

    static func matchesPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        guard validDraft(draft, for: baseline), let catalog = baseline.duckDBCatalog,
              plan.valid, plan.destructive == true, plan.droppedTarget == draft.dropTable,
              plan.baselineId.utf8.elementsEqual(baseline.id.utf8), plan.target == baseline.target, plan.sql.count == 1,
              plan.consequences.isEmpty, plan.validationChecks.isEmpty else { return false }
        func quote(_ name: String) -> String { "\"" + name.replacingOccurrences(of: "\"", with: "\"\"", options: .literal) + "\"" }
        let qualified = [catalog, plan.target.schema, plan.target.table].map(quote).joined(separator: ".")
        var risks = [baseline.limitations[1]]
        let expected: String
        if let name = draft.renameTable {
            guard plan.resultTarget == StructureTarget(schema: plan.target.schema, table: name, create: false) else { return false }
            expected = "ALTER TABLE " + qualified + " RENAME TO " + quote(name) + ";"
            risks.append(renameRisk)
        } else {
            guard plan.resultTarget == nil else { return false }
            expected = "DROP TABLE " + qualified + " RESTRICT;"
            risks.append(dropRisk)
            if baseline.indexes?.isEmpty == false { risks.append(indexesRisk) }
        }
        return plan.sql[0].utf8.elementsEqual(expected.utf8) && plan.risks == risks
    }

    static func observes(_ observed: StructureBaseline, target: StructureTarget, draft: StructureDraft,
                         original: StructureBaseline?) -> Bool {
        guard observed.valid, validBaseline(observed), validIntent(draft, target: target),
              let name = draft.renameTable, observed.indexes == [],
              observed.target == StructureTarget(schema: target.schema, table: name, create: false) else { return false }
        guard let original else { return true }
        guard original.target == target, validDraft(draft, for: original),
              original.fingerprint != observed.fingerprint else { return false }
        var expected = original
        expected.id = observed.id
        expected.target = observed.target
        expected.fingerprint = observed.fingerprint
        return StructureTarget.intentBytes(expected) == StructureTarget.intentBytes(observed)
    }

    static func matchesReceipt(_ outcome: StructureOutcome, plan: StructurePlan, draft: StructureDraft,
                               original: StructureBaseline) -> Bool {
        guard matchesPlan(plan, draft, original), outcome.valid, outcome.steps.count == 1,
              outcome.droppedTarget == (outcome.state == "applied" && draft.dropTable) else { return false }
        if outcome.state != "applied" {
            return outcome.observed == nil && outcome.state != "partiallyApplied" &&
                (outcome.state == "applying" || outcome.state == "cancelled" || outcome.refreshError?.isEmpty == false)
        }
        guard outcome.steps[0].state == "applied" else { return false }
        if let error = outcome.refreshError {
            return !error.isEmpty && outcome.observed == nil && outcome.steps[0].message?.isEmpty == false
        }
        guard outcome.steps[0].message == nil else { return false }
        if draft.dropTable { return outcome.observed == nil }
        guard let observed = outcome.observed else { return false }
        return observes(observed, target: plan.target, draft: draft, original: original)
    }
}
