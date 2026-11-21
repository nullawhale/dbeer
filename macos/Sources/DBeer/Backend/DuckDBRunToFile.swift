import Foundation

enum DuckDBRunToFileAdmission {
    static let capability = "duckdbRunToFileV1"
    static let parquetCapability = "duckdbParquetRunToFileV1"

    static func admits(_ export: ExportRequest) -> Bool {
        guard export.path.hasPrefix("/"), export.path != "/", !export.path.hasSuffix("/"),
              !export.path.contains("\0"), export.path.utf8.count <= 4096,
              URL(fileURLWithPath: export.path).pathExtension == export.format,
              URL(fileURLWithPath: export.path).lastPathComponent != "." + export.format,
              !export.path.dropFirst().split(separator: "/", omittingEmptySubsequences: false).contains(where: { ["", ".", ".."].contains($0) }),
              let destination = export.destination, !destination.exists, destination.identity == nil,
              destination.modifiedNanoseconds == nil, destination.size == 0, destination.sha256.isEmpty,
              let parent = destination.parentIdentity else { return false }
        let identity = parent.split(separator: ":", omittingEmptySubsequences: false)
        guard identity.count == 2, identity[1] != "0", identity.allSatisfy({ part in
            !part.isEmpty && part.utf8.allSatisfy { (48...57).contains($0) } && UInt64(part).map(String.init) == String(part)
        }) else { return false }
        switch export.format {
        case "csv":
            return export.nullMarker.map { !$0.isEmpty && !$0.contains("\0") && $0.utf8.count <= 1024 } ?? true
        case "json", "parquet":
            return export.nullMarker == nil
        default:
            return false
        }
    }
}
