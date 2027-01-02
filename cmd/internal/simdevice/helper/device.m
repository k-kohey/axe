#import "device.h"

#import <dlfcn.h>

static void fail(NSString *format, ...) NS_FORMAT_FUNCTION(1, 2) __attribute__((noreturn));
static void fail(NSString *format, ...) {
    va_list arguments;
    va_start(arguments, format);
    NSString *reason = [[NSString alloc] initWithFormat:format arguments:arguments];
    va_end(arguments);
    @throw [NSException exceptionWithName:@"NoDevice" reason:reason userInfo:nil];
}

static void *openFramework(NSString *path) { return dlopen(path.fileSystemRepresentation, RTLD_NOW | RTLD_GLOBAL); }

id<Device> findDevice(NSString *developerDir, NSString *set, NSString *udid) {
    if (!openFramework(@"/Library/Developer/PrivateFrameworks/CoreSimulator.framework/CoreSimulator")) fail(@"%s", dlerror());
    // Xcode 27 and Xcode 26 have it in different places.
    if (!openFramework([developerDir.stringByDeletingLastPathComponent stringByAppendingPathComponent:@"SharedFrameworks/SimulatorKit.framework/SimulatorKit"]) &&
        !openFramework([developerDir stringByAppendingPathComponent:@"Library/PrivateFrameworks/SimulatorKit.framework/SimulatorKit"])) {
        fail(@"%s", dlerror());
    }

    id<ServiceContextClass> class = (id)NSClassFromString(@"SimServiceContext");
    expectMethods(class, @protocol(ServiceContextClass));
    NSError *error = nil;
    id<ServiceContext> context = [class sharedServiceContextForDeveloperDir:developerDir error:&error];
    if (!context) fail(@"cannot use CoreSimulator: %@", error.localizedDescription);
    expectMethods(context, @protocol(ServiceContext));
    id<DeviceSet> devices = set.length ? [context deviceSetWithPath:set error:&error] : [context defaultDeviceSetWithError:&error];
    if (!devices) fail(@"cannot open the device set: %@", error.localizedDescription);
    expectMethods(devices, @protocol(DeviceSet));
    for (id<Device> device in [devices availableDevices]) {
        expectMethods(device, @protocol(Device));
        if ([[device UDID].UUIDString caseInsensitiveCompare:udid] == NSOrderedSame) return device;
    }
    fail(@"there is no simulator %@", udid);
}
