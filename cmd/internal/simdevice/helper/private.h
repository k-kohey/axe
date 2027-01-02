// The parts of Apple's private frameworks CoreSimulator and SimulatorKit that the helper uses. They
// have no headers, and can change with every Xcode. So they are declared as protocols here, which
// expectMethods compares with the real objects before they are used.

#import <CoreGraphics/CoreGraphics.h>
#import <Foundation/Foundation.h>
#import <IOSurface/IOSurfaceObjC.h>

// SimServiceContext, the class itself.
@protocol ServiceContextClass
- (id)sharedServiceContextForDeveloperDir:(NSString *)developerDir error:(NSError **)error;
@end

@protocol ServiceContext
- (id)deviceSetWithPath:(NSString *)path error:(NSError **)error;
- (id)defaultDeviceSetWithError:(NSError **)error;
@end

@protocol DeviceSet
- (NSArray *)availableDevices;
@end

@protocol Device
- (NSUUID *)UDID;
- (unsigned long long)state; // follows the simulator without being asked for again
- (id)deviceType;
- (id)io;
@end

enum { DeviceStateBooting = 2, DeviceStateBooted = 3 };

@protocol DeviceType
- (CGSize)mainScreenSize; // in pixels
- (float)mainScreenScale;
@end

@protocol DeviceIO
- (void)updateIOPorts;
- (NSArray *)deviceIOPorts;
@end

@protocol Port
- (id)portIdentifier;
- (id)descriptor;
@end

// The descriptor of some ports since Xcode 27. With Xcode 26, the descriptor of a display is a Screen.
@protocol ScreenList
- (void)enumerateScreensWithCompletionQueue:(dispatch_queue_t)queue completionHandler:(void (^)(NSArray *screens))handler;
@end

@protocol Screen
- (IOSurface *)framebufferSurface;
- (void)registerScreenCallbacksWithUUID:(NSUUID *)uuid
                          callbackQueue:(dispatch_queue_t)queue
                          frameCallback:(void (^)(void))frame
                surfacesChangedCallback:(void (^)(id, id))surfaces
              propertiesChangedCallback:(void (^)(id))properties;
@end

// Of the screens in a ScreenList.
@protocol IdentifiedScreen
- (id)screenProperties;
@end

@protocol ScreenProperties
- (id)uniqueId;
@end

// SimDeviceLegacyHIDClient. Despite its name, Xcode 27 still has it. What may replace it one day, the XPC
// service com.apple.coredevice.feature.remote.hid.digitizer, only takes touches on simulators with iOS 27.
@protocol InputClient
- (id)initWithDevice:(id)device error:(NSError **)error;
- (void)sendWithMessage:(void *)message
           freeWhenDone:(BOOL)freeWhenDone
        completionQueue:(dispatch_queue_t)queue
             completion:(void (^)(NSError *error))completion;
@end

// The message that IndigoHIDMessageForMouseNSEvent makes, as far as the helper changes it. The first part is the
// touchscreen, the second one the finger.
#pragma pack(push, 4)
typedef struct {
    uint32_t type; // of an IOHIDEvent
    uint64_t time;
    uint32_t unknown[3];
    uint32_t mask; // what the event is about
    uint8_t others[132];
} TouchMessagePart;

typedef struct {
    uint8_t machHeader[24];
    uint32_t partSize;
    uint8_t partCount; // of the parts that follow
    uint8_t padding[3];
} TouchMessage;
#pragma pack(pop)
_Static_assert(sizeof(TouchMessagePart) == 160 && sizeof(TouchMessage) == 32, "the layout is that of SimulatorKit");

// Throws an exception that names what is missing.
void expectMethods(id object, Protocol *protocol);
void expectSymbol(const void *symbol, const char *name);
