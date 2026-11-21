import SwiftUI

struct DuckDBBackupView: View {
    @ObservedObject var model: DuckDBBackupModel
    let close: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text("DuckDB Backup").font(.headline)
            LabeledContent("Source", value: model.source)
            LabeledContent("Destination") {
                Text(model.destination).textSelection(.enabled)
            }
            switch model.status {
            case .ready, .copying:
                ProgressView("Copying and verifying the backup…")
            case .stopping:
                ProgressView("Stopping the backup…")
            case .saved:
                Label("Backup saved", systemImage: "checkmark.circle")
            case .failed(let message):
                Text(message).foregroundStyle(.red).textSelection(.enabled)
            }
            HStack {
                Spacer()
                if model.working {
                    Button("Stop") { Task { await model.stop() } }
                        .disabled(model.status != .copying)
                } else {
                    Button("Done", action: close).keyboardShortcut(.defaultAction)
                }
            }
        }
        .padding(24)
        .frame(minWidth: 440)
        .interactiveDismissDisabled(model.working)
        .task { await model.start() }
    }
}
