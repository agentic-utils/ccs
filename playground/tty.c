// Only loaded into the two practice tmux servers. A terminal that was in
// use at startup stays denied even after its owner closes it. Keep the
// next master allocated during a retry so forkpty can get past that slot.
#include <errno.h>
#include <fcntl.h>
#include <stdlib.h>
#include <unistd.h>
#include <util.h>

static pid_t retry_pty(int *master, char *name, struct termios *term, struct winsize *size) {
    int held[128], count = 0;
    pid_t pid;
    unsetenv("DYLD_INSERT_LIBRARIES");
    while ((pid = forkpty(master, name, term, size)) < 0 && errno == EPERM && count < 128) {
        int fd = posix_openpt(O_RDWR | O_NOCTTY);
        if (fd < 0)
            break;
        held[count++] = fd;
    }
    int saved = errno;
    while (count)
        close(held[--count]);
    errno = saved;
    return pid;
}

__attribute__((used, section("__DATA,__interpose")))
static const struct { void *replacement, *original; } hook = {retry_pty, forkpty};
