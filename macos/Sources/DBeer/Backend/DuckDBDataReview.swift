import CryptoKit
import Foundation

struct DuckDBDataReview: Codable, Equatable, Sendable {
    var outcome: String
    var modelDigest: String
    var reviewDigest: String
    var changes: ChangesRequest?
    var appliedCount: Int?

    // Length-prefixed UTF-8 keeps NULL, empty text, binary and canonically
    // equivalent but byte-distinct strings separate across the transport.
    static func digest(job: String, model: String, edits: ChangesRequest) -> String {
        var bytes = Data()
        func field(_ text: String) {
            bytes.append(contentsOf: "\(text.utf8.count):".utf8)
            bytes.append(contentsOf: text.utf8)
        }
        func count(_ n: Int) { bytes.append(contentsOf: "\(n);".utf8) }
        func cell(_ value: ChangeValue) {
            field(value.kind)
            if let text = value.value { field(text) }
        }
        field("duckdb-data-review-v1")
        field(job)
        field(model)
        field(edits.schema)
        field(edits.table)
        field(edits.sourceServerIdentity ?? "")
        count(edits.columns.count)
        for column in edits.columns {
            field(column.name)
            field(column.nativeType)
        }
        count(edits.changes.count)
        for change in edits.changes {
            field(change.kind)
            count(change.original?.count ?? 0)
            for original in change.original ?? [] { cell(original) }
            count(change.values?.count ?? 0)
            for assignment in change.values ?? [] {
                field(assignment.column)
                cell(assignment.value)
            }
        }
        return SHA256.hash(data: bytes).map { String(format: "%02x", $0) }.joined()
    }

    func valid(job: String, preview: Bool) -> Bool {
        guard DataComparisonRequest.digestValid(modelDigest), DataComparisonRequest.digestValid(reviewDigest) else { return false }
        if preview {
            guard outcome == "preview", appliedCount == nil, let changes, changes.duckDBDefaults == nil,
                  DuckDBReviewedWriteAdmission.admits(changes, supportsTypedRows: true, supportsScalarRows: true) else { return false }
            return reviewDigest == Self.digest(job: job, model: modelDigest, edits: changes)
        }
        guard changes == nil else { return false }
        switch outcome {
        case "applied": return (1...DuckDBReviewedWriteAdmission.maximumChanges).contains(appliedCount ?? 0)
        case "conflict", "unknown": return appliedCount == nil
        default: return false
        }
    }

    static func eligible(_ summary: DataComparisonSummary, _ pair: DataComparisonDescriptors, _ mappings: [DataComparisonMapping]) -> Bool {
        let diff = summary.comparison
        let columns = pair.target.columns
        guard summary.valid, pair.valid, summary.source.engine == .duckdb, pair.source.engine == .duckdb,
              summary.source.descriptorDigest == pair.source.digest, summary.target.descriptorDigest == pair.target.digest,
              diff.complete, diff.uncertainRows == 0, diff.ambiguousRows == 0, diff.schemaDifferenceCount == 0,
              (1...Int64(DuckDBReviewedWriteAdmission.maximumChanges)).contains(diff.reportRows),
              [diff.changedRows, diff.addedRows, diff.deletedRows].allSatisfy({ $0 <= diff.reportRows }),
              diff.reportRows == diff.changedRows + diff.addedRows + diff.deletedRows,
              diff.equalRows <= min(diff.leftRows, diff.rightRows),
              diff.equalRows + diff.deletedRows + diff.changedRows == diff.leftRows,
              diff.equalRows + diff.addedRows + diff.changedRows == diff.rightRows,
              summary.source.fullOriginals, summary.target.fullOriginals,
              summary.source.excludedColumns == 0, summary.target.excludedColumns == 0,
              columns.count <= DuckDBReviewedWriteAdmission.maximumColumns, columns == pair.source.columns,
              columns.indices.allSatisfy({ columns[$0].name.utf8.elementsEqual(pair.source.columns[$0].name.utf8) }),
              mappings.count == columns.count, mappings.count == summary.mappedColumns,
              Set(mappings.map { Data($0.source.utf8) }) == Set(columns.map { Data($0.name.utf8) }),
              mappings.allSatisfy({ $0.source.utf8.elementsEqual($0.target.utf8) }),
              DuckDBDataComparisonAdmission.mappings(mappings, descriptors: pair) else { return false }
        return true
    }

    func matches(_ summary: DataComparisonSummary, _ target: DataComparisonDescriptor) -> Bool {
        let columns = target.columns
        guard let changes, modelDigest == summary.modelDigest, changes.sourceServerIdentity == target.digest,
              changes.schema.utf8.elementsEqual(target.table.schema.utf8), changes.table.utf8.elementsEqual(target.table.name.utf8),
              changes.columns.count == columns.count,
              columns.indices.allSatisfy({ changes.columns[$0].name.utf8.elementsEqual(columns[$0].name.utf8) &&
                  changes.columns[$0].nativeType == columns[$0].nativeType }),
              let keys = DuckDBReviewedWriteAdmission.orderedKeyColumns(columns.map(\.primaryKey)),
              DuckDBReviewedWriteAdmission.admits(changes, supportsTypedRows: true, supportsScalarRows: true, keyColumns: keys),
              changes.changes.filter({ $0.kind == "insert" }).count == summary.comparison.deletedRows,
              changes.changes.filter({ $0.kind == "delete" }).count == summary.comparison.addedRows,
              changes.changes.filter({ $0.kind == "update" }).count == summary.comparison.changedRows else { return false }
        for change in changes.changes {
            if let originals = change.original {
                for i in originals.indices where originals[i] == .null && !columns[i].nullable { return false }
            }
            for item in change.values ?? [] {
                guard let i = columns.firstIndex(where: { $0.name.utf8.elementsEqual(item.column.utf8) }),
                      columns[i].nullable || item.value != .null, change.original?[i] != item.value else { return false }
            }
        }
        return true
    }

    func previewText(source: SavedConnection, summary: DataComparisonSummary) -> String? {
        guard let changes else { return nil }
        let diff = summary.comparison
        let encoder = JSONEncoder()
        encoder.outputFormatting = .withoutEscapingSlashes
        func quote(_ value: String) -> String {
            String(decoding: (try? encoder.encode(value)) ?? Data(), as: UTF8.self)
        }
        func render(_ value: ChangeValue) -> String {
            guard let text = value.value else { return "NULL" }
            return (value.kind == "binary" ? "base64 " : "") + quote(text)
        }
        var lines = [
            "Synchronize the target with \(quote(source.name)) · \(quote(summary.source.table.schema)).\(quote(summary.source.table.name))",
            "Source file \(quote(source.duckdb?.path ?? ""))",
            "Target table \(quote(changes.schema)).\(quote(changes.table))",
            "Insert \(diff.deletedRows), update \(diff.changedRows), delete \(diff.addedRows).",
            "Rows found only in the target will be deleted. Apply checks both files and every original value in one target transaction."
        ]
        for (index, change) in changes.changes.enumerated() {
            lines.append("\n\(index + 1). \(change.kind.uppercased())")
            if let row = change.original {
                lines.append("Original row")
                for (column, value) in zip(changes.columns, row) {
                    lines.append("  \(quote(column.name)) \(column.nativeType) = \(render(value))")
                }
            }
            if let values = change.values {
                lines.append("Write")
                for item in values {
                    guard let column = changes.columns.first(where: { $0.name.utf8.elementsEqual(item.column.utf8) }) else { return nil }
                    lines.append("  \(quote(column.name)) \(column.nativeType) = \(render(item.value))")
                }
            }
        }
        return lines.joined(separator: "\n")
    }
}
