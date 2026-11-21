package mariadb

import (
	"context"
	"errors"
	"slices"
	"strings"

	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/tableedit"
)

type mariaDBPhysicalEvidence struct {
	Baseline   tableedit.Baseline
	Conditions []tableedit.Condition
	SQL        []string
}

func mariaDBOnlineIndex(intent tableedit.PhysicalIntent) bool {
	index := intent.Index
	return intent.Kind == "onlineIndex" && intent.Algorithm == "INPLACE" && intent.Lock == "NONE" && index != nil && (index.Action == "add" || index.Action == "drop") && !index.Unique && index.Definition == nil
}

func mariaDBOnlineIndexEligible(b tableedit.Baseline) bool {
	return b.Facts != nil && b.Facts.Proof && b.Advanced == nil && b.Facts.Table.Storage.Value != nil && *b.Facts.Table.Storage.Value == "InnoDB" &&
		(mariaDBStructureModeHas(b, "STRICT_ALL_TABLES") || mariaDBStructureModeHas(b, "STRICT_TRANS_TABLES"))
}

func mariaDBPhysicalObject(b tableedit.Baseline) tableedit.PhysicalObject {
	indexes := make([]tableedit.PhysicalIndexState, 0, len(b.Indexes))
	for _, index := range b.Indexes {
		indexes = append(indexes, tableedit.PhysicalIndexState{Name: index.Name, Valid: true, Ready: true, Live: true})
	}
	return tableedit.PhysicalObject{Target: b.Target, Identity: b.Scope, Kind: "table", StorageEngine: *b.Facts.Table.Storage.Value,
		Fingerprint: b.Fingerprint, Definition: b.NativeDefinition, Columns: b.Columns, Partitions: []tableedit.PhysicalPartition{}, Indexes: indexes, Limitations: b.Limitations}
}

func (s *Session) PhysicalInspect(ctx context.Context, target tableedit.Target) (tableedit.PhysicalInspection, error) {
	return s.PhysicalInspectMariaDB(ctx, target, tableedit.MariaDBPhysicalInspectionOptions{})
}

func (s *Session) PhysicalInspectMariaDBRangeTail(ctx context.Context, target tableedit.Target) (tableedit.PhysicalInspection, error) {
	return s.PhysicalInspectMariaDB(ctx, target, tableedit.MariaDBPhysicalInspectionOptions{AppendTail: true})
}

func (s *Session) PhysicalInspectMariaDBRangeTailDrop(ctx context.Context, target tableedit.Target, appendTail bool) (tableedit.PhysicalInspection, error) {
	return s.PhysicalInspectMariaDB(ctx, target, tableedit.MariaDBPhysicalInspectionOptions{AppendTail: appendTail, DropTail: true})
}

func (s *Session) PhysicalInspectMariaDBRangeTailSplit(ctx context.Context, target tableedit.Target, appendTail, dropTail bool) (tableedit.PhysicalInspection, error) {
	return s.PhysicalInspectMariaDB(ctx, target, tableedit.MariaDBPhysicalInspectionOptions{AppendTail: appendTail, DropTail: dropTail, SplitTail: true})
}

func (s *Session) PhysicalInspectMariaDB(ctx context.Context, target tableedit.Target, options tableedit.MariaDBPhysicalInspectionOptions) (tableedit.PhysicalInspection, error) {
	b, err := s.StructureLoad(ctx, target)
	if err != nil {
		return tableedit.PhysicalInspection{}, err
	}
	if options.List && b.Advanced != nil {
		if object, err := s.inspectMariaDBListAppend(ctx, b); err == nil {
			return tableedit.PhysicalInspection{Version: 1, Engine: "mariadb", ServerVersion: b.Facts.ServerVersion,
				Objects: []tableedit.PhysicalObject{object}, Operations: []string{tableedit.MariaDBListAppendOperation}}, nil
		}
	}
	for _, scope := range []struct {
		enabled           bool
		method, operation string
	}{
		{options.ResizeHash, mariaDBHashMethod, tableedit.MariaDBHashResizeOperation},
		{options.ResizeKey, mariaDBKeyMethod, tableedit.MariaDBKeyResizeOperation},
	} {
		if !scope.enabled {
			continue
		}
		if layout, _, ready := mariaDBDefaultPartitionSource(b, scope.method); ready {
			ids, err := s.mariaDBDefaultPartitionInspection(ctx, b, layout)
			if err != nil {
				return tableedit.PhysicalInspection{}, err
			}
			return tableedit.PhysicalInspection{Version: 1, Engine: "mariadb", ServerVersion: b.Facts.ServerVersion,
				Objects: []tableedit.PhysicalObject{mariaDBDefaultPartitionObject(b, layout, ids)}, Operations: []string{scope.operation}}, nil
		}
	}
	if options == (tableedit.MariaDBPhysicalInspectionOptions{ResizeHash: true}) {
		return tableedit.PhysicalInspection{}, mariaDBDefaultPartitionRefusal(mariaDBHashMethod, false)
	}
	if options == (tableedit.MariaDBPhysicalInspectionOptions{ResizeKey: true}) {
		return tableedit.PhysicalInspection{}, mariaDBDefaultPartitionRefusal(mariaDBKeyMethod, false)
	}
	if options.StorageConversion && s.mariaDBStorageConversionInspectable(ctx, b) {
		operations := []string{"storageEngine"}
		if mariaDBOnlineIndexEligible(b) {
			operations = append([]string{"onlineIndex"}, operations...)
		}
		return tableedit.PhysicalInspection{Version: 1, Engine: "mariadb", ServerVersion: b.Facts.ServerVersion,
			Objects: []tableedit.PhysicalObject{mariaDBPhysicalObject(b)}, Operations: operations}, nil
	}
	if options.AppendTail || options.DropTail || options.SplitTail || options.FiniteRangeRemove || options.TruncateRange || options.ExchangeRange || options.DropInteriorRange {
		if d, ok := mariaDBPhysicalRangeLayout(b); ok {
			operations := []string{}
			object := mariaDBRangeTailObject(b, d)
			if options.AppendTail && len(d.Partitions) < mariaDBRangePartitionLimit {
				operations = append(operations, tableedit.MariaDBRangeTailOperation)
			}
			if options.DropTail && mariaDBRangeTailCanDrop(b, d) {
				if len(operations) == 0 {
					object.Limitations = nil
				}
				object.Limitations = append(object.Limitations, mariaDBRangeTailDropLimitation)
				operations = append(operations, tableedit.MariaDBRangeTailDropOperation)
			}
			if _, _, canSplit := mariaDBRangeTailSplitBounds(b, d); options.SplitTail && canSplit {
				if len(operations) == 0 {
					object.Limitations = nil
				}
				object.Limitations = append(object.Limitations, mariaDBRangeTailSplitLimitation)
				operations = append(operations, tableedit.MariaDBRangeTailSplitOperation)
			}
			var remove, exchange bool
			if options.FiniteRangeRemove || options.ExchangeRange {
				_, eligible := mariaDBFiniteRangeRemoveSource(b)
				remove = options.FiniteRangeRemove && eligible
				exchange = options.ExchangeRange && eligible && s.reviewMariaDBRenameGrants(ctx, b.Target, b.Target) == nil
			}
			if remove {
				if len(operations) == 0 {
					object.Limitations = nil
				}
				object.Limitations = append(object.Limitations, mariaDBFiniteRangeRemoveLimitation)
				operations = append(operations, tableedit.MariaDBFiniteRangeRemoveOperation)
			}
			truncate := options.TruncateRange && mariaDBRangeTailCanDrop(b, d)
			if truncate {
				if len(operations) == 0 {
					object.Limitations = nil
				}
				object.Limitations = append(object.Limitations, mariaDBRangeTruncateLimitation)
				operations = append(operations, tableedit.MariaDBRangeTruncateOperation)
			}
			if exchange {
				if len(operations) == 0 {
					object.Limitations = nil
				}
				object.Limitations = append(object.Limitations, mariaDBRangeExchangeLimitation)
				operations = append(operations, tableedit.MariaDBRangeExchangeOperation)
			}
			dropInterior := options.DropInteriorRange && mariaDBRangeInteriorDropEligible(b, d)
			if dropInterior {
				if len(operations) == 0 {
					object.Limitations = nil
				}
				object.Limitations = append(object.Limitations, mariaDBRangeInteriorDropLimitation)
				operations = append(operations, tableedit.MariaDBRangeInteriorDropOperation)
			}
			if len(operations) != 0 {
				ids, err := s.rangeTailInspection(ctx, b, d)
				if err != nil {
					return tableedit.PhysicalInspection{}, err
				}
				if remove || truncate || exchange || dropInterior {
					object.Identity = tableedit.Fingerprint(ids)
				}
				return tableedit.PhysicalInspection{Version: 1, Engine: "mariadb", ServerVersion: b.Facts.ServerVersion,
					Objects: []tableedit.PhysicalObject{object}, Operations: operations}, nil
			}
		}
		if b.Advanced != nil {
			if options.ExchangeRange && !options.AppendTail && !options.DropTail && !options.SplitTail && !options.TruncateRange && !options.FiniteRangeRemove {
				return tableedit.PhysicalInspection{}, errMariaDBRangeExchange
			}
			if options == (tableedit.MariaDBPhysicalInspectionOptions{DropInteriorRange: true}) {
				return tableedit.PhysicalInspection{}, errors.New(mariaDBRangeInteriorDropLimitation)
			}
			if options.TruncateRange && !options.AppendTail && !options.DropTail && !options.SplitTail {
				return tableedit.PhysicalInspection{}, errors.New(mariaDBRangeTruncateLimitation)
			}
			if options.SplitTail {
				return tableedit.PhysicalInspection{}, errors.New("Splitting requires a reviewed finite signed-integer final RANGE partition and at least one preceding partition.")
			}
			if options.DropTail {
				return tableedit.PhysicalInspection{}, errors.New("Tail removal requires at least two plain finite signed-integer RANGE partitions on a fully observed InnoDB table without dependent objects.")
			}
			if options.FiniteRangeRemove && !options.AppendTail {
				return tableedit.PhysicalInspection{}, errors.New(mariaDBFiniteRangeRemoveLimitation)
			}
			return tableedit.PhysicalInspection{}, errors.New("Tail append requires at most 15 plain finite signed-integer RANGE partitions on a fully observed InnoDB table without dependent objects.")
		}
	}
	if !mariaDBOnlineIndexEligible(b) {
		return tableedit.PhysicalInspection{}, errors.New("Online index operations require an ordinary, permanent InnoDB table, complete native metadata and an already strict SQL mode.")
	}
	object := mariaDBPhysicalObject(b)
	operations := []string{"onlineIndex"}
	if options.FiniteRangeCreate || options.List {
		if source, ok := s.mariaDBFiniteRangeInspection(ctx, b); ok {
			object = source
			if options.FiniteRangeCreate {
				operations = append(operations, tableedit.MariaDBFiniteRangeCreateOperation)
			}
			if options.List {
				operations = append(operations, tableedit.MariaDBListCreateOperation)
			}
		}
	}
	if options.CreateHash || options.CreateKey {
		method := mariaDBKeyMethod
		if options.CreateHash {
			method = mariaDBHashMethod
		}
		if column, known := s.mariaDBDefaultPartitionCreateInspection(ctx, b, method); known {
			object.Identity = tableedit.Fingerprint(b.NativeTargetID)
			if options.CreateHash {
				object.MariaDBHashCreateColumn = column
				operations = append(operations, tableedit.MariaDBHashCreateOperation)
			}
			if options.CreateKey {
				object.MariaDBKeyCreateColumn = column
				operations = append(operations, tableedit.MariaDBKeyCreateOperation)
			}
		}
	}
	return tableedit.PhysicalInspection{Version: 1, Engine: "mariadb", ServerVersion: b.Facts.ServerVersion,
		Objects: []tableedit.PhysicalObject{object}, Operations: operations}, nil
}

func (s *Session) PhysicalPrepare(ctx context.Context, d tableedit.PhysicalDraft) (tableedit.PhysicalPlan, error) {
	if method, create := mariaDBDefaultPartitionIntent(d.Intent.Kind); method != "" {
		if create {
			return s.prepareMariaDBDefaultPartitionCreate(ctx, d, method)
		}
		return s.prepareMariaDBDefaultPartitionResize(ctx, d, method)
	}
	if d.Intent.Kind == tableedit.MariaDBListCreateOperation || d.Intent.Kind == tableedit.MariaDBListAppendOperation {
		return s.prepareMariaDBList(ctx, d)
	}
	if d.Intent.Kind == tableedit.MariaDBRangeExchangeOperation {
		return s.prepareMariaDBRangeExchange(ctx, d)
	}
	if d.Intent.Kind == tableedit.MariaDBFiniteRangeCreateOperation {
		return s.prepareMariaDBFiniteRangeCreate(ctx, d)
	}
	if d.Intent.Kind == tableedit.MariaDBFiniteRangeRemoveOperation {
		return s.prepareMariaDBFiniteRangeRemove(ctx, d)
	}
	if d.Intent.Kind == "storageEngine" {
		return s.prepareMariaDBStorageConversion(ctx, d)
	}
	if mariaDBRangeTailOperation(d.Intent.Kind) {
		return s.prepareMariaDBRangeTail(ctx, d)
	}
	if !d.Valid() || !mariaDBOnlineIndex(d.Intent) {
		return tableedit.PhysicalPlan{}, errors.New("MariaDB physical operations require a plain non-unique index with ALGORITHM=INPLACE and LOCK=NONE.")
	}
	b, err := s.StructureLoad(ctx, d.Target)
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	if !mariaDBOnlineIndexEligible(b) {
		return tableedit.PhysicalPlan{}, errors.New("Online index operations require an ordinary, permanent InnoDB table, complete native metadata and an already strict SQL mode.")
	}
	edit := *d.Intent.Index
	if err := mariaDBCheckOnlineIndex(b, edit); err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	drop := edit.Action == "drop"
	prepared, err := s.StructurePrepare(ctx, b, tableedit.Draft{AuthoringVersion: 2, AllowDestructive: drop, Indexes: []tableedit.IndexEdit{edit}})
	if err != nil {
		return tableedit.PhysicalPlan{}, err
	}
	operation, prefix, suffix := "addIndex", "CREATE INDEX ", " ALGORITHM=INPLACE LOCK=NONE;"
	risk := "Preview reads catalogs only. Apply builds the index, which scans the table and may use additional disk. The requested algorithm and locking level cannot fall back to COPY or a stricter lock."
	consequences := []tableedit.Consequence{}
	if drop {
		operation, prefix, suffix = "dropIndex", "ALTER TABLE ", ", ALGORITHM=INPLACE, LOCK=NONE;"
		risk = "Dropping this index can affect query plans and make SQL that names it in an index hint fail. Apply does not rebuild the table or fall back to COPY or a stricter lock."
		consequences = append(consequences, tableedit.Consequence{Kind: "performanceChange", Object: edit.Name, Message: "The selected index is removed after native acknowledgement. Its prior query plans and explicit index hints can change or fail."})
	}
	if len(prepared.SQL) != 1 || len(prepared.Conditions) != 1 || prepared.Conditions[0].Operation.Kind != operation || len(prepared.References) != 0 ||
		!strings.HasPrefix(prepared.SQL[0], mariaDBDDLPrefix+prefix) || !strings.HasSuffix(prepared.SQL[0], ";") {
		return tableedit.PhysicalPlan{}, tableedit.ErrUnsupported
	}
	sql := []string{strings.TrimSuffix(prepared.SQL[0], ";") + suffix}
	evidence := mariaDBPhysicalEvidence{Baseline: b, Conditions: prepared.Conditions, SQL: sql}
	return tableedit.PhysicalPlan{Engine: "mariadb", ServerVersion: b.Facts.ServerVersion, Draft: d, Objects: []tableedit.PhysicalObject{mariaDBPhysicalObject(b)},
		SQL: sql, Evidence: evidence, EvidenceDigest: tableedit.Fingerprint(evidence), TransactionMode: "implicitCommit",
		Locking:       "Statement-scoped lock_wait_timeout=5s. LOCK=NONE permits concurrent DML, but the server still needs brief exclusive metadata locks.",
		Prerequisites: []string{"An idle, dedicated session, complete current InnoDB metadata, strict SQL mode and confirmation of this exact index are required."},
		Risks:         []string{mariaDBDDLRisk, risk}, Consequences: consequences}, nil
}

func mariaDBCheckOnlineIndex(b tableedit.Baseline, edit tableedit.IndexEdit) error {
	if edit.Action == "add" {
		for _, index := range b.Indexes {
			// MariaDB can silently retire an implicit foreign-key index covered by the new key.
			if !index.Unique && len(index.Columns) <= len(edit.Columns) && slices.Equal(index.Columns, edit.Columns[:len(index.Columns)]) {
				return errors.New("The new index could replace an existing implicit index. Review its retention explicitly before adding an index with the same leading columns.")
			}
		}
		return nil
	}
	checks := slices.ContainsFunc(b.Facts.EngineContext, func(o sc.Option) bool { return o.Name == "foreignKeyChecks" && o.Value == "1" })
	if !checks || !b.Facts.Table.Constraints.Complete || len(b.Facts.Incoming) > 0 || len(b.Facts.Dependents[""]) > 0 ||
		slices.ContainsFunc(b.Keys, func(k tableedit.Key) bool { return k.Kind == "foreign" }) {
		return errors.New("Online index removal requires active foreign key checks, complete dependency visibility and a table without foreign keys or dependent objects.")
	}
	for _, index := range b.Facts.Table.Indexes.Items {
		if index.Ref.Name == edit.Name && tableedit.IndexSupported(index) && !*index.Unique.Value && index.Constraint.State == "known" && index.Constraint.Value == nil {
			return nil
		}
	}
	return errors.New("Select a fully observed plain non-unique index that is independent of table constraints.")
}

func (s *Session) PhysicalExecute(ctx context.Context, p tableedit.PhysicalPlan, progress func(int, string)) []tableedit.Execution {
	if p.Draft.Intent.Kind == tableedit.MariaDBListCreateOperation || p.Draft.Intent.Kind == tableedit.MariaDBListAppendOperation {
		return []tableedit.Execution{s.applyMariaDBList(ctx, p, progress)}
	}
	if method, _ := mariaDBDefaultPartitionIntent(p.Draft.Intent.Kind); method != "" {
		return []tableedit.Execution{s.applyMariaDBDefaultPartitionChange(ctx, p, progress)}
	}
	if p.Draft.Intent.Kind == tableedit.MariaDBRangeExchangeOperation {
		return []tableedit.Execution{s.applyMariaDBRangeExchange(ctx, p, progress)}
	}
	if p.Draft.Intent.Kind == tableedit.MariaDBFiniteRangeCreateOperation || p.Draft.Intent.Kind == tableedit.MariaDBFiniteRangeRemoveOperation {
		return []tableedit.Execution{s.applyMariaDBFiniteRangeCopy(ctx, p, progress)}
	}
	if p.Engine == "mariadb" && p.Draft.Intent.Kind == "storageEngine" {
		return []tableedit.Execution{s.applyMariaDBStorageConversion(ctx, p, progress)}
	}
	if mariaDBRangeTailOperation(p.Draft.Intent.Kind) {
		return []tableedit.Execution{s.applyMariaDBRangeTail(ctx, p, progress)}
	}
	evidence, ok := p.Evidence.(mariaDBPhysicalEvidence)
	if !ok || p.Engine != "mariadb" || p.Draft.Target != evidence.Baseline.Target || !mariaDBOnlineIndex(p.Draft.Intent) ||
		!slices.Equal(p.SQL, evidence.SQL) || tableedit.Fingerprint(evidence) != p.EvidenceDigest {
		return []tableedit.Execution{{State: "notStarted", Message: "The retained MariaDB physical plan is invalid."}}
	}
	return s.applyMariaDBStructureSteps(ctx, evidence.Baseline, tableedit.Plan{SQL: evidence.SQL, Conditions: evidence.Conditions}, progress)
}

func (s *Session) PhysicalObserve(ctx context.Context, p tableedit.PhysicalPlan) ([]tableedit.PhysicalObject, error) {
	if p.Draft.Intent.Kind == tableedit.MariaDBListCreateOperation || p.Draft.Intent.Kind == tableedit.MariaDBListAppendOperation {
		return s.observeMariaDBList(ctx, p)
	}
	if method, _ := mariaDBDefaultPartitionIntent(p.Draft.Intent.Kind); method != "" {
		return s.observeMariaDBDefaultPartitionChange(ctx, p)
	}
	if p.Draft.Intent.Kind == tableedit.MariaDBRangeExchangeOperation {
		return s.observeMariaDBRangeExchange(ctx, p)
	}
	if p.Draft.Intent.Kind == tableedit.MariaDBFiniteRangeCreateOperation {
		return s.observeMariaDBFiniteRangeCreate(ctx, p)
	}
	if p.Draft.Intent.Kind == tableedit.MariaDBFiniteRangeRemoveOperation {
		return s.observeMariaDBFiniteRangeRemove(ctx, p)
	}
	b, err := s.StructureLoad(ctx, p.Draft.Target)
	if err != nil {
		return nil, err
	}
	if p.Engine == "mariadb" && p.Draft.Intent.Kind == "storageEngine" {
		evidence, ok := p.Evidence.(mariaDBStorageConversionEvidence)
		if !ok || p.EvidenceDigest != tableedit.Fingerprint(evidence) {
			return nil, tableedit.ErrStale
		}
		columns, ok := mariaDBStorageConversionColumns(evidence.Baseline)
		if !ok || b.Facts == nil || b.Facts.Table.Storage.Value == nil {
			return nil, tableedit.ErrStale
		}
		engine := *b.Facts.Table.Storage.Value
		facts := evidence.Baseline.Facts.Table
		if engine != *facts.Storage.Value && engine != p.Draft.Intent.Engine ||
			!mariaDBPlainStorageDefinition(b, engine, columns, *facts.Charset.Value, facts.Collation.Value.Name) {
			return nil, tableedit.ErrStale
		}
		return []tableedit.PhysicalObject{mariaDBPhysicalObject(b)}, nil
	}
	if mariaDBRangeTailOperation(p.Draft.Intent.Kind) {
		if layout, ok := mariaDBPhysicalRangeLayout(b); ok {
			if p.Draft.Intent.Kind == tableedit.MariaDBRangeInteriorDropOperation {
				return s.observeMariaDBRangeInteriorDrop(ctx, p, b, layout)
			}
			object := mariaDBRangeTailObject(b, layout)
			if p.Draft.Intent.Kind == tableedit.MariaDBRangeTailDropOperation {
				object.Limitations = []string{mariaDBRangeTailDropLimitation}
			}
			if p.Draft.Intent.Kind == tableedit.MariaDBRangeTailSplitOperation {
				object.Limitations = []string{mariaDBRangeTailSplitLimitation}
			}
			if p.Draft.Intent.Kind == tableedit.MariaDBRangeTruncateOperation {
				retained, bound := p.Evidence.(mariaDBRangeTailEvidence)
				if !bound || p.EvidenceDigest != tableedit.Fingerprint(retained) || retained.Baseline.Fingerprint != b.Fingerprint {
					return nil, tableedit.ErrStale
				}
				current, err := s.rangeTailInspection(ctx, b, layout)
				if err != nil {
					return nil, err
				}
				for name, original := range retained.Physical {
					if name != p.Draft.Intent.Partitions[0] && current[name] != original {
						return nil, tableedit.ErrStale
					}
				}
				object.Identity = tableedit.Fingerprint(current)
				object.Limitations = []string{"Current catalog observation only. It does not verify which rows were removed during the original ALTER."}
			}
			return []tableedit.PhysicalObject{object}, nil
		}
		return nil, tableedit.ErrUnsupported
	}
	if !mariaDBOnlineIndexEligible(b) {
		return nil, errors.New("The original target no longer has complete ordinary InnoDB metadata.")
	}
	return []tableedit.PhysicalObject{mariaDBPhysicalObject(b)}, nil
}
