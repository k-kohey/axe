#import "private.h"

// The screens of a booted simulator. All methods but init are for its queue, on which the simulator
// reports changes.
@interface Screens : NSObject
- (instancetype)initWithDevice:(id<Device>)device;
@property(readonly) dispatch_queue_t queue;
@property(copy) void (^changed)(void);

// Looks for screens that have not been there before.
- (void)find;
// The picture that the largest screen shows now, or nil as long as there is none.
- (IOSurface *)surface;
@end

typedef void (^FrameAnswer)(NSData *jpeg, uint64_t number, size_t width, size_t height, NSString *error);

// Answers the requests for frames.
@interface Frames : NSObject
- (instancetype)initWithScreens:(Screens *)screens;
- (void)screenChanged;
// Calls answer with a frame that is newer than number, or without one if the screen does not change
// for a moment. So nobody has to cancel a request, and one without an answer means that something hangs.
- (void)frameAfter:(uint64_t)number answer:(FrameAnswer)answer;
@end
