// Stands in for a command that axe runs: runs the real one and appends its times to $LOOPTIME_TRACE.
// A shell script would add about 10 ms to every command.
#include <errno.h>
#include <fcntl.h>
#include <libgen.h>
#include <limits.h>
#include <mach-o/dyld.h>
#include <signal.h>
#include <spawn.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>

extern char **environ;

static double now(void) { return clock_gettime_nsec_np(CLOCK_REALTIME) / 1e9; }

// real/<name> next to the shim if it exists, or else the first <name> in PATH outside of its folder.
static int find(const char *self, char *out) {
    char folder[PATH_MAX], name[NAME_MAX], copy[PATH_MAX];
    strlcpy(copy, self, sizeof copy);
    strlcpy(folder, dirname(copy), sizeof folder);
    strlcpy(copy, self, sizeof copy);
    strlcpy(name, basename(copy), sizeof name);
    snprintf(out, PATH_MAX, "%s/real/%s", folder, name);
    if (access(out, X_OK) == 0) return 1;
    char *path = strdup(getenv("PATH") ?: "/usr/bin:/bin");
    for (char *p = strtok(path, ":"); p; p = strtok(NULL, ":")) {
        char resolved[PATH_MAX];
        if (!realpath(p, resolved) || strcmp(resolved, folder) == 0) continue;
        snprintf(out, PATH_MAX, "%s/%s", p, name);
        if (access(out, X_OK) == 0) return 1;
    }
    return 0;
}

int main(int argc, char **argv) {
    char raw[PATH_MAX], self[PATH_MAX], real[PATH_MAX];
    uint32_t size = sizeof raw;
    if (_NSGetExecutablePath(raw, &size) || !realpath(raw, self) || !find(self, real)) {
        fprintf(stderr, "looptime: cannot find the real %s\n", argv[0]);
        return 127;
    }
    double start = now();
    pid_t pid;
    int status = 0, error = posix_spawn(&pid, real, NULL, NULL, argv, environ);
    if (error) {
        fprintf(stderr, "looptime: %s: %s\n", real, strerror(error));
        return 127;
    }
    while (waitpid(pid, &status, 0) < 0 && errno == EINTR) {}
    double end = now();

    const char *trace = getenv("LOOPTIME_TRACE");
    int fd = trace ? open(trace, O_WRONLY | O_APPEND | O_CREAT, 0600) : -1;
    if (fd >= 0) {
        // Tab-separated, in one write, so that commands that run at once do not mix their lines.
        char line[4096];
        int n = snprintf(line, sizeof line, "%.6f\t%.6f\t%d\t%s", start, end,
                         WIFEXITED(status) ? WEXITSTATUS(status) : 128 + WTERMSIG(status), basename(self));
        for (int i = 1; i < argc && n < (int)sizeof line - 200; i++) n += snprintf(line + n, 160, "\t%.150s", argv[i]);
        for (char *c = line; *c; c++) if (*c == '\n') *c = ' ';
        line[n] = '\n';
        write(fd, line, n + 1);
        close(fd);
    }
    if (WIFSIGNALED(status)) {
        signal(WTERMSIG(status), SIG_DFL);
        kill(getpid(), WTERMSIG(status));
    }
    return WEXITSTATUS(status);
}
