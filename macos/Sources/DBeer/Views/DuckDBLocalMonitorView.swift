import SwiftUI

struct DuckDBLocalMonitorView: View {
    let metrics: DuckDBLocalMonitor?
    let notice: String?
    let busy: Bool

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 18) {
                if let notice {
                    Label(notice, systemImage: "exclamationmark.triangle")
                        .foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true)
                }
                if let metrics {
                    activity(metrics)
                    HStack(alignment: .top, spacing: 16) {
                        memory(metrics)
                        storage(metrics)
                    }
                    Label(DuckDBLocalMonitor.notice, systemImage: "info.circle")
                        .font(.callout).appSecondaryText().fixedSize(horizontal: false, vertical: true)
                } else if !busy && notice == nil {
                    Text("Refresh to collect local DuckDB resource usage.").appSecondaryText()
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(20)
            .textSelection(.enabled)
        }
        .accessibilityIdentifier("duckDBLocalMonitor")
    }

    private func activity(_ metrics: DuckDBLocalMonitor) -> some View {
        GroupBox {
            VStack(alignment: .leading, spacing: 12) {
                HStack(spacing: 24) {
                    count("Connections", value: String(metrics.connections))
                    count("SQL reads in progress", value: String(metrics.activeReads))
                    count("Worker thread limit", value: String(metrics.threadLimit))
                    count("Reviewed writer", value: metrics.reviewedWrites ?
                          (metrics.writerReserved ? "Reserved" : "Available") : "Read-only")
                }
                Divider()
                Text("Connections include open tabs and background work on this file. Reads include SQL being streamed to the app. A reserved writer may still be verifying a change.")
                    .font(.caption).appSecondaryText().fixedSize(horizontal: false, vertical: true)
            }.padding(10)
        } label: { Label("Local Activity", systemImage: "waveform.path.ecg").font(.headline) }
    }

    private func count(_ title: String, value: String) -> some View {
        VStack(alignment: .leading, spacing: 5) {
            Text(title).font(.callout).appSecondaryText()
            Text(value).font(.title2.weight(.medium)).monospacedDigit()
        }.frame(maxWidth: .infinity, alignment: .leading)
    }

    private func memory(_ metrics: DuckDBLocalMonitor) -> some View {
        GroupBox {
            VStack(alignment: .leading, spacing: 12) {
                count("Tracked memory", value: bytes(metrics.memoryBytes))
                Divider()
                LabeledContent("Table buffers", value: bytes(metrics.tableMemoryBytes))
                LabeledContent("ART indexes", value: bytes(metrics.indexMemoryBytes))
                LabeledContent("Other allocations", value: bytes(metrics.memoryBytes - metrics.tableMemoryBytes - metrics.indexMemoryBytes))
                LabeledContent("Temporary storage", value: bytes(metrics.temporaryBytes))
                Text("DuckDB reports allocations for this database instance. Process memory can include additional allocations.")
                    .font(.caption).appSecondaryText().fixedSize(horizontal: false, vertical: true)
            }.monospacedDigit().padding(10)
        } label: { Label("Memory", systemImage: "memorychip").font(.headline) }
    }

    private func storage(_ metrics: DuckDBLocalMonitor) -> some View {
        GroupBox {
            VStack(alignment: .leading, spacing: 12) {
                count("Database file", value: bytes(metrics.fileBytes))
                Divider()
                LabeledContent("Write-ahead log", value: metrics.walPresent ? bytes(metrics.walBytes) : "No WAL file")
                LabeledContent("Block size", value: bytes(metrics.blockBytes))
                LabeledContent("Allocated blocks", value: metrics.totalBlocks.formatted())
                LabeledContent("Reusable blocks", value: metrics.freeBlocks.formatted())
                Text("File sizes include headers. DuckDB can reuse free blocks inside the database file without reducing its size.")
                    .font(.caption).appSecondaryText().fixedSize(horizontal: false, vertical: true)
            }.monospacedDigit().padding(10)
        } label: { Label("Storage", systemImage: "internaldrive").font(.headline) }
    }

    private func bytes(_ value: Int64) -> String {
        let formatter = ByteCountFormatter()
        formatter.countStyle = .file
        formatter.includesActualByteCount = true
        formatter.allowsNonnumericFormatting = false
        return formatter.string(fromByteCount: value)
    }
}
