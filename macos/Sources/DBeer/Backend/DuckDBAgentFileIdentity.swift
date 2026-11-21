import Darwin
import Foundation

struct DuckDBAgentFileIdentity: Codable, Sendable, Equatable {
    static let capability = "duckdbAgentFileIdentityV1"
    let device: String
    let inode: String

    var isValid: Bool {
        guard let deviceNumber = UInt32(device), let inodeNumber = UInt64(inode), inodeNumber != 0 else { return false }
        return device == String(deviceNumber) && inode == String(inodeNumber)
    }
}

struct DuckDBAgentFileLease {
    let identity: DuckDBAgentFileIdentity
    // A live descriptor prevents the filesystem from recycling the approved inode.
    private let handle: FileHandle

    static func open(at path: String) -> Self? {
        guard DuckDBSettings(path: path).isValid else { return nil }
        return path.withCString { rawPath in
            guard let resolved = realpath(rawPath, nil) else { return nil }
            defer { free(resolved) }
            let descriptor = Darwin.open(resolved, O_EVTONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK)
            guard descriptor >= 0 else { return nil }
            let handle = FileHandle(fileDescriptor: descriptor, closeOnDealloc: true)
            var attributes = stat()
            var filesystem = statfs()
            guard fstat(descriptor, &attributes) == 0, attributes.st_mode & S_IFMT == S_IFREG,
                  attributes.st_nlink == 1, attributes.st_ino != 0, fstatfs(descriptor, &filesystem) == 0,
                  filesystem.f_flags & UInt32(MNT_LOCAL) != 0 else { return nil }
            let identity = DuckDBAgentFileIdentity(device: String(UInt32(bitPattern: attributes.st_dev)),
                                                   inode: String(attributes.st_ino))
            return Self(identity: identity, handle: handle)
        }
    }
}
