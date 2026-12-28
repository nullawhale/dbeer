package session

import "dbeer/helper/internal/adapter"

// The owner lookup is private to this manager and requires an exact saved
// path. Local links never accept an instance identity supplied on the wire.
func (owner *owner) duckDBLinkOrigin(path string) adapter.OpenFunc {
	if owner == nil {
		return nil
	}
	owner.controlMu.Lock()
	defer owner.controlMu.Unlock()
	if owner.stopRequested || owner.closedPhysical || owner.linkPath != path {
		return nil
	}
	return owner.linkOpener
}
