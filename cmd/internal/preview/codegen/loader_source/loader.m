#import <Foundation/Foundation.h>
#import <UIKit/UIKit.h>
#import <dlfcn.h>
#import <pthread.h>
#import <sys/socket.h>
#import <sys/un.h>
#import <time.h>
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
// An app with a window may never become active, e.g. while it asks for a permission. The
// preview is mounted anyway after this time. It is a guess, because nothing tells such an app
// from one that is about to become active. Mounting at once is no way out: axe would take its
// picture while the launch screen still covers the preview.
static const uint64_t activationWaitNanos = 3 * NSEC_PER_SEC;
// Without any window there is nowhere to mount the preview. Give up before axe stops waiting
// for the reply to its first request (launchTimeout in loader.go).
static const uint64_t windowWaitNanos = 50 * NSEC_PER_SEC;

static uint64_t nowNanos(void) { return clock_gettime_nsec_np(CLOCK_UPTIME_RAW); }

// Written once, before any other thread or block reads it.
static uint64_t launchedAt = 0;

// Main thread only. Whether to mount the preview now.
static BOOL shouldMount(void) {
    if (didMount || appIsReady()) return YES;
    // Counted from the first window rather than from the launch, which may be slow by itself.
    static uint64_t windowSeenAt = 0;
    uint64_t now = nowNanos();
    if (!windowSeenAt && appHasWindow()) windowSeenAt = now;
    if (windowSeenAt) return now - windowSeenAt >= activationWaitNanos;
    return now - launchedAt >= windowWaitNanos;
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
    // axe may have stopped waiting. The reply must not kill the app with SIGPIPE then.
    send(client, line, length, MSG_NOSIGNAL);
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
    while (YES) {
        dispatch_sync(dispatch_get_main_queue(), ^{ ready = shouldMount(); });
        if (ready) break;
        usleep(pollMicros);
    }
    __block char *result = NULL;
    dispatch_sync(dispatch_get_main_queue(), ^{ result = mount(refresh); });
    reply(client, "", result);
    free(result);
}

// Main thread only. Draws a frame along the edges of the window with the preview, or removes
// it. axe looks for the frame in screenshots to tell when the window has reached its final
// place: the app itself cannot see the animation with which the system opens it.
static const char *setLaunchFrame(BOOL visible) {
    static UIView *frame;
    [frame removeFromSuperview];
    frame = nil;
    if (!visible) return "OK";

    // The window that axe_preview_refresh mounts the preview in.
    UIWindow *window = nil;
    for (UIScene *scene in UIApplication.sharedApplication.connectedScenes) {
        if (![scene isKindOfClass:[UIWindowScene class]]) continue;
        window = ((UIWindowScene *)scene).windows.firstObject;
        if (window) break;
    }
    if (!window) return "ERR:the app has no window";

    frame = [[UIView alloc] initWithFrame:window.bounds];
    frame.autoresizingMask = UIViewAutoresizingFlexibleWidth | UIViewAutoresizingFlexibleHeight;
    frame.userInteractionEnabled = NO;
    frame.layer.borderWidth = 4;
    // Keep in sync with isLaunchFrameColor in launch_frame.go.
    frame.layer.borderColor = [UIColor colorWithDisplayP3Red:1 green:0 blue:1 alpha:1].CGColor;
    [window addSubview:frame];
    return "OK";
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
        } else if (strcmp(buf, "SHOW_LAUNCH_FRAME") == 0 || strcmp(buf, "HIDE_LAUNCH_FRAME") == 0) {
            BOOL visible = buf[0] == 'S';
            __block const char *result = NULL;
            dispatch_sync(dispatch_get_main_queue(), ^{ result = setLaunchFrame(visible); });
            reply(client, "", result);
        } else {
            @autoreleasepool { load(client, buf); }
        }
        close(client);
    }
    return NULL;
}

// Mounts the preview injected at launch, unless a reload command does so first.
static void mountAtLaunch(void) {
    if (didMount) return;
    if (!shouldMount()) {
        dispatch_after(dispatch_time(DISPATCH_TIME_NOW, pollMicros * NSEC_PER_USEC),
                       dispatch_get_main_queue(), ^{ mountAtLaunch(); });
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

    launchedAt = nowNanos();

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

    dispatch_async(dispatch_get_main_queue(), ^{ mountAtLaunch(); });
}
