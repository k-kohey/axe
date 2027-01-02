#import "private.h"

// Loads the frameworks of an Xcode and looks for the simulator in the device set, or in the one of Xcode
// if set is empty. Throws an exception if there is none.
id<Device> findDevice(NSString *developerDir, NSString *set, NSString *udid);
