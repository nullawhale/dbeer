import SwiftUI

struct DuckDBStructureInspectionView: View {
    let comparisons: [DuckDBInspectionComparison]
    let result: DuckDBInspectionResult?
    let canInspect: Bool
    let inspect: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Button("Inspect Current Structures", action: inspect).controlHover().disabled(!canInspect)
                .help("Read the catalog of the original file. An unavailable session must be retired before opening another one.")
            if let result, result.objects.count == comparisons.count {
                Text("This snapshot shows the current definitions. Matching definitions cannot establish which transaction ran. The execution report is unchanged.")
                    .font(.caption).foregroundStyle(.orange)
                ForEach(comparisons.indices, id: \.self) { i in
                    let comparison = comparisons[i]
                    let current = result.objects[i]
                    DisclosureGroup("main." + comparison.table + " · " + comparison.label(for: current)) {
                        if let before = comparison.before { definition("Before review", before) }
                        if let planned = comparison.planned { definition("Planned", planned) }
                        else { Text("Planned absence").font(.caption.weight(.medium)) }
                        if let observed = current.definition { definition("Observed", observed) }
                    }
                }
            }
        }
    }

    private func definition(_ title: String, _ value: DuckDBInspectedDefinition) -> some View {
        VStack(alignment: .leading, spacing: 3) {
            Text(title).font(.caption.weight(.medium))
            if let type = value.duckDBEnum, let dictionary = type.dictionary {
                Text("Type main." + type.name + " and column " + type.column + " · " + dictionary)
            }
            if let text = value.duckDBComments?.table { Text("Table comment · “" + text + "”") }
            ForEach(value.columns.indices, id: \.self) { i in
                let c = value.columns[i]
                Text(c.name + " · " + c.nativeType + (c.nullable ? " · nullable" : " · required") +
                     (c.defaultExpression.map { " · default " + $0 } ?? "") +
                     (c.duckDBGeneratedExpression.map { " · generated " + $0 } ?? ""))
                if let comments = value.duckDBComments, let text = comments.columns[i] { Text("Column comment · “" + text + "”") }
            }
            ForEach(value.keys.indices, id: \.self) { i in
                let key = value.keys[i]
                Text(key.kind + " · " + key.columns.joined(separator: ", ") +
                     (key.reference.map { " → " + $0.table + " (" + (key.referenceColumns ?? []).joined(separator: ", ") + ")" } ?? ""))
            }
            ForEach(value.indexes.indices, id: \.self) { i in
                let index = value.indexes[i]
                Text((index.unique ? "Unique ART " : "ART ") + index.name + " · " + index.displayARTTerms.joined(separator: ", "))
            }
            if let views = value.duckDBViews {
                if views.isEmpty { Text("No views in this database") }
                ForEach(views, id: \.name) { view in
                    Text("View main." + view.name + " → main." + view.table + " (" + view.columns.joined(separator: ", ") + ")")
                    Text(view.definitionDigest).font(.caption.monospaced()).foregroundStyle(.secondary)
                }
            }
        }.font(.caption).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading)
    }
}
