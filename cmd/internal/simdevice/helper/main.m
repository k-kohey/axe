// Shows the screen of a booted simulator to axe and passes touches and keys on to it.
//
//   helper <developer directory of Xcode> <device set, empty for the one of Xcode> <UDID>
//
// Every line of stdin is a request in JSON. Every answer on stdout is a line of JSON with the id of its
// request, followed by as many bytes as "size" says:
//
//   {"id":1,"do":"touch","phase":"down","x":0.5,"y":0.9}   {"id":1}
//   {"id":2,"do":"keys","keys":[[4,1],[4,0]]}              {"id":2}
//   {"id":3,"do":"frame","after":7}                        {"id":3,"number":8,"width":602,"height":1310,"size":81234}<JPEG>
//   {"id":4,"do":"screenshot"}                             {"id":4,"size":334802}<PNG>
//
// The phases of a touch are "down", "move", "up" and "cancel". Without a finger on the screen, only "down"
// counts. An answer with "error" says what went wrong. The first one, with the id 0, comes when the screen is
// there, and has its size in points. The helper ends with its stdin or with the simulator. It writes the
// reason to stderr.

#import <objc/runtime.h>
#import <pthread.h>

#import "device.h"
#import "input.h"
#import "picture.h"
#import "screen.h"

static int answers; // the stdout of the start
static NSString *developerDir;

static void endBecause(NSString *reason) __attribute__((noreturn));
static void endBecause(NSString *reason) {
    fprintf(stderr, "%s\n", reason.UTF8String);
    _exit(1);
}

// Exceptions mostly tell that an Xcode is not supported yet, so this adds which one it is.
static void endBecauseOfException(NSException *exception) {
    NSString *contents = developerDir.stringByDeletingLastPathComponent;
    NSString *xcode = [NSDictionary dictionaryWithContentsOfFile:[contents stringByAppendingPathComponent:@"version.plist"]][@"CFBundleShortVersionString"];
    NSString *simulator = [NSBundle bundleWithPath:@"/Library/Developer/PrivateFrameworks/CoreSimulator.framework"].infoDictionary[@"CFBundleVersion"];
    endBecause([NSString stringWithFormat:@"%@ (Xcode %@, CoreSimulator %@)", exception.reason, xcode ?: @"?", simulator ?: @"?"]);
}

void expectMethods(id object, Protocol *protocol) {
    unsigned int count = 0;
    struct objc_method_description *methods = protocol_copyMethodDescriptionList(protocol, YES, YES, &count);
    NSString *missing = nil;
    for (unsigned int i = 0; i < count && !missing; i++) {
        if (![object respondsToSelector:methods[i].name]) missing = NSStringFromSelector(methods[i].name);
    }
    free(methods);
    if (!missing) return;
    [NSException raise:@"Unsupported" format:@"%@ of this Xcode has no method %@", object ? NSStringFromClass([object class]) : @(protocol_getName(protocol)), missing];
}

void expectSymbol(const void *symbol, const char *name) {
    if (!symbol) [NSException raise:@"Unsupported" format:@"This Xcode has no function %s", name];
}

static void writeAll(const void *bytes, size_t length) {
    while (length) {
        ssize_t written = write(answers, bytes, length);
        if (written < 0 && errno == EINTR) continue;
        if (written < 0) return; // axe has ended, which the end of stdin tells as well
        bytes = (const char *)bytes + written;
        length -= (size_t)written;
    }
}

static void answer(NSNumber *request, NSDictionary *fields, NSData *data) {
    static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
    NSMutableDictionary *all = [NSMutableDictionary dictionaryWithDictionary:fields];
    all[@"id"] = request;
    if (data) all[@"size"] = @(data.length);
    NSMutableData *line = [NSJSONSerialization dataWithJSONObject:all options:0 error:NULL].mutableCopy;
    [line appendBytes:"\n" length:1];
    pthread_mutex_lock(&lock);
    writeAll(line.bytes, line.length);
    writeAll(data.bytes, data.length);
    pthread_mutex_unlock(&lock);
}

@interface Helper : NSObject
@end

@implementation Helper {
    id<Device> _device;
    CGSize _points;
    dispatch_source_t _timer;

    // For the queue of _screens.
    Screens *_screens;
    Frames *_frames;
    BOOL _ready;

    // For _inputQueue, which can hang together with the simulator.
    dispatch_queue_t _inputQueue;
    Input *_input;
    BOOL _touching; // whether the finger may be on the screen
    CGPoint _finger;
    NSMutableIndexSet *_pressed; // the keys that may be down
}

- (instancetype)initWithDevice:(id<Device>)device {
    if (!(self = [super init])) return nil;
    _device = device;
    id<DeviceType> type = [device deviceType];
    expectMethods(type, @protocol(DeviceType));
    CGSize pixels = [type mainScreenSize];
    _points = CGSizeMake(round(pixels.width / [type mainScreenScale]), round(pixels.height / [type mainScreenScale]));
    _inputQueue = dispatch_queue_create("input", DISPATCH_QUEUE_SERIAL_WITH_AUTORELEASE_POOL);
    _pressed = [NSMutableIndexSet indexSet];
    _screens = [[Screens alloc] initWithDevice:device];
    _frames = [[Frames alloc] initWithScreens:_screens];
    __weak Helper *weakSelf = self;
    _screens.changed = ^{
      [weakSelf screenChanged];
    };
    return self;
}

- (void)start {
    // On a queue of its own, so that it also notices the end of a simulator that hangs.
    _timer = dispatch_source_create(DISPATCH_SOURCE_TYPE_TIMER, 0, 0, dispatch_queue_create("state", DISPATCH_QUEUE_SERIAL));
    dispatch_source_set_timer(_timer, DISPATCH_TIME_NOW, NSEC_PER_SEC / 2, NSEC_PER_SEC / 10);
    dispatch_source_set_event_handler(_timer, ^{
      unsigned long long state = [self->_device state];
      if (state == DeviceStateBooting) return;
      if (state != DeviceStateBooted) endBecause(@"the simulator is not running anymore");
      dispatch_async(self->_screens.queue, ^{
        if (!self->_screens.surface) [self->_screens find];
        [self tellWhenReady];
      });
    });
    dispatch_resume(_timer);
}

- (void)screenChanged {
    [_frames screenChanged];
    [self tellWhenReady];
}

- (void)tellWhenReady {
    if (_ready || !_screens.surface) return;
    _ready = YES;
    answer(@0, @{@"width" : @(_points.width), @"height" : @(_points.height)}, nil);
}

- (void)handle:(NSDictionary *)request {
    NSNumber *number = request[@"id"];
    NSString *kind = request[@"do"];
    if ([kind isEqual:@"frame"]) {
        dispatch_async(_screens.queue, ^{
          [self->_frames frameAfter:[request[@"after"] unsignedLongLongValue]
                             answer:^(NSData *jpeg, uint64_t count, size_t width, size_t height, NSString *error) {
                               if (error) return answer(number, @{@"error" : error}, nil);
                               answer(number, jpeg ? @{@"number" : @(count), @"width" : @(width), @"height" : @(height)} : nil, jpeg);
                             }];
        });
    } else if ([kind isEqual:@"screenshot"]) {
        dispatch_async(_screens.queue, ^{
          NSData *png = pngOfSurface(self->_screens.surface);
          answer(number, png ? nil : @{@"error" : @"cannot turn the screen into a PNG"}, png);
        });
    } else if ([kind isEqual:@"touch"]) {
        NSString *phase = request[@"phase"];
        CGPoint point = CGPointMake([request[@"x"] doubleValue], [request[@"y"] doubleValue]);
        [self input:^{
          if ([phase isEqual:@"down"]) {
              [self liftFinger]; // its up may have been lost. Without it, the finger would be dragged from there.
          } else if (!self->_touching) {
              return;
          }
          [self touch:point phase:[phase isEqual:@"up"] ? TouchUp : [phase isEqual:@"cancel"] ? TouchCancelled : TouchDown];
        }
             answer:number];
    } else if ([kind isEqual:@"keys"]) {
        [self input:^{
          for (NSArray *key in request[@"keys"]) [self key:[key[0] unsignedIntValue] down:[key[1] boolValue]];
        }
             answer:number];
    } else {
        answer(number, @{@"error" : @"unknown request"}, nil);
    }
}

- (void)input:(void (^)(void))action answer:(NSNumber *)number {
    dispatch_async(_inputQueue, ^{
      @try {
          [self connectInput];
          action();
          answer(number, nil, nil);
      } @catch (NSException *exception) {
          self->_input = nil; // the next input connects again
          answer(number, @{@"error" : exception.reason ?: exception.name}, nil);
      }
    });
}

- (void)connectInput {
    if (_input) return;
    _input = [[Input alloc] initWithDevice:_device];
    // Keys that are still down belong to a text that has failed.
    for (NSUInteger key = _pressed.firstIndex; key != NSNotFound; key = [_pressed indexGreaterThanIndex:key]) [self key:(uint32_t)key down:NO];
}

// What may be down is known before it is, and until it is up for sure. So an error of either leads to
// another attempt to lift it.
- (void)touch:(CGPoint)point phase:(TouchPhase)phase {
    _touching = YES;
    _finger = point;
    [_input touch:point phase:phase];
    _touching = phase == TouchDown;
}

- (void)key:(uint32_t)usage down:(BOOL)down {
    [_pressed addIndex:usage];
    [_input key:usage down:down];
    if (!down) [_pressed removeIndex:usage];
}

- (void)liftFinger {
    if (_touching) [self touch:_finger phase:TouchUp];
}

// The simulator can go on without axe, and then no finger may stay on its screen and no key down.
- (void)end {
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 2 * (int64_t)NSEC_PER_SEC), dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), ^{
      endBecause(@"the input hangs");
    });
    dispatch_async(_inputQueue, ^{
      @try {
          if (self->_touching || self->_pressed.count) [self connectInput];
          [self liftFinger];
      } @catch (NSException *exception) {
          endBecause(exception.reason ?: exception.name);
      }
      _exit(0);
    });
}

@end

int main(int argc, const char *argv[]) {
    // Whatever the frameworks print must not get between the answers.
    answers = fcntl(STDOUT_FILENO, F_DUPFD_CLOEXEC, 3);
    dup2(STDERR_FILENO, STDOUT_FILENO);
    signal(SIGPIPE, SIG_IGN); // so that the finger is lifted when axe was killed

    Helper *helper = nil;
    @autoreleasepool {
        if (argc != 4) endBecause(@"usage: helper <developer directory> <device set> <UDID>");
        developerDir = @(argv[1]);
        NSSetUncaughtExceptionHandler(endBecauseOfException);
        helper = [[Helper alloc] initWithDevice:findDevice(developerDir, @(argv[2]), @(argv[3]))];
        [helper start];
    }

    char *line = NULL;
    size_t capacity = 0;
    ssize_t length;
    while ((length = getline(&line, &capacity, stdin)) > 0) {
        if (line[length - 1] != '\n') break; // axe has ended within a request
        @autoreleasepool {
            NSData *data = [NSData dataWithBytes:line length:(size_t)length];
            NSDictionary *request = [NSJSONSerialization JSONObjectWithData:data options:0 error:NULL];
            if (![request isKindOfClass:NSDictionary.class]) endBecause(@"a request is no JSON object");
            [helper handle:request];
        }
    }
    [helper end];
    dispatch_main();
}
