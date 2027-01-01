#if defined(__APPLE__)
#define _DARWIN_C_SOURCE
#else
#define _GNU_SOURCE
#endif

#include <errno.h>
#include <fcntl.h>
#include <pwd.h>
#include <stddef.h>
#include <stdint.h>
#include <string.h>
#include <sys/file.h>
#include <sys/stat.h>
#include <unistd.h>

// Open lock file (0644) and acquire a non-blocking exclusive flock.
// Returns:
//   >= 0            : locked file descriptor
//   -1              : open() failed (or invalid path)
//   -2              : lock contended (EWOULDBLOCK / EAGAIN)
//   -(100 + errno)  : other flock() failure (ENOLCK, EOPNOTSUPP, etc.)
int32_t sbank_flock_open_nb(const char *path) {
    if (path == NULL) {
        return -1;
    }
    int fd;
    do {
        fd = open(path, O_CREAT | O_WRONLY, 0644);
    } while (fd < 0 && errno == EINTR);
    if (fd < 0) {
        return -1;
    }
    int rc;
    do {
        rc = flock(fd, LOCK_EX | LOCK_NB);
    } while (rc != 0 && errno == EINTR);
    if (rc != 0) {
        int err = errno;
        close(fd);
        if (err == EWOULDBLOCK || err == EAGAIN) {
            return -2;
        }
        if (err <= 0) {
            return -100;
        }
        return -(100 + err);
    }
    return (int32_t)fd;
}

int32_t sbank_flock_close(int32_t fd) {
    if (fd < 0) {
        return 0;
    }
    (void)flock((int)fd, LOCK_UN);
    (void)close((int)fd);
    return 0;
}

int32_t sbank_audit_verify_writable(const char *path) {
    if (path == NULL) {
        return -1;
    }
    int fd = open(path, O_CREAT | O_WRONLY | O_APPEND, 0640);
    if (fd < 0) {
        return -1;
    }
    (void)close(fd);
    return 0;
}

// Append bytes to audit log under an exclusive flock.
// Returns 0 on success, -1 on open error, -2 on flock error, -3 on write error.
int32_t sbank_audit_append_locked(const char *path, const uint8_t *data, size_t len) {
    if (path == NULL) {
        return -1;
    }
    int fd;
    do {
        fd = open(path, O_CREAT | O_WRONLY | O_APPEND, 0640);
    } while (fd < 0 && errno == EINTR);
    if (fd < 0) {
        return -1;
    }
    int flock_rc;
    do {
        flock_rc = flock(fd, LOCK_EX);
    } while (flock_rc != 0 && errno == EINTR);
    if (flock_rc != 0) {
        close(fd);
        return -2;
    }
    size_t written = 0;
    int32_t rc = 0;
    while (written < len) {
        ssize_t n = write(fd, data + written, len - written);
        if (n < 0) {
            if (errno == EINTR) {
                continue;
            }
            rc = -3;
            break;
        }
        if (n == 0) {
            rc = -3;
            break;
        }
        written += (size_t)n;
    }
    (void)flock(fd, LOCK_UN);
    (void)close(fd);
    return rc;
}

int32_t sbank_gethostname(uint8_t *buf, size_t cap) {
    if (buf == NULL || cap == 0) {
        return -1;
    }
    if (gethostname((char *)buf, cap) != 0) {
        return -1;
    }
    buf[cap - 1] = '\0';
    return (int32_t)strlen((const char *)buf);
}

int32_t sbank_current_username(uint8_t *buf, size_t cap) {
    if (buf == NULL || cap == 0) {
        return -1;
    }
    struct passwd *pw = getpwuid(getuid());
    if (pw == NULL || pw->pw_name == NULL) {
        return -1;
    }
    size_t n = strlen(pw->pw_name);
    if (n >= cap) {
        n = cap - 1;
    }
    memcpy(buf, pw->pw_name, n);
    buf[n] = '\0';
    return (int32_t)n;
}

int32_t sbank_is_executable(const char *path) {
    if (path == NULL) {
        return 0;
    }
    struct stat st;
    if (stat(path, &st) != 0) {
        return 0;
    }
    if (!S_ISREG(st.st_mode)) {
        return 0;
    }
    return access(path, X_OK) == 0 ? 1 : 0;
}
