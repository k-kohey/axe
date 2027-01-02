#import "private.h"

typedef NS_ENUM(NSInteger, TouchPhase) {
    TouchDown, // a finger that is down already moves there
    TouchUp,
    TouchCancelled, // the app treats the touch as if it had not been meant
};

// Takes touches and keys to a simulator. Its methods return once the simulator has taken the input, or
// throw an exception that says what went wrong. Then a new Input has to take the next one. Calls must
// not overlap.
@interface Input : NSObject
- (instancetype)initWithDevice:(id<Device>)device;
// point is a fraction of the screen.
- (void)touch:(CGPoint)point phase:(TouchPhase)phase;
// usage is the number of a key in the USB HID tables.
- (void)key:(uint32_t)usage down:(BOOL)down;
@end
