#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <stdarg.h>

/* OFD locks survive exec when a child inherits the same file description. */
__attribute__((visibility("hidden"))) int open(const char *path, int flags, ...) {
    int (*system_open)(const char *, int, ...) = dlsym(RTLD_NEXT, "open");
    if (!system_open) {
        errno = ENOSYS;
        return -1;
    }
    flags |= O_CLOEXEC;
    if (!(flags & O_CREAT)) {
        return system_open(path, flags);
    }
    va_list args;
    va_start(args, flags);
    int mode = va_arg(args, int);
    va_end(args);
    return system_open(path, flags, mode);
}

/* Linked privately into DuckDB's filesystem object. A POSIX record lock
 * disappears when this helper closes any descriptor referring to the inode. */
__attribute__((visibility("hidden"))) int fcntl(int fd, int command, ...) {
    int (*system_fcntl)(int, int, ...) = dlsym(RTLD_NEXT, "fcntl");
    if (!system_fcntl) {
        errno = ENOSYS;
        return -1;
    }

    va_list args;
    va_start(args, command);
    int result;
    switch (command) {
        case F_SETLK:
        case F_GETLK:
            result = system_fcntl(fd, command == F_SETLK ? F_OFD_SETLK : F_OFD_GETLK,
                                  va_arg(args, struct flock *));
            break;
        case F_NOCACHE:
            result = system_fcntl(fd, command, va_arg(args, int));
            break;
        case F_FULLFSYNC:
            result = system_fcntl(fd, command);
            break;
        default:
            errno = EINVAL;
            result = -1;
            break;
    }
    va_end(args);
    return result;
}
