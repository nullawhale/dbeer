import Foundation

extension DuckDBReconstructionAdmission {
    static let viewsCapability = "duckdbReconstructionViewsV1"

    private static func projectionName(_ value: String) -> Bool {
        guard (1...63).contains(value.utf8.count), let first = value.utf8.first, (97...122).contains(first) else { return false }
        return value.utf8.dropFirst().allSatisfy { (97...122).contains($0) || (48...57).contains($0) || $0 == 95 }
    }

    static func validViews(_ base: StructureBaseline) -> Bool {
        guard let views = base.duckDBViews else { return true }
        return base.engine == "duckdb" && base.duckDBReconstructionTableIdentity != nil &&
            validViews(views, for: base.target.table, columns: base.columns)
    }

    static func validViews(_ views: [DuckDBReconstructionView], for table: String, columns: [StructureObservedColumn]) -> Bool {
        guard (1...16).contains(views.count) else { return false }
        let names = Set(views.map(\.name))
        for (i, view) in views.enumerated() {
            guard projectionName(view.name), projectionName(view.table),
                  i == 0 || views[i - 1].name < view.name,
                  !names.contains(view.table), folded(view.name) != folded(table),
                  StructureBaseline.digest(view.definitionDigest), (1...16).contains(view.columns.count),
                  Set(view.columns).count == view.columns.count, view.columns.allSatisfy(projectionName) else { return false }
            if folded(view.table) == folded(table) {
                guard view.table.utf8.elementsEqual(table.utf8), view.columns.allSatisfy({ name in
                    columns.contains { $0.name.utf8.elementsEqual(name.utf8) && $0.duckDBGeneratedExpression == nil }
                }) else { return false }
            }
        }
        return true
    }

    static func preservesViews(_ base: StructureBaseline, columns: [StructureObservedColumn], sources: [String?]) -> Bool {
        guard validViews(base), columns.count == sources.count else { return false }
        for view in base.duckDBViews ?? [] where view.table.utf8.elementsEqual(base.target.table.utf8) {
            for name in view.columns {
                guard let original = base.columns.first(where: { $0.name.utf8.elementsEqual(name.utf8) }),
                      let next = columns.firstIndex(where: { $0.name.utf8.elementsEqual(name.utf8) }),
                      sources[next]?.utf8.elementsEqual(name.utf8) == true,
                      StructureTarget.intentBytes(original) == StructureTarget.intentBytes(columns[next]) else { return false }
            }
        }
        return true
    }
}
