#import "screen.h"
#import "picture.h"

#import <time.h>

static double seconds(void) { return clock_gettime_nsec_np(CLOCK_UPTIME_RAW) / 1e9; }

@implementation Screens {
    id<Device> _device;
    id<DeviceIO> _io;
    NSMutableDictionary<NSString *, id<Screen>> *_screens;
}

- (instancetype)initWithDevice:(id<Device>)device {
    if ((self = [super init])) {
        _device = device;
        _screens = [NSMutableDictionary dictionary];
        _queue = dispatch_queue_create("screen", DISPATCH_QUEUE_SERIAL_WITH_AUTORELEASE_POOL);
    }
    return self;
}

- (void)find {
    if (!_io) {
        _io = [_device io];
        if (!_io) return;
        expectMethods(_io, @protocol(DeviceIO));
    }
    [_io updateIOPorts];
    for (id<Port> port in [_io deviceIOPorts]) {
        expectMethods(port, @protocol(Port));
        id descriptor = [port descriptor];
        if ([descriptor respondsToSelector:@selector(enumerateScreensWithCompletionQueue:completionHandler:)]) {
            __weak Screens *weakSelf = self;
            [descriptor enumerateScreensWithCompletionQueue:_queue
                                          completionHandler:^(NSArray *screens) {
                                            for (id screen in screens) [weakSelf add:screen];
                                          }];
        } else if ([[[port portIdentifier] description] isEqualToString:@"com.apple.framebuffer.display"] &&
                   [descriptor respondsToSelector:@selector(framebufferSurface)]) {
            [self add:descriptor];
        }
    }
}

// Xcode 27 lists the same screen on two ports.
- (void)add:(id<Screen>)screen {
    NSString *identifier = [NSString stringWithFormat:@"%p", screen];
    if ([(id)screen respondsToSelector:@selector(screenProperties)]) {
        id<ScreenProperties> properties = [(id<IdentifiedScreen>)screen screenProperties];
        expectMethods(properties, @protocol(ScreenProperties));
        identifier = [[properties uniqueId] description] ?: identifier;
    }
    if (_screens[identifier]) return;
    expectMethods(screen, @protocol(Screen));
    _screens[identifier] = screen;
    __weak Screens *weakSelf = self;
    void (^changed)(void) = ^{
      if (weakSelf.changed) weakSelf.changed();
    };
    [screen registerScreenCallbacksWithUUID:NSUUID.UUID
                              callbackQueue:_queue
                              frameCallback:changed
                    surfacesChangedCallback:^(id unmasked, id masked) {
                      changed();
                    }
                  propertiesChangedCallback:^(id properties){
                  }];
    changed();
}

- (IOSurface *)surface {
    IOSurface *largest = nil;
    for (id<Screen> screen in _screens.allValues) {
        IOSurface *surface = [screen framebufferSurface];
        if (surface.width * surface.height > largest.width * largest.height) largest = surface;
    }
    return largest;
}

@end

// A full frame would be larger than what the browser shows, and take four times as long to transfer.
static const double frameScale = 0.5;
// How long a request waits for a change.
static const double frameWait = 0.2;
// The simulator can report a change before all of it is in the picture. If nothing follows, that
// picture would stay. So the last one is taken again after this time.
static const double settleTime = 0.1;

@interface FrameRequest : NSObject
@property uint64_t after;
@property(copy) FrameAnswer answer;
@end
@implementation FrameRequest
@end

@implementation Frames {
    Screens *_screens;
    JPEGEncoder *_encoder;
    NSMutableArray<FrameRequest *> *_waiting;
    NSData *_jpeg;
    uint64_t _number; // of _jpeg
    double _changedAt, _encodedAt;
}

- (instancetype)initWithScreens:(Screens *)screens {
    if ((self = [super init])) {
        _screens = screens;
        _encoder = [JPEGEncoder new];
        _waiting = [NSMutableArray array];
    }
    return self;
}

- (void)screenChanged {
    _changedAt = seconds();
    [self serve];
}

- (void)frameAfter:(uint64_t)number answer:(FrameAnswer)answer {
    FrameRequest *request = [FrameRequest new];
    request.after = number;
    request.answer = answer;
    [_waiting addObject:request];
    [self serve];
    if (![_waiting containsObject:request]) return;
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(frameWait * NSEC_PER_SEC)), _screens.queue, ^{
      [self serve];
      if (![self->_waiting containsObject:request]) return;
      [self->_waiting removeObject:request];
      answer(nil, number, 0, 0, nil);
    });
}

- (BOOL)isOutdated {
    return _encodedAt <= _changedAt || (_encodedAt < _changedAt + settleTime && seconds() >= _changedAt + settleTime);
}

- (void)serve {
    if (!_waiting.count) return;
    NSString *error = nil;
    if (self.isOutdated) {
        double start = seconds();
        NSData *jpeg = [_encoder encode:_screens.surface scale:frameScale];
        if (jpeg) {
            _jpeg = jpeg;
            _number++;
            _encodedAt = start;
        } else {
            error = @"cannot turn the screen into a JPEG";
        }
    }
    for (FrameRequest *request in _waiting.copy) {
        if (!error && _number <= request.after) continue;
        [_waiting removeObject:request];
        request.answer(error ? nil : _jpeg, _number, _encoder.width, _encoder.height, error);
    }
}

@end
