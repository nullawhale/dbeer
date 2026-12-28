import Foundation

enum DuckDBPayloadWidenAdmission {
    static let capability = "duckdbPayloadWidenV1"
    static let limitation = "Widen one nullable BIGINT payload to DECIMAL(38,0) on a plain two-column table."
    static let risk = "This rewrites the payload storage."
    private static let originalRisk = risk + " BIGINT-only Grid editing becomes unavailable for the converted table."

    static func valueColumn(_ baseline: StructureBaseline) -> String? {
        baseline.columns.first(where: \.nullable)?.name
    }

    static func validBaselineShape(_ baseline: StructureBaseline) -> Bool {
        guard baseline.engine == "duckdb", DuckDBARTIndexAdmission.target(baseline.target),
              let catalog = baseline.duckDBCatalog, (1...256).contains(catalog.utf8.count), !catalog.utf8.contains(0),
              baseline.duckDBPayloadWidenTableIdentity.map(StructureBaseline.digest) == true,
              baseline.duckDBARTIndexTableIdentity == nil, baseline.duckDBColumnAppendTableIdentity == nil, baseline.advanced == nil,
              baseline.mariaDBNumericRebuildAvailable == nil, baseline.mariaDBMixedRebuildAvailable == nil,
              baseline.mariaDBTimestampHistory == nil, baseline.mariaDBTimestampHistoryAppendAvailable == nil,
              baseline.dependencyProof == false, baseline.limitations == [limitation], baseline.indexes == [],
              baseline.columns.count == 2,
              let key = baseline.columns.first(where: { !$0.nullable }),
              let payload = baseline.columns.first(where: \.nullable),
              key.name.lowercased() != payload.name.lowercased(),
              DuckDBARTIndexAdmission.identifier(key.name), DuckDBARTIndexAdmission.identifier(payload.name),
              key == .init(name: key.name, nativeType: "BIGINT", nullable: false, canModify: false),
              ["BIGINT", "DECIMAL(38,0)"].contains(payload.nativeType),
              payload == .init(name: payload.name, nativeType: payload.nativeType, nullable: true, canModify: false)
        else { return false }
        return baseline.keys == [.init(kind: "primary", name: "PRIMARY", columns: [key.name], supported: false)]
    }

    static func draft(column: String, scale: Int? = nil) -> StructureDraft {
        .init(columns: [], changes: [.init(name: column, type: .init(kind: "numeric", precision: 38, scale: scale))])
    }

    static func admitsLoad(_ baseline: StructureBaseline) -> Bool {
        validBaselineShape(baseline) && baseline.columns.allSatisfy { $0.nativeType == "BIGINT" }
    }

    static func validDraft(_ draft: StructureDraft, for baseline: StructureBaseline) -> Bool {
        guard admitsLoad(baseline), let column = valueColumn(baseline) else { return false }
        return exactDraft(draft, column: column)
    }

    private static func exactDraft(_ draft: StructureDraft, column: String) -> Bool {
        let scale = draft.changes?.first?.type?.scale
        return draft.valid && (scale == nil || scale == 0) && draft == self.draft(column: column, scale: scale)
    }

    static func matchesPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        guard validDraft(draft, for: baseline), let catalog = baseline.duckDBCatalog, let column = valueColumn(baseline),
              plan.baselineId.utf8.elementsEqual(baseline.id.utf8), plan.target == baseline.target,
              plan.sql.count == 1, plan.risks == [risk] || plan.risks == [originalRisk], plan.destructive != true,
              plan.resultTarget == nil, !plan.droppedTarget, plan.consequences.isEmpty, plan.validationChecks.isEmpty else { return false }
        func quote(_ name: String) -> String { "\"" + name.replacingOccurrences(of: "\"", with: "\"\"") + "\"" }
        let target = [catalog, plan.target.schema, plan.target.table].map(quote).joined(separator: ".")
        let payload = quote(column)
        let expected = "ALTER TABLE \(target) ALTER COLUMN \(payload) TYPE DECIMAL(38,0) USING CAST(\(payload) AS DECIMAL(38,0));"
        return plan.sql[0].utf8.elementsEqual(expected.utf8)
    }

    static func observes(_ observed: StructureBaseline, target: StructureTarget, draft: StructureDraft,
                         original: StructureBaseline?) -> Bool {
        guard observed.valid, validBaselineShape(observed), observed.target == target, let column = valueColumn(observed),
              observed.columns.first(where: \.nullable)?.nativeType == "DECIMAL(38,0)",
              exactDraft(draft, column: column) else { return false }
        guard let original else { return true }
        var expected = original.columns
        guard validDraft(draft, for: original), let payload = expected.firstIndex(where: \.nullable) else { return false }
        expected[payload].nativeType = "DECIMAL(38,0)"
        return original.target == observed.target && expected == observed.columns && original.keys == observed.keys &&
            original.duckDBCatalog?.utf8.elementsEqual(observed.duckDBCatalog?.utf8 ?? "".utf8) == true &&
            original.duckDBPayloadWidenTableIdentity == observed.duckDBPayloadWidenTableIdentity
    }
}
