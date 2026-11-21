package session

import (
	"context"
	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	"encoding/json"
	"slices"
)

func (o *owner) physicalStatus(c protocol.Command) protocol.Response {
	if c.Type != "structure.physical.status" || c.SessionID != o.id || !protocol.ValidID(c.RequestID) || !protocol.ValidID(c.QueryID) || !o.structureOnly || c.Structure == nil || !c.Structure.Valid(c.Type) {
		return rejectedCommand(c, "policy", "Use the original dedicated structure session.")
	}
	reply := o.physicalDDL.Status()
	return protocol.Response{Type: c.Type + ".result", RequestID: c.RequestID, SessionID: o.id, QueryID: c.QueryID, Structure: &tableedit.Reply{Physical: &reply}}
}
func (o *owner) runPhysical(ctx context.Context, a adapter.Session, c protocol.Command) protocol.Response {
	reject := func(message string) protocol.Response {
		r := rejectedCommand(c, "validation", message)
		r.TransactionStatus = a.TransactionStatus()
		r.Connected = r.TransactionStatus != "unknown"
		return r
	}
	if !o.structureOnly || c.Structure == nil || !c.Structure.Valid(c.Type) {
		return reject("Use the original dedicated structure session and a valid physical request.")
	}
	physical, ok := a.(tableedit.PhysicalAdapter)
	if !ok {
		return reject("This physical session does not support guarded physical operations.")
	}
	if c.Type != "structure.physical.status" && c.Type != "structure.physical.close" && a.TransactionStatus() != "idle" {
		return reject("Physical operations require the original idle session outside a user transaction. Retained status remains available; do not reconnect or replay an uncertain operation.")
	}
	var reply tableedit.PhysicalReply
	var e error
	request := c.Structure.Physical
	scopedInspector, mariaDB := a.(tableedit.MariaDBScopedPhysicalInspector)
	switch c.Type {
	case "structure.physical.inspect":
		o.mariaDBStorageConversionSource = nil
		o.mariaDBFiniteRangeSource = nil
		o.mariaDBFiniteRangeRemoveSource = nil
		o.mariaDBRangeTruncateSource = nil
		o.mariaDBRangeExchangeSource = nil
		o.mariaDBRangeInteriorDropSource = nil
		o.mariaDBHashResizeSource = nil
		o.mariaDBHashCreateSource = nil
		o.mariaDBListSource = nil
		o.mariaDBKeyCreateSource = nil
		o.mariaDBKeyResizeSource = nil
		inspector, ok := a.(tableedit.PhysicalInspector)
		if !ok {
			return reject("Physical catalog inspection is unavailable.")
		}
		var inspection tableedit.PhysicalInspection
		options := tableedit.MariaDBPhysicalInspectionOptions{
			AppendTail: request.MariaDBRangeTail != nil, DropTail: request.MariaDBRangeTailDrop != nil,
			SplitTail: request.MariaDBRangeTailSplit != nil, StorageConversion: request.MariaDBStorageConversion != nil,
			FiniteRangeCreate: request.MariaDBFiniteRangeCreate != nil, FiniteRangeRemove: request.MariaDBFiniteRangeRemove != nil,
			TruncateRange: request.MariaDBRangeTruncate != nil, ExchangeRange: request.MariaDBRangeExchange != nil,
			DropInteriorRange: request.MariaDBRangeInteriorDrop != nil, ResizeHash: request.MariaDBHashResize != nil, CreateHash: request.MariaDBHashCreate != nil, List: request.MariaDBList != nil,
			CreateKey: request.MariaDBKeyCreate != nil, ResizeKey: request.MariaDBKeyResize != nil,
		}
		if options != (tableedit.MariaDBPhysicalInspectionOptions{}) {
			if !mariaDB {
				return reject("Scoped MariaDB physical inspection is unavailable on this owner.")
			}
			inspection, e = scopedInspector.PhysicalInspectMariaDB(ctx, *request.Target, options)
			if options.StorageConversion && e == nil && inspection.Engine == "mariadb" && len(inspection.Objects) == 1 && slices.Contains(inspection.Operations, "storageEngine") {
				source := inspection.Objects[0]
				o.mariaDBStorageConversionSource = &source
			}
			if options.TruncateRange && e == nil && inspection.Engine == "mariadb" && len(inspection.Objects) == 1 &&
				slices.Contains(inspection.Operations, tableedit.MariaDBRangeTruncateOperation) {
				source := inspection.Objects[0]
				o.mariaDBRangeTruncateSource = &source
			}
			if options.ExchangeRange && e == nil && inspection.Engine == "mariadb" && len(inspection.Objects) == 1 &&
				slices.Contains(inspection.Operations, tableedit.MariaDBRangeExchangeOperation) {
				source := inspection.Objects[0]
				o.mariaDBRangeExchangeSource = &source
			}
			if options.CreateHash && e == nil && inspection.Engine == "mariadb" && len(inspection.Objects) == 1 &&
				slices.Contains(inspection.Operations, tableedit.MariaDBHashCreateOperation) {
				source := inspection.Objects[0]
				o.mariaDBHashCreateSource = &source
			}
			if options.ResizeHash && e == nil && inspection.Engine == "mariadb" && len(inspection.Objects) == 1 &&
				slices.Contains(inspection.Operations, tableedit.MariaDBHashResizeOperation) {
				source := inspection.Objects[0]
				o.mariaDBHashResizeSource = &source
			}
			if options.CreateKey && e == nil && inspection.Engine == "mariadb" && len(inspection.Objects) == 1 &&
				slices.Contains(inspection.Operations, tableedit.MariaDBKeyCreateOperation) {
				source := inspection.Objects[0]
				o.mariaDBKeyCreateSource = &source
			}
			if options.ResizeKey && e == nil && inspection.Engine == "mariadb" && len(inspection.Objects) == 1 &&
				slices.Contains(inspection.Operations, tableedit.MariaDBKeyResizeOperation) {
				source := inspection.Objects[0]
				o.mariaDBKeyResizeSource = &source
			}
			if options.List && e == nil && inspection.Engine == "mariadb" && len(inspection.Objects) == 1 &&
				(slices.Contains(inspection.Operations, tableedit.MariaDBListCreateOperation) ||
					slices.Contains(inspection.Operations, tableedit.MariaDBListAppendOperation)) {
				source := inspection.Objects[0]
				o.mariaDBListSource = &source
			}
			if options.DropInteriorRange && e == nil && inspection.Engine == "mariadb" && len(inspection.Objects) == 1 &&
				slices.Contains(inspection.Operations, tableedit.MariaDBRangeInteriorDropOperation) {
				source := inspection.Objects[0]
				o.mariaDBRangeInteriorDropSource = &source
			}
			if options.FiniteRangeCreate && e == nil && inspection.Engine == "mariadb" && len(inspection.Objects) == 1 &&
				slices.Contains(inspection.Operations, tableedit.MariaDBFiniteRangeCreateOperation) {
				source := inspection.Objects[0]
				o.mariaDBFiniteRangeSource = &source
			}
			if options.FiniteRangeRemove && e == nil && inspection.Engine == "mariadb" && len(inspection.Objects) == 1 &&
				slices.Contains(inspection.Operations, tableedit.MariaDBFiniteRangeRemoveOperation) {
				source := inspection.Objects[0]
				o.mariaDBFiniteRangeRemoveSource = &source
			}
		} else {
			inspection, e = inspector.PhysicalInspect(ctx, *request.Target)
		}
		reply.Inspection = &inspection
	case "structure.physical.preview":
		if o.migration.NeedsReconciliation() {
			return reject("Reconcile retained migration execution first.")
		}
		storage := mariaDB && request.Draft.Intent.Kind == "storageEngine"
		source := o.mariaDBStorageConversionSource
		if storage && (source == nil || source.Target != request.Draft.Target || source.StorageEngine == request.Draft.Intent.Engine) {
			return reject("Inspect the exact table with the scoped MariaDB storage conversion option before Preview.")
		}
		draft := request.Draft
		finiteSource := o.mariaDBFiniteRangeSource
		finiteRange := draft.Intent.Kind == tableedit.MariaDBFiniteRangeCreateOperation
		if finiteRange && (finiteSource == nil || finiteSource.Target != draft.Target || finiteSource.MariaDBFiniteRangeColumn != draft.Intent.Columns[0]) {
			return reject("Inspect the exact ordinary InnoDB target on this owner before reviewing finite RANGE creation.")
		}
		remove := draft.Intent.Kind == tableedit.MariaDBFiniteRangeRemoveOperation
		removeSource := o.mariaDBFiniteRangeRemoveSource
		if remove && (!mariaDB || removeSource == nil || removeSource.Target != draft.Target) {
			return reject("Inspect the exact finite RANGE target on this owner before reviewing removal.")
		}
		truncate := draft.Intent.Kind == tableedit.MariaDBRangeTruncateOperation
		truncateSource := o.mariaDBRangeTruncateSource
		if truncate && (!mariaDB || truncateSource == nil || truncateSource.Target != draft.Target) {
			return reject("Inspect the exact finite RANGE table on this owner before reviewing partition truncation.")
		}
		exchange := draft.Intent.Kind == tableedit.MariaDBRangeExchangeOperation
		exchangeSource := o.mariaDBRangeExchangeSource
		if exchange && (!mariaDB || exchangeSource == nil || exchangeSource.Target != draft.Target) {
			return reject("Inspect the exact finite RANGE source on this owner before reviewing an exchange.")
		}
		createHash := draft.Intent.Kind == tableedit.MariaDBHashCreateOperation
		createSource := o.mariaDBHashCreateSource
		if createHash && (!mariaDB || createSource == nil || createSource.Target != draft.Target || createSource.MariaDBHashCreateColumn == "") {
			return reject("Inspect the exact ordinary InnoDB target on this owner before reviewing initial HASH conversion.")
		}
		var keySource *tableedit.PhysicalObject
		keyCreate := draft.Intent.Kind == tableedit.MariaDBKeyCreateOperation
		keyResize := draft.Intent.Kind == tableedit.MariaDBKeyResizeOperation
		if keyCreate {
			keySource = o.mariaDBKeyCreateSource
		} else if keyResize {
			keySource = o.mariaDBKeyResizeSource
		}
		if keyCreate || keyResize {
			if !mariaDB || keySource == nil || keySource.Target != draft.Target ||
				keyCreate && keySource.MariaDBKeyCreateColumn == "" ||
				keyResize && (keySource.PartitionMethod != "key" || len(keySource.Partitions) == draft.Intent.Count) {
				return reject("Inspect the exact KEY source on this owner and select a different partition count before Preview.")
			}
		}
		list := draft.Intent.Kind == tableedit.MariaDBListCreateOperation || draft.Intent.Kind == tableedit.MariaDBListAppendOperation
		listSource := o.mariaDBListSource
		if list && (!mariaDB || listSource == nil || listSource.Target != draft.Target ||
			draft.Intent.Kind == tableedit.MariaDBListCreateOperation && listSource.MariaDBFiniteRangeColumn != draft.Intent.Columns[0] ||
			draft.Intent.Kind == tableedit.MariaDBListAppendOperation && listSource.PartitionMethod != "list") {
			return reject("Inspect the exact ordinary or LIST table with the scoped MariaDB option before Preview.")
		}
		resize := draft.Intent.Kind == tableedit.MariaDBHashResizeOperation
		hashSource := o.mariaDBHashResizeSource
		if resize && (!mariaDB || hashSource == nil || hashSource.Target != draft.Target) {
			return reject("Inspect the exact default HASH table on this owner before reviewing a resize.")
		}
		if resize && len(hashSource.Partitions) == draft.Intent.Count {
			return reject("Choose a different HASH partition count.")
		}
		dropInterior := draft.Intent.Kind == tableedit.MariaDBRangeInteriorDropOperation
		interiorSource := o.mariaDBRangeInteriorDropSource
		if dropInterior {
			if !mariaDB || interiorSource == nil || interiorSource.Target != draft.Target {
				return reject("Inspect the exact finite RANGE table on this owner before reviewing interior partition removal.")
			}
			selected := slices.IndexFunc(interiorSource.Partitions, func(p tableedit.PhysicalPartition) bool {
				return p.Name == draft.Intent.Partitions[0]
			})
			if selected <= 0 || selected >= len(interiorSource.Partitions)-1 {
				return reject("Select exactly one interior partition in the inspected finite RANGE table.")
			}
		}
		o.invalidateGrant()
		o.structure.Close()
		o.migration.Close()
		reply, e = o.physicalDDL.Preview(ctx, physical, *request.Draft)
		if e == nil && storage && (reply.Plan == nil || len(reply.Plan.Objects) != 1 ||
			reply.Plan.Objects[0].Fingerprint != source.Fingerprint || reply.Plan.Objects[0].StorageEngine != source.StorageEngine) {
			o.physicalDDL.Close()
			o.mariaDBStorageConversionSource = nil
			return reject("The inspected MariaDB storage or definition changed. Inspect the table again before Preview.")
		}
		if e == nil && truncate && (reply.Plan == nil || len(reply.Plan.Objects) != 1 ||
			reply.Plan.Objects[0].Identity != truncateSource.Identity || reply.Plan.Objects[0].Fingerprint != truncateSource.Fingerprint) {
			o.mariaDBRangeTruncateSource = nil
			o.physicalDDL.Close()
			return reject("The original finite RANGE dictionary changed. Inspect the table again before Preview.")
		}
		if e == nil && exchange && (reply.Plan == nil || len(reply.Plan.Objects) != 2 ||
			reply.Plan.Objects[0].Target != draft.Target || reply.Plan.Objects[1].Target != *draft.Intent.Child ||
			reply.Plan.Objects[0].Identity != exchangeSource.Identity || reply.Plan.Objects[0].Fingerprint != exchangeSource.Fingerprint) {
			o.mariaDBRangeExchangeSource = nil
			o.physicalDDL.Close()
			return reject("The inspected RANGE source changed. Inspect it again before reviewing an exchange.")
		}
		if e == nil && createHash && (reply.Plan == nil || len(reply.Plan.Objects) != 1 ||
			reply.Plan.Objects[0].Target != draft.Target || reply.Plan.Objects[0].Identity != createSource.Identity ||
			reply.Plan.Objects[0].Fingerprint != createSource.Fingerprint || reply.Plan.Objects[0].MariaDBHashCreateColumn != createSource.MariaDBHashCreateColumn) {
			o.mariaDBHashCreateSource = nil
			o.physicalDDL.Close()
			return reject("The original ordinary InnoDB target changed. Inspect it again before reviewing initial HASH conversion.")
		}
		if e == nil && (keyCreate || keyResize) && (reply.Plan == nil || len(reply.Plan.Objects) != 1 ||
			reply.Plan.Objects[0].Target != draft.Target || reply.Plan.Objects[0].Identity != keySource.Identity ||
			reply.Plan.Objects[0].Fingerprint != keySource.Fingerprint ||
			reply.Plan.Objects[0].MariaDBKeyCreateColumn != keySource.MariaDBKeyCreateColumn ||
			reply.Plan.Objects[0].PartitionMethod != keySource.PartitionMethod) {
			if keyCreate {
				o.mariaDBKeyCreateSource = nil
			} else {
				o.mariaDBKeyResizeSource = nil
			}
			o.physicalDDL.Close()
			return reject("The original KEY source changed. Inspect it again before Preview.")
		}
		if e == nil && list && (reply.Plan == nil || len(reply.Plan.Objects) != 1 ||
			reply.Plan.Objects[0].Target != draft.Target || reply.Plan.Objects[0].Identity != listSource.Identity ||
			reply.Plan.Objects[0].Fingerprint != listSource.Fingerprint ||
			reply.Plan.Objects[0].MariaDBFiniteRangeColumn != listSource.MariaDBFiniteRangeColumn ||
			reply.Plan.Objects[0].PartitionMethod != listSource.PartitionMethod) {
			o.mariaDBListSource = nil
			o.physicalDDL.Close()
			return reject("The inspected LIST source changed. Inspect it again before Preview.")
		}
		if e == nil && resize && (reply.Plan == nil || len(reply.Plan.Objects) != 1 ||
			reply.Plan.Objects[0].Target != draft.Target || reply.Plan.Objects[0].Identity != hashSource.Identity ||
			reply.Plan.Objects[0].Fingerprint != hashSource.Fingerprint) {
			o.mariaDBHashResizeSource = nil
			o.physicalDDL.Close()
			return reject("The inspected HASH source changed. Inspect it again before reviewing a resize.")
		}
		if e == nil && dropInterior && (reply.Plan == nil || len(reply.Plan.Objects) != 1 ||
			reply.Plan.Objects[0].Identity != interiorSource.Identity || reply.Plan.Objects[0].Fingerprint != interiorSource.Fingerprint) {
			o.mariaDBRangeInteriorDropSource = nil
			o.physicalDDL.Close()
			return reject("The original finite RANGE dictionary changed. Inspect the table again before Preview.")
		}
		if e == nil && finiteRange {
			if reply.Plan == nil || len(reply.Plan.Objects) != 1 || reply.Plan.Objects[0].Identity != finiteSource.Identity ||
				reply.Plan.Objects[0].Fingerprint != finiteSource.Fingerprint || reply.Plan.Objects[0].MariaDBFiniteRangeColumn != finiteSource.MariaDBFiniteRangeColumn {
				o.mariaDBFiniteRangeSource = nil
				o.physicalDDL.Close()
				return reject("The inspected InnoDB target changed. Inspect it again before reviewing finite RANGE creation.")
			}
		}
		if e == nil && remove && (reply.Plan == nil || len(reply.Plan.Objects) != 1 ||
			reply.Plan.Objects[0].Identity != removeSource.Identity || reply.Plan.Objects[0].Fingerprint != removeSource.Fingerprint) {
			o.mariaDBFiniteRangeRemoveSource = nil
			o.physicalDDL.Close()
			return reject("The inspected InnoDB layout changed. Inspect it again before reviewing finite RANGE removal.")
		}
	case "structure.physical.apply":
		reply, e = o.physicalDDL.Apply(ctx, physical, *c.Structure.Physical.Apply)
	case "structure.physical.status":
		reply = o.physicalDDL.Status()
	case "structure.physical.reconcile":
		o.invalidateGrant()
		reply, e = o.physicalDDL.Reconcile(ctx, physical)
	case "structure.physical.close":
		o.invalidateGrant()
		if !o.physicalDDL.Close() {
			return reject("Physical execution evidence requires explicit reconciliation before closing.")
		}
		o.mariaDBStorageConversionSource = nil
		o.mariaDBFiniteRangeSource = nil
		o.mariaDBFiniteRangeRemoveSource = nil
		o.mariaDBRangeTruncateSource = nil
		o.mariaDBRangeExchangeSource = nil
		o.mariaDBRangeInteriorDropSource = nil
		o.mariaDBHashResizeSource = nil
		o.mariaDBHashCreateSource = nil
		o.mariaDBListSource = nil
		o.mariaDBKeyCreateSource = nil
		o.mariaDBKeyResizeSource = nil
		reply = o.physicalDDL.Status()
	default:
		return reject("Unknown physical request.")
	}
	if e != nil {
		return reject(e.Error())
	}
	r := protocol.Response{Type: c.Type + ".result", Connected: a.TransactionStatus() != "unknown", TransactionStatus: a.TransactionStatus(), Structure: &tableedit.Reply{Physical: &reply}}
	raw, err := json.Marshal(r)
	if err != nil || len(raw) > 8<<20 {
		return reject("Physical metadata exceeds the response limit. Retained execution status remains available.")
	}
	return r
}
