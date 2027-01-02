#import <CoreGraphics/CoreGraphics.h>
#import <Foundation/Foundation.h>
#import <IOSurface/IOSurfaceObjC.h>

// The screen in its full resolution, or nil. The same screen always gives the same bytes.
NSData *pngOfSurface(IOSurface *surface);

// Turns the pictures of one screen into JPEGs. VideoToolbox needs a tenth of the CPU time of ImageIO.
@interface JPEGEncoder : NSObject
// scale is the size of the JPEG as a fraction of the surface. Returns nil if it fails.
- (NSData *)encode:(IOSurface *)surface scale:(double)scale;
@property(readonly) size_t width, height; // of the last JPEG
@end
