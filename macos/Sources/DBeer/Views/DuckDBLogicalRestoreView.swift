import SwiftUI

struct DuckDBLogicalRestoreView: View {
    @ObservedObject var model: DuckDBLogicalRestoreModel
    let save: () -> Void
    let close: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text("Restore DuckDB Logical Backup").font(.headline)
            LabeledContent("Backup Folder") { Text(model.package.path).textSelection(.enabled) }
            switch model.status {
            case .ready, .reviewing:
                ProgressView("Reviewing the backup manifest…")
            case .reviewed(let review):
                Grid(alignment: .leading, horizontalSpacing: 24, verticalSpacing: 6) {
                    SwiftUI.GridRow {
                        Text("Table").fontWeight(.semibold)
                        Text("Rows").fontWeight(.semibold).gridColumnAlignment(.trailing)
                    }
                    ForEach(review.tables) { table in
                        SwiftUI.GridRow {
                            Text(table.name)
                            Text(table.rowCount.formatted()).monospacedDigit()
                        }
                    }
                }
                if let objects = review.objects {
                    if objects.sequences > 0 { LabeledContent("Sequences", value: objects.sequences.formatted()) }
                    if objects.enumTypes > 0 { LabeledContent("Enum types", value: objects.enumTypes.formatted()) }
                    if objects.views > 0 { LabeledContent("Views", value: objects.views.formatted()) }
                    if objects.defaults > 0 { LabeledContent("Column defaults", value: objects.defaults.formatted()) }
                    if objects.generated > 0 { LabeledContent("Generated columns", value: objects.generated.formatted()) }
                }
                Text("DBeer verifies the table data and restores it into a new DuckDB file.")
                    .foregroundStyle(.secondary)
            case .applying(let destination):
                LabeledContent("Destination") { Text(destination).textSelection(.enabled) }
                ProgressView("Verifying data and restoring the database…")
            case .saved(let destination):
                Label("Database restored", systemImage: "checkmark.circle")
                Text(destination).textSelection(.enabled)
            case .failed(let message):
                Text(message).foregroundStyle(.red).textSelection(.enabled)
            case .unknown(let destination):
                Text("Restore publication could not be verified. Inspect the selected destination before trying again.")
                Text(destination).textSelection(.enabled)
            }
            HStack {
                Spacer()
                Button(closeTitle, action: close).disabled(model.isApplying)
                if model.canApply {
                    Button("Save as New Database…", action: save).keyboardShortcut(.defaultAction)
                }
            }
        }
        .padding(24)
        .frame(minWidth: 460, idealWidth: 540, maxWidth: 620)
        .interactiveDismissDisabled(model.isApplying)
        .task { await model.review() }
    }

    private var closeTitle: String {
        switch model.status {
        case .saved, .failed, .unknown: "Done"
        default: "Cancel"
        }
    }
}
