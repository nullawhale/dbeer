import SwiftUI

struct DuckDBParquetPreviewView: View {
    @ObservedObject var model: DuckDBParquetPreviewModel
    let close: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text(model.file.lastPathComponent).font(.headline).textSelection(.enabled)
            switch model.state {
            case .ready, .loading:
                ProgressView("Reading Parquet…")
            case .result(let result):
                ResultTableView(columns: result.columns, rows: result.rows, nativeValues: result.nativeValues)
                    .frame(minHeight: 240)
                Text(result.hasMore ? "Showing the first 100 rows." : "\(result.rows.count) rows")
                    .font(.callout).appSecondaryText()
            case .failed(let error):
                Text(error).foregroundStyle(.red).textSelection(.enabled)
            }
            HStack {
                Spacer()
                if model.isWorking {
                    Button("Stop") { Task { await model.stop() } }.keyboardShortcut(.cancelAction)
                } else {
                    Button("Done", action: close).keyboardShortcut(.defaultAction)
                }
            }
        }.padding(24).frame(minWidth: 520)
            .interactiveDismissDisabled(model.isWorking)
            .task { await model.load() }
    }
}
