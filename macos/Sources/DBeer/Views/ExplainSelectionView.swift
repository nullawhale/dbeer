import SwiftUI

struct ExplainSelectionView: View {
    let draft: ExplainBatchDraft
    let completion: (Set<Int>, String, ExplainPlanKind?) -> Void
    @Environment(\.dismiss) private var dismiss
    private var selected: SwiftUI.State<Set<Int>>
    private var targetID: SwiftUI.State<String>
    private var planChoice = SwiftUI.State(initialValue: "default")

    init(draft: ExplainBatchDraft, completion: @escaping (Set<Int>, String, ExplainPlanKind?) -> Void) {
        self.draft = draft
        self.completion = completion
        selected = SwiftUI.State(initialValue: Set(draft.statements.filter(\.selectedByDefault).map(\.id)))
        targetID = SwiftUI.State(initialValue: draft.defaultTargetID)
    }

    private var target: ExplainBatchTarget? { draft.targets.first { $0.id == targetID.wrappedValue } }
    private var duckDBTarget: Bool { target?.profile.engine == .duckdb }
    private var chosen: Set<Int> {
        guard duckDBTarget else { return selected.wrappedValue }
        return selected.wrappedValue.intersection(draft.statements.filter { $0.action == .plan }.map(\.id))
    }

    private func actionTitle(_ statement: ExplainBatchStatement) -> String {
        if statement.action == .plan {
            return draft.mode.title(engine: target?.profile.engine ?? draft.sourceProfileBinding.profile.engine)
        }
        return duckDBTarget ? "Unavailable for DuckDB Explain" : "Execute setup command"
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("\(draft.mode.title(engine: target?.profile.engine ?? draft.sourceProfileBinding.profile.engine)) · Choose Statements").font(.title2)
            Text(duckDBTarget ?
                 "Choose read queries. DuckDB reviews each selected query separately in document order on the selected connection." :
                 "Statements run in original document order. Each operation receives a separate review. Setup commands run only when you select them.")
                .font(.callout).appSecondaryText()
            Picker("Target SQL session", selection: targetID.projectedValue) {
                ForEach(draft.targets) { target in Text(target.title).tag(target.id) }
            }.controlHover()
            if let target {
                Text(target.profile.endpointDescription + " · " + (target.transactionStatus?.rawValue ?? "new session"))
                    .font(.caption).appSecondaryText()
            }
            if let sessionID = target?.sessionID {
                Text("Session: " + sessionID).font(.caption).appSecondaryText().textSelection(.enabled)
            }
            if target?.profile.engine == .postgresql {
                Picker("PostgreSQL plan", selection: planChoice.projectedValue) {
                    Text("Server default").tag("default")
                    Text("Custom · bound values").tag("custom")
                    if draft.mode == .plan { Text("Generic · PostgreSQL 16+ · value independent").tag("generic") }
                }.controlHover()
            }
            ScrollView {
                VStack(alignment: .leading, spacing: 10) {
                    ForEach(draft.statements) { statement in
                        Toggle(isOn: Binding(get: { chosen.contains(statement.id) }, set: {
                            if $0 { selected.wrappedValue.insert(statement.id) } else { selected.wrappedValue.remove(statement.id) }
                        })) {
                            VStack(alignment: .leading, spacing: 3) {
                                Text("Line \(statement.line) · \(actionTitle(statement))").font(.callout)
                                Text(statement.sql).font(.system(.caption, design: .monospaced)).lineLimit(3).textSelection(.enabled)
                            }
                        }.toggleStyle(.checkbox).controlHover().disabled(duckDBTarget && statement.action != .plan)
                    }
                }.padding(4)
            }.frame(minHeight: 120, maxHeight: 380)
            if duckDBTarget {
                Text("Each query receives its own named bindings. Analyze asks for confirmation before running each read.")
                    .font(.caption).appSecondaryText()
            } else if target?.profile.engine.hasEngineDiagnostics == true {
                Text(target?.profile.engine == .cassandra ?
                    "Trace Read executes the selected read after separate confirmation. Only its first server page is requested; trace events are a bounded, eventually recorded observation. Estimated plans, parameters and setup commands are unavailable." :
                    "Query Planner collects planning evidence. Execution Statistics executes the selected read after separate confirmation. Parameters and setup commands are unavailable.")
                    .font(.caption).appSecondaryText()
            } else {
                Text("Parameter values are requested next and sent as typed bindings. Generic plans use their types without planning for the entered values.")
                    .font(.caption).appSecondaryText()
            }
            HStack {
                Button("Cancel") { dismiss() }.controlHover().keyboardShortcut(.cancelAction)
                Spacer()
                Button("Continue") {
                    let kind = target?.profile.engine == .postgresql ? ExplainPlanKind(rawValue: planChoice.wrappedValue) : nil
                    completion(chosen, targetID.wrappedValue, kind)
                }.controlHover().keyboardShortcut(.defaultAction).disabled(chosen.isEmpty || target == nil)
            }
        }.padding(20).frame(width: 680)
            .background(AppPalette.background).tint(AppPalette.accent).focusEffectDisabled()
            .accessibilityElement(children: .contain).accessibilityIdentifier("explainSelection")
    }
}
