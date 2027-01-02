// Replaces helper/device.m and the frameworks of Xcode by a simulator in memory, for TestHelper:
//
//   helper <developer directory> <log file> <what is special about it>
//
// It logs the input that arrives. Like an app, it shows something else after every touch: a gray that is
// the darker the more there were.

#import "../helper/device.h"

static FILE *inputs;
static NSString *special;
static void (^screenChanged)(void);

#pragma mark - Input

// A message begins like one of SimulatorKit. The text says what it is about.
typedef struct {
    TouchMessage header;
    TouchMessagePart parts[2];
    char text[64];
} FakeMessage;

static FakeMessage *newMessage(NSString *text) {
    FakeMessage *message = calloc(1, sizeof(FakeMessage));
    strlcpy(message->text, text.UTF8String, sizeof(message->text));
    return message;
}

// Stand in for the functions of SimulatorKit.
__attribute__((used)) void *IndigoHIDMessageForMouseNSEvent(CGPoint *point, CGPoint *second, uint32_t target, NSUInteger type, CGSize screen, NSUInteger edge) {
    FakeMessage *message = newMessage([NSString stringWithFormat:@"%@ %g,%g", type == 1 ? @"down" : type == 2 ? @"up" : @"unknown", point->x, point->y]);
    message->header.partSize = sizeof(TouchMessagePart);
    message->header.partCount = 2;
    for (int i = 0; i < 2; i++) message->parts[i].type = 11, message->parts[i].mask = 3;
    if ([special isEqual:@"has other messages"]) message->parts[1].type = 12;
    return message;
}

__attribute__((used)) void *IndigoHIDMessageForKeyboardArbitrary(uint32_t usage, uint32_t state) {
    return newMessage([NSString stringWithFormat:@"key %u %s", usage, state == 1 ? "down" : state == 2 ? "up" : "unknown"]);
}

__attribute__((objc_runtime_name("_TtC12SimulatorKit24SimDeviceLegacyHIDClient")))
@interface FakeInputClient : NSObject <InputClient>
@end

@implementation FakeInputClient

- (id)initWithDevice:(id)device error:(NSError **)error { return [super init]; }

- (void)sendWithMessage:(void *)message
           freeWhenDone:(BOOL)freeWhenDone
        completionQueue:(dispatch_queue_t)queue
             completion:(void (^)(NSError *error))completion {
    static int count;
    BOOL refused = [special isEqual:[NSString stringWithFormat:@"refuses input %d", ++count]];
    FakeMessage *fake = message;
    const char *cancelled = fake->parts[0].mask == 0x83 && fake->parts[1].mask == 0x83 ? " cancelled" : "";
    fprintf(inputs, "%s%s%s\n", fake->text, cancelled, refused ? " refused" : "");
    free(message);
    if (!refused && screenChanged) screenChanged();
    dispatch_async(queue, ^{
      completion(refused ? [NSError errorWithDomain:@"Hoge" code:1 userInfo:@{NSLocalizedDescriptionKey : @"no Hoge"}] : nil);
    });
}

@end

#pragma mark - Screen

@interface FakeScreen : NSObject <Screen, Port>
@end

@implementation FakeScreen {
    IOSurface *_surface;
    uint8_t _gray;
}

- (instancetype)init {
    if ((self = [super init])) {
        _gray = 250;
        _surface = [[IOSurface alloc] initWithProperties:@{
            IOSurfacePropertyKeyWidth : @1206,
            IOSurfacePropertyKeyHeight : @2622,
            IOSurfacePropertyKeyBytesPerElement : @4,
            IOSurfacePropertyKeyPixelFormat : @((uint32_t)'BGRA'),
        }];
        [self fill];
    }
    return self;
}

- (void)fill {
    [_surface lockWithOptions:0 seed:NULL];
    memset(_surface.baseAddress, _gray, (size_t)_surface.allocationSize);
    [_surface unlockWithOptions:0 seed:NULL];
}

- (id)portIdentifier { return @"com.apple.framebuffer.display"; }
- (id)descriptor { return self; }

- (IOSurface *)framebufferSurface {
    static int asked;
    return [special isEqual:@"has its screen late"] && asked++ < 3 ? nil : _surface;
}

- (void)registerScreenCallbacksWithUUID:(NSUUID *)uuid
                          callbackQueue:(dispatch_queue_t)queue
                          frameCallback:(void (^)(void))frame
                surfacesChangedCallback:(void (^)(id, id))surfaces
              propertiesChangedCallback:(void (^)(id))properties {
    screenChanged = ^{
      dispatch_async(queue, ^{
        // The simulator can report a change before it is in the picture.
        frame();
        dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 20 * (int64_t)NSEC_PER_MSEC), queue, ^{
          self->_gray -= 50;
          [self fill];
        });
      });
    };
}

@end

#pragma mark - Device

@interface FakeDevice : NSObject <Device, DeviceIO, DeviceType>
@end

@implementation FakeDevice {
    NSArray *_ports;
}
- (instancetype)init {
    if ((self = [super init])) _ports = @[ [FakeScreen new] ];
    return self;
}
- (NSUUID *)UDID { return NSUUID.UUID; }
- (id)deviceType { return self; }
- (id)io { return self; }
- (CGSize)mainScreenSize { return CGSizeMake(1206, 2622); }
- (float)mainScreenScale { return 3; }
- (void)updateIOPorts {
}
- (NSArray *)deviceIOPorts { return _ports; }
- (unsigned long long)state {
    static int asked;
    return [special isEqual:@"shuts down"] && asked++ > 0 ? 1 : DeviceStateBooted;
}
@end

id<Device> findDevice(NSString *developerDir, NSString *set, NSString *udid) {
    inputs = fopen(set.fileSystemRepresentation, "w");
    setvbuf(inputs, NULL, _IOLBF, 0);
    special = udid;
    if ([special isEqual:@"does not exist"]) [NSException raise:@"NoDevice" format:@"there is no simulator"];
    return [FakeDevice new];
}
