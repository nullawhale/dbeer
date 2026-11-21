//go:build cgo && darwin && arm64

package duckdb

/*
#include <fcntl.h>
#include <libproc.h>
#include <sys/stat.h>
#include <unistd.h>
*/
import "C"

import (
	"errors"
	"unsafe"
)

type duckDBRegularDescriptor struct {
	identity fileIdentity
	flags    uint32
	links    uint16
}

// Capture only identities from the current process. No paths are required.
func captureDuckDBRegularDescriptors() (map[int32]duckDBRegularDescriptor, error) {
	const entrySize = int(C.sizeof_struct_proc_fdinfo)
	pid := C.getpid()
	hint := int(C.proc_pidinfo(pid, C.PROC_PIDLISTFDS, 0, nil, 0))
	const spareEntries = 16
	if hint < 0 || hint > (1<<31)-1-(spareEntries*entrySize) {
		return nil, errors.New("cannot size the open descriptor list")
	}
	entries := make([]C.struct_proc_fdinfo, hint/entrySize+spareEntries)
	capacityBytes := len(entries) * entrySize
	size := int(C.proc_pidinfo(pid, C.PROC_PIDLISTFDS, 0, unsafe.Pointer(&entries[0]), C.int(capacityBytes)))
	if size <= 0 || size >= capacityBytes || size%entrySize != 0 {
		return nil, errors.New("cannot capture a complete open descriptor list")
	}
	files := make(map[int32]duckDBRegularDescriptor)
	for _, entry := range entries[:size/entrySize] {
		if entry.proc_fdtype != C.PROX_FDTYPE_VNODE {
			continue
		}
		var vnode C.struct_vnode_fdinfo
		if C.proc_pidfdinfo(pid, entry.proc_fd, C.PROC_PIDFDVNODEINFO, unsafe.Pointer(&vnode), C.sizeof_struct_vnode_fdinfo) != C.sizeof_struct_vnode_fdinfo {
			return nil, errors.New("cannot verify the type of an open descriptor")
		}
		attributes := vnode.pvi.vi_stat
		if attributes.vst_mode&C.S_IFMT != C.S_IFREG {
			continue
		}
		files[int32(entry.proc_fd)] = duckDBRegularDescriptor{
			identity: fileIdentity{device: int32(attributes.vst_dev), inode: uint64(attributes.vst_ino)},
			flags:    uint32(vnode.pfi.fi_openflags),
			links:    uint16(attributes.vst_nlink),
		}
	}
	return files, nil
}

// The caller serializes the native acquire and requires a fresh database instance.
func attestDuckDBNativeOpen(before, after map[int32]duckDBRegularDescriptor, expected fileIdentity) bool {
	return attestDuckDBDescriptorMode(before, after, expected, false)
}

func attestDuckDBDescriptorMode(before, after map[int32]duckDBRegularDescriptor, expected fileIdentity, writable bool) bool {
	verified := false
	for fd, current := range after {
		if previous, ok := before[fd]; ok && previous.identity == current.identity {
			continue
		}
		if verified || current.identity != expected || current.links != 1 || current.flags&C.FREAD == 0 || (current.flags&C.FWRITE != 0) != writable {
			return false
		}
		verified = true
	}
	return verified
}
