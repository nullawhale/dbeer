import Darwin
import Foundation

extension SchemaComparisonSummary {
    var admitsDuckDBPlan: Bool {
        guard valid, engine == "duckdb", complete, sourceOnlyObjects > 0, indeterminateObjects == 0,
              issueCount == 0, source.visibility == "complete", target.visibility == "complete", target.origin == nil,
              mappings == SchemaMappings(schemas: [.init(source: "main", target: "main")]) else { return false }
        guard let origin = source.origin else { return true }
        return origin.manualObjects == 0 && (origin.kind == "bundle" && origin.modifiedSQL == 0 ||
            origin.kind == "editedBundle" && origin.modifiedSQL > 0 && !scope.excludedObjectKinds.contains("views"))
    }
}

extension SynchronizationSQLPlan {
    // Reconstruct each SQL statement independently. Only the typed intent
    // can cross into the migration composer, where it needs a fresh review.
    var validDuckDBCreates: Bool {
        guard engine == "duckdb" else { return steps.allSatisfy { $0.duckDBCreate == nil && $0.duckDBObject == nil } }
        guard kind == "schema", !steps.isEmpty else { return false }
        var tables: [[UInt8]: StructureMigrationObject] = [:]
        var relations: [[UInt8]: String] = [:]
        var sequences: [String: String] = [:]
        var indexColumns: [Data: [StructureObservedColumn]] = [:]
        var sequenceDependencies: [String: [String]] = [:]
        var indexes = Set<[UInt8]>()
        var types = Set<String>()
        var views = Set<String>()
        for step in steps {
            guard !step.destructive, step.manual == (step.duckDBCreate == nil && step.duckDBObject == nil) else { return false }
            if let definition = step.duckDBObject {
                if let index = definition.index {
                    let parent = DuckDBReconstructionAdmission.folded(index.table)
                    guard step.duckDBCreate == nil, BackendMessage.validID(step.id), let id = relations[parent], step.dependsOn == [id],
                          indexes.insert(DuckDBReconstructionAdmission.folded(definition.name)).inserted,
                          let columns = indexColumns[Data(index.table.utf8)], let sql = definition.indexSQL(columns: columns),
                          step.sql.utf8.elementsEqual(sql.utf8) else { return false }
                    continue
                }
                guard step.duckDBCreate == nil, BackendMessage.validID(step.id), let sql = definition.sql,
                      step.sql.utf8.elementsEqual(sql.utf8) else { return false }
                if definition.sequence != nil {
                    guard sequences[definition.name] == nil else { return false }
                    sequences[definition.name] = step.id
                } else if definition.labels != nil {
                    guard types.insert(definition.name).inserted else { return false }
                } else {
                    let name = DuckDBReconstructionAdmission.folded(definition.name)
                    guard relations[name] == nil else { return false }
                    relations[name] = step.id
                    if definition.view != nil { views.insert(definition.name) }
                    if let table = definition.table {
                        indexColumns[Data(definition.name.utf8)] = DuckDBSchemaObject.indexColumns(table.draft, extras: table.columns)
                        // Validate foreign keys against either kind of table. This
                        // local projection is never included in the exported intent.
                        tables[name] = .init(id: step.id, target: .init(schema: "main", table: definition.name, create: true),
                                             draft: table.draft, after: step.dependsOn)
                    }
                }
                continue
            }
            guard let object = step.duckDBCreate else { continue }
            let name = DuckDBReconstructionAdmission.folded(object.target.table)
            guard relations[name] == nil, object.valid, object.id == step.id, object.after == step.dependsOn,
                  object.duckDBAppendColumns == nil, object.draft.authoringVersion == 2,
                  let sql = DuckDBStructureCreateAdmission.statement(object.draft, target: object.target,
                      catalog: nil, supportsTypedCreate: true), step.sql.utf8.elementsEqual(sql.utf8) else { return false }
            indexColumns[Data(object.target.table.utf8)] = DuckDBSchemaObject.indexColumns(object.draft)
            tables[name] = object
            relations[name] = step.id
        }
        for step in steps {
            guard let object = step.duckDBObject, object.index == nil else { continue }
            var dependencies: [String] = []
            if let table = object.table {
                for column in table.columns {
                    guard let sequence = column.sequenceName else { continue }
                    guard let id = sequences[sequence] else { return false }
                    if !dependencies.contains(id) { dependencies.append(id) }
                }
                sequenceDependencies[step.id] = dependencies
                continue
            }
            if let table = object.view?.source.name {
                let name = DuckDBReconstructionAdmission.folded(table)
                guard !views.contains(table), tables[name]?.target.table.utf8.elementsEqual(table.utf8) != false else { return false }
                if let id = relations[name] { dependencies.append(id) }
            }
            guard step.dependsOn == dependencies else { return false }
        }
        for child in tables.values {
            var parents: [StructureMigrationObject] = []
            for key in child.draft.keys ?? [] where key.kind == "foreign" {
                guard let table = key.reference?.table else { return false }
                let name = DuckDBReconstructionAdmission.folded(table)
                guard relations[name] == nil || tables[name] != nil else { return false }
                if let parent = tables[name] {
                    guard let columns = indexColumns[Data(table.utf8)], let remote = key.referenceColumns else { return false }
                    let refs = Set(remote.map { Data($0.utf8) })
                    guard !columns.contains(where: { $0.nativeType == "ENUM" && refs.contains(Data($0.name.utf8)) }) else { return false }
                    if !parents.contains(where: { $0.id == parent.id }) { parents.append(parent) }
                }
            }
            guard (sequenceDependencies[child.id] ?? []) + parents.map(\.id) == child.after,
                  DuckDBAtomicCreateMigrationAdmission.referenceIssue([child] + parents) == nil else { return false }
        }
        return true
    }
}

// Bind a read-only comparison to its two reviewed inputs. Capture identity
// and timestamps before the helper reads them and check again at every use.
// The helper verifies the manifest and content digests during bundle import.
struct DuckDBSchemaPlanBinding: Equatable, Sendable {
    private let sourceRevisions: [String]
    private let targetRevision: String

    init?(source: SavedConnection?, bundle: SchemaImportedSource?, target: SavedConnection?) {
        guard let target, DuckDBSchemaComparisonAdmission.ordinary(target.settings(password: "")),
              let destination = target.duckdb?.path, let revision = DuckDBStructureDraftBinding.revision(of: destination) else { return nil }
        targetRevision = revision
        if let source {
            guard bundle == nil, source.id != target.id, DuckDBSchemaComparisonAdmission.ordinary(source.settings(password: "")),
                  let path = source.duckdb?.path, path != destination,
                  let version = DuckDBStructureDraftBinding.revision(of: path) else { return nil }
            sourceRevisions = [version]
        } else {
            guard let bundle, bundle.valid, bundle.complete, bundle.source.databaseEngine == .duckdb,
                  bundle.schemas == ["main"], bundle.manualObjects == 0,
                  bundle.modifiedSQL == 0 || bundle.source.allowSQLChanges && bundle.source.duckDBObjects == true else { return nil }
            let path = bundle.source.path
            var info = stat()
            guard path.withCString({ lstat($0, &info) }) == 0, info.st_mode & S_IFMT == S_IFDIR,
                  let names = try? FileManager.default.contentsOfDirectory(atPath: path),
                  (2...10_002).contains(names.count), names.contains("manifest.json"), names.contains("capture.json") else { return nil }
            var revisions = [String(info.st_dev), String(info.st_ino)]
            for name in names.sorted() {
                guard let version = DuckDBStructureDraftBinding.revision(of: (path as NSString).appendingPathComponent(name)) else { return nil }
                revisions.append(version)
            }
            sourceRevisions = revisions
        }
    }
}

extension SynchronizationSQLPlan {
    func singleDuckDBCreate(_ selection: Set<String>) -> StructureMigrationObject? {
        guard engine == "duckdb", selection.count == 1, selectionError(selection) == nil,
              let step = steps.first(where: { selection.contains($0.id) }), !step.manual, step.dependsOn.isEmpty,
              step.duckDBObject == nil, let object = step.duckDBCreate, object.after.isEmpty,
              object.target.schema == "main", object.target.create, object.draft.authoringVersion == 2,
              object.draft.allowDestructive == nil else { return nil }
        return object
    }
}

/// This handoff lives only in the open workspace. The comparison never
/// supplies SQL, a connection or a grant to the managed CREATE editor.
struct DuckDBComparedTable: Sendable, Identifiable {
    let id = UUID()
    let modelDigest: String
    let object: StructureMigrationObject
    let source: SavedConnection?
    let target: SavedConnection
    private let bundle: SchemaImportedSource?
    private let binding: DuckDBSchemaPlanBinding

    init?(plan: SynchronizationSQLPlan, selection: Set<String>, source: SavedConnection?, bundle: SchemaImportedSource?,
          target: SavedConnection, binding: DuckDBSchemaPlanBinding) {
        guard let object = plan.singleDuckDBCreate(selection),
              binding == DuckDBSchemaPlanBinding(source: source, bundle: bundle, target: target) else { return nil }
        self.object = object
        self.modelDigest = plan.modelDigest
        self.source = source
        self.bundle = bundle
        self.target = target
        self.binding = binding
    }

    func matchesManagedTarget(_ profile: SavedConnection) -> Bool {
        guard profile.engine == .duckdb, let file = profile.duckdb, file.isValid, file.reviewedWrites,
              !profile.policy.readOnly, let original = target.duckdb?.path else { return false }
        return file.path.utf8.elementsEqual(original.utf8)
    }

    func inputsUnchanged() -> Bool {
        binding == DuckDBSchemaPlanBinding(source: source, bundle: bundle, target: target)
    }
}
