#import <Foundation/Foundation.h>
#import <UIKit/UIKit.h>
#import <dlfcn.h>
#import <pthread.h>
#import <sys/socket.h>
#import <sys/un.h>
#import <unistd.h>

#define LOG(fmt, ...) NSLog(@"[axe-loader] " fmt, ##__VA_ARGS__)

// Shows the preview. Returns the reply to axe, which the caller must free.
typedef char *(*RefreshFunc)(void);

// Main thread only. Set once a preview is shown, so that the refresh at launch neither
// repeats nor resets one that a reload command has already mounted.
static BOOL didMount = NO;

// Whether the app has set up its UI, so that it does not replace the preview afterwards.
static BOOL appIsReady(void) {
    for (UIScene *scene in UIApplication.sharedApplication.connectedScenes) {
        if (![scene isKindOfClass:[UIWindowScene class]]) continue;
        if (scene.activationState != UISceneActivationStateForegroundActive) continue;
        if (((UIWindowScene *)scene).windows.firstObject.rootViewController) return YES;
    }
    return NO;
}

static BOOL appHasWindow(void) {
    for (UIScene *scene in UIApplication.sharedApplication.connectedScenes) {
        if ([scene isKindOfClass:[UIWindowScene class]] && ((UIWindowScene *)scene).windows.count > 0) return YES;
    }
    return NO;
}

static const useconds_t pollMicros = 50 * 1000;
// The app may never become active, e.g. while it asks for a permission. After 3 seconds the
// preview is mounted into whatever window exists.
static const int readyPollCount = 60;
// Without any window there is nowhere to mount it. Give up after 12 seconds, which is before
// axe stops waiting for the reply.
static const int windowPollCount = 240;

// Main thread only. Whether to mount the preview at the given poll, counted from 0.
static BOOL shouldMount(int poll) {
    if (didMount || appIsReady() || poll >= windowPollCount) return YES;
    return poll >= readyPollCount && appHasWindow();
}

static char *mount(RefreshFunc refresh) {
    char *result = refresh();
    if (strncmp(result, "OK", 2) == 0) didMount = YES;
    LOG("Preview refresh: %s", result);
    return result;
}

static void reply(int client, const char *prefix, const char *message) {
    // One line per response.
    char *line = NULL;
    int length = asprintf(&line, "%s%s\n", prefix, message);
    if (length < 0) return;
    for (int i = 0; i < length - 1; i++) {
        if (line[i] == '\n') line[i] = ' ';
    }
    write(client, line, length);
    free(line);
}

static void load(int client, const char *path) {
    LOG("Loading dylib: %s", path);
    void *handle = dlopen(path, RTLD_NOW);
    if (!handle) {
        const char *err = dlerror();
        LOG("dlopen failed: %s", err ? err : "unknown");
        reply(client, "ERR:", err ? err : "unknown");
        return;
    }
    RefreshFunc refresh = (RefreshFunc)dlsym(handle, "axe_preview_refresh");
    if (!refresh) {
        reply(client, "ERR:", "axe_preview_refresh not found");
        return;
    }

    __block BOOL ready = NO;
    for (int poll = 0; !ready; poll++) {
        if (poll > 0) usleep(pollMicros);
        dispatch_sync(dispatch_get_main_queue(), ^{ ready = shouldMount(poll); });
    }
    __block char *result = NULL;
    dispatch_sync(dispatch_get_main_queue(), ^{ result = mount(refresh); });
    reply(client, "", result);
    free(result);
}

static void *listener_thread(void *arg) {
    const char *sock_path = (const char *)arg;

    // Remove stale socket file if it exists
    unlink(sock_path);

    int fd = socket(AF_UNIX, SOCK_STREAM, 0);
    if (fd < 0) { LOG("socket() failed: %s", strerror(errno)); return NULL; }

    struct sockaddr_un addr;
    memset(&addr, 0, sizeof(addr));
    addr.sun_family = AF_UNIX;
    strlcpy(addr.sun_path, sock_path, sizeof(addr.sun_path));

    if (bind(fd, (struct sockaddr *)&addr, sizeof(addr)) < 0) {
        LOG("bind() failed: %s", strerror(errno));
        close(fd);
        return NULL;
    }
    if (listen(fd, 5) < 0) {
        LOG("listen() failed: %s", strerror(errno));
        close(fd);
        return NULL;
    }

    LOG("Listening on %s", sock_path);

    while (1) {
        int client = accept(fd, NULL, NULL);
        if (client < 0) { LOG("accept() failed: %s", strerror(errno)); continue; }

        char buf[4096];
        ssize_t n = read(client, buf, sizeof(buf) - 1);
        if (n <= 0) { close(client); continue; }
        buf[n] = '\0';

        // Trim trailing newline
        while (n > 0 && (buf[n-1] == '\n' || buf[n-1] == '\r')) { buf[--n] = '\0'; }

        if (strcmp(buf, "PING") == 0) {
            reply(client, "", "OK");
        } else {
            @autoreleasepool { load(client, buf); }
        }
        close(client);
    }
    return NULL;
}

// Mounts the preview injected at launch, unless a reload command does so first.
static void mountAtLaunch(int poll) {
    if (didMount) return;
    if (!shouldMount(poll)) {
        dispatch_after(dispatch_time(DISPATCH_TIME_NOW, pollMicros * NSEC_PER_USEC),
                       dispatch_get_main_queue(), ^{ mountAtLaunch(poll + 1); });
        return;
    }
    RefreshFunc refresh = (RefreshFunc)dlsym(RTLD_DEFAULT, "axe_preview_refresh");
    if (refresh) free(mount(refresh));
}

__attribute__((constructor))
static void axe_loader_init(void) {
    const char *sock_path = getenv("AXE_PREVIEW_SOCKET_PATH");
    if (!sock_path || strlen(sock_path) == 0) {
        LOG("AXE_PREVIEW_SOCKET_PATH not set, loader inactive");
        return;
    }

    // Copy the path so it persists for the thread
    char *path_copy = strdup(sock_path);
    pthread_t tid;
    if (pthread_create(&tid, NULL, listener_thread, path_copy) != 0) {
        LOG("pthread_create failed");
        free(path_copy);
        return;
    }
    pthread_detach(tid);
    LOG("Loader initialized, socket: %s", sock_path);

    dispatch_async(dispatch_get_main_queue(), ^{ mountAtLaunch(0); });
}
