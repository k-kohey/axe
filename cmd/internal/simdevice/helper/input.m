#import "input.h"

#import <dlfcn.h>

// How long the simulator may take to answer. The first answer needs over a second on a busy Mac.
static const int64_t answerLimit = 10 * (int64_t)NSEC_PER_SEC;

// Functions of SimulatorKit that make the messages of InputClient.
typedef void *(*TouchMessage)(CGPoint *point, CGPoint *secondPoint, uint32_t target, NSUInteger type, CGSize screen, NSUInteger edge);
typedef void *(*KeyMessage)(uint32_t usage, uint32_t state);

@implementation Input {
    id<InputClient> _client;
    TouchMessage _touchMessage;
    KeyMessage _keyMessage;
}

- (instancetype)initWithDevice:(id<Device>)device {
    if (!(self = [super init])) return nil;
    Class class = NSClassFromString(@"_TtC12SimulatorKit24SimDeviceLegacyHIDClient");
    _touchMessage = dlsym(RTLD_DEFAULT, "IndigoHIDMessageForMouseNSEvent");
    _keyMessage = dlsym(RTLD_DEFAULT, "IndigoHIDMessageForKeyboardArbitrary");
    expectSymbol((__bridge void *)class, "SimDeviceLegacyHIDClient");
    expectSymbol(_touchMessage, "IndigoHIDMessageForMouseNSEvent");
    expectSymbol(_keyMessage, "IndigoHIDMessageForKeyboardArbitrary");
    id client = [class alloc];
    expectMethods(client, @protocol(InputClient));
    NSError *error = nil;
    _client = [client initWithDevice:device error:&error];
    if (!_client) [NSException raise:@"InputFailed" format:@"The simulator does not take input: %@", error.localizedDescription];
    return self;
}

- (void)send:(void *)message {
    if (!message) [NSException raise:@"InputFailed" format:@"SimulatorKit has made no message of the input"];
    dispatch_semaphore_t taken = dispatch_semaphore_create(0);
    __block NSError *failure = nil;
    [_client sendWithMessage:message
                freeWhenDone:YES
             completionQueue:dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0)
                  completion:^(NSError *error) {
                    failure = error;
                    dispatch_semaphore_signal(taken);
                  }];
    if (dispatch_semaphore_wait(taken, dispatch_time(DISPATCH_TIME_NOW, answerLimit))) {
        [NSException raise:@"InputFailed" format:@"The simulator does not answer"];
    }
    if (failure) [NSException raise:@"InputFailed" format:@"The simulator has refused the input: %@", failure.localizedDescription];
}

- (void)touch:(CGPoint)point down:(BOOL)down {
    // The type is that of an NSEvent: left mouse button down (1) or up (2). For a dragged one (6),
    // SimulatorKit makes no message if the last one was less than a frame ago, and the move would be lost.
    [self send:_touchMessage(&point, NULL, 0x32, down ? 1 : 2, CGSizeMake(1, 1), 0)]; // 0x32 is the touchscreen
}

- (void)key:(uint32_t)usage down:(BOOL)down {
    [self send:_keyMessage(usage, down ? 1 : 2)];
}

@end
