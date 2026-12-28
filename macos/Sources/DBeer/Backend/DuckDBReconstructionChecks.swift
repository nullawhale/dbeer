import Foundation

extension DuckDBReconstructionAdmission {
    static let checksCapability = "duckdbReconstructionChecksV1"

    static func canCheck(_ draft: StructureDraft) -> Bool {
        if let key = keyEdit(draft) { return key.action != "drop" }
        return validColumnDraft(draft) && draft.changes?.contains {
            $0.type != nil || $0.drop == true || $0.nullable == false
        } == true
    }

    /// Rebuild the disclosures from typed intent before allowing a validation read.
    static func checks(_ baseline: StructureBaseline, _ draft: StructureDraft) -> [StructureValidationCheck] {
        guard let catalog = baseline.duckDBCatalog, validDraft(draft, for: baseline), canCheck(draft) else { return [] }
        func quote(_ name: String) -> String {
            "\"" + name.replacingOccurrences(of: "\"", with: "\"\"", options: .literal) + "\""
        }
        func table(_ target: StructureTarget) -> String {
            [catalog, target.schema, target.table].map(quote).joined(separator: ".")
        }
        let source = table(baseline.target)
        let count = "SELECT system.main.count(*) FROM " + source + " WHERE "
        var result: [StructureValidationCheck] = []
        func add(_ kind: String, _ summary: String, _ sql: String) {
            result.append(.init(id: "duckdb-\(kind)-\(result.count + 1)", summary: summary, sql: sql,
                risks: ["This read can scan the entire table. Apply rechecks the original rows and constraints separately."]))
        }
        if let key = keyEdit(draft), let columns = key.columns {
            let names = columns.map(quote)
            let nonnull = names.map { $0 + " IS NOT NULL" }.joined(separator: " AND ")
            if key.kind == "foreign" {
                guard let target = key.reference, let parents = key.referenceColumns,
                      parents.count == names.count else { return [] }
                let match = zip(parents, names).map { "p." + quote($0.0) + " = c." + $0.1 }.joined(separator: " AND ")
                add("foreign", "Count complete foreign keys with no matching parent.",
                    "SELECT system.main.count(*) FROM " + source + " AS c WHERE " + nonnull +
                        " AND NOT EXISTS (SELECT 1 FROM " + table(target) + " AS p WHERE " + match + ")")
            } else {
                add("unique", "Count all rows in duplicate non-NULL key groups.",
                    "SELECT system.main.count(*) FROM (SELECT system.main.count(*) OVER (PARTITION BY " +
                        names.joined(separator: ", ") + ") AS copies FROM " + source + " WHERE " + nonnull +
                        ") AS grouped_keys WHERE copies > 1")
            }
            return result
        }
        for change in draft.changes ?? [] {
            let name = quote(change.name)
            if change.drop == true {
                add("drop", "Count non-NULL values that dropping " + name + " will discard.", count + name + " IS NOT NULL")
                continue
            }
            if let type = change.type {
                guard let native = DuckDBAppendColumnType.nativeType(type),
                      let old = baseline.columns.first(where: { $0.name.utf8.elementsEqual(change.name.utf8) }) else { return [] }
                add("cast", "Count values in " + name + " that overflow or change when converted to " + native + ".",
                    count + "TRY_CAST(TRY_CAST(" + name + " AS " + native + ") AS " + old.nativeType + ") IS DISTINCT FROM " + name)
            }
            if change.nullable == false {
                add("required", "Count NULL values that violate the new requirement on " + name + ".", count + name + " IS NULL")
            }
        }
        return result
    }

    static func matchesChecks(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        if plan.validationChecks.isEmpty { return true }
        return StructureTarget.intentBytes(plan.validationChecks) == StructureTarget.intentBytes(checks(baseline, draft))
    }
}
