import Foundation

let structureMariaDBStorageConversionCapability = "tableStructureMariaDBStorageConversionV1"

struct MariaDBStorageConversionReceipt {
    let invocation: StructureApply
    let plan: StructurePhysicalPlan

    func matches(_ reply: StructurePhysicalReply) -> Bool {
        guard reply.draft == plan.draft, let outcome = reply.outcome,
              outcome.executionId.utf8.elementsEqual(invocation.executionId.utf8),
              outcome.planId.utf8.elementsEqual(invocation.planId.utf8) else { return false }
        return PhysicalTransportAdmission.matches(outcome, plan: plan)
    }
}

extension StructurePhysicalIntent {
    var isMariaDBStorageConversion: Bool {
        kind == "storageEngine" && (engine == "InnoDB" || engine == "MyISAM") && algorithm == "COPY" && lock == "EXCLUSIVE" && valid
    }
}

extension StructurePhysicalObject {
    var mariaDBStorageConversionDestination: String? {
        guard let storageEngine, let target = Self.alternateMariaDBStorage(storageEngine), mariaDBStorageDefinition(for: target) != nil else { return nil }
        return target
    }

    func acceptsMariaDBStorageConversion(_ draft: StructurePhysicalDraft) -> Bool {
        draft.target == target && draft.valid(for: .mariadb) && draft.intent.isMariaDBStorageConversion &&
            draft.intent.engine == mariaDBStorageConversionDestination
    }

    func mariaDBStorageDefinition(for engine: String) -> String? {
        guard kind == "table", !target.create, target.reconcile != true, let source = storageEngine,
              let sourceFormat = Self.mariaDBStorageRowFormat(source), let resultFormat = Self.mariaDBStorageRowFormat(engine),
              partitions.isEmpty, indexes.isEmpty, partitionMethod == nil, partitionColumns == nil, partitionKeyCount == nil,
              let definition, !columns.isEmpty,
              columns.allSatisfy({ ["int(11)", "bigint(20)"].contains($0.nativeType) && $0.unsigned != true &&
                  $0.charset == nil && $0.collation == nil && ($0.defaultExpression == nil || $0.nullable && $0.defaultExpression == "NULL") }) else { return nil }
        let declarations = columns.map {
            "  " + quoteMariaDBStructureIdentifier($0.name) + " " + $0.nativeType + ($0.nullable ? " DEFAULT NULL" : " NOT NULL")
        }.joined(separator: ",\n")
        let prefix = "CREATE TABLE " + quoteMariaDBStructureIdentifier(target.table) + " (\n" + declarations + "\n) ENGINE="
        let enginePrefix = prefix + source + " "
        let rowFormat = " ROW_FORMAT=" + sourceFormat
        guard definition.utf8.starts(with: enginePrefix.utf8), definition.hasSuffix(rowFormat) else { return nil }
        let charset = String(decoding: definition.utf8.dropFirst(enginePrefix.utf8.count).dropLast(rowFormat.utf8.count), as: UTF8.self)
        guard charset.range(of: #"\ADEFAULT CHARSET=[A-Za-z0-9_]+ COLLATE=[A-Za-z0-9_]+\z"#, options: .regularExpression) != nil else { return nil }
        return prefix + engine + " " + charset + " ROW_FORMAT=" + resultFormat
    }

    private static func mariaDBStorageRowFormat(_ engine: String) -> String? {
        switch engine {
        case "InnoDB": "DYNAMIC"
        case "MyISAM": "FIXED"
        default: nil
        }
    }
    private static func alternateMariaDBStorage(_ engine: String) -> String? {
        switch engine {
        case "InnoDB": "MyISAM"
        case "MyISAM": "InnoDB"
        default: nil
        }
    }
}

extension StructurePhysicalInspection {
    var mariaDBStorageConversionSource: StructurePhysicalObject? {
        guard engine == "mariadb", objects.count == 1, let object = objects.first,
              object.mariaDBStorageConversionDestination != nil else { return nil }
        let expected = object.storageEngine == "InnoDB" ? ["onlineIndex", "storageEngine"] : ["storageEngine"]
        return operations == expected ? object : nil
    }
}

extension StructurePhysicalPlan {
    var matchesMariaDBStorageConversion: Bool {
        guard engine == "mariadb", objects.count == 1, let source = objects.first, source.acceptsMariaDBStorageConversion(draft),
              let destination = draft.intent.engine, destructive, transactionMode == "implicitCommit", sql.count == 1,
              consequences.count == 1, let consequence = consequences.first,
              consequence.kind == "storageEngine", consequence.object == destination else { return false }
        let statement = destination == "InnoDB" ? "ENGINE=InnoDB ROW_FORMAT=DYNAMIC" : "ENGINE=MyISAM ROW_FORMAT=FIXED"
        let consequenceMessage = destination == "InnoDB"
            ? "InnoDB DYNAMIC supports transactional writes. COPY verifies the new native table identity and exact original rows."
            : "MyISAM FIXED uses table-level locking. Future MyISAM writes survive SQL rollback."
        let qualified = quoteMariaDBStructureIdentifier(draft.target.schema) + "." + quoteMariaDBStructureIdentifier(draft.target.table)
        let expected = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) \(statement), ALGORITHM=COPY, LOCK=EXCLUSIVE;"
        return sql[0].utf8.elementsEqual(expected.utf8) && consequence.message == consequenceMessage
    }

    func matchesMariaDBStorageConversionReceipt(_ outcome: StructurePhysicalOutcome) -> Bool {
        guard matchesMariaDBStorageConversion, outcome.consequences == consequences else { return false }
        guard let observed = outcome.observed else {
            return !outcome.reconciled && (outcome.state != "applied" || outcome.refreshError != nil)
        }
        guard outcome.reconciled, observed.count == 1, let object = observed.first, object.target == draft.target,
              let engine = object.storageEngine, let definition = object.definition, object.mariaDBStorageConversionDestination != nil,
              engine == draft.intent.engine || (outcome.state != "applied" && engine == objects[0].storageEngine),
              let expected = objects[0].mariaDBStorageDefinition(for: engine) else { return false }
        return definition.utf8.elementsEqual(expected.utf8)
    }
}
