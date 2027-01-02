#import "picture.h"

#import <CoreImage/CoreImage.h>
#import <ImageIO/ImageIO.h>
#import <VideoToolbox/VideoToolbox.h>

NSData *pngOfSurface(IOSurface *surface) {
    if (!surface) return nil;
    static CIContext *context;
    static dispatch_once_t once;
    dispatch_once(&once, ^{
      context = [CIContext contextWithOptions:@{kCIContextCacheIntermediates : @NO}];
    });
    // Core Image converts the colors of the screen to sRGB.
    CIImage *image = [CIImage imageWithIOSurface:(__bridge IOSurfaceRef)surface];
    CGImageRef picture = [context createCGImage:image fromRect:image.extent];
    if (!picture) return nil;
    NSMutableData *data = [NSMutableData data];
    CGImageDestinationRef png = CGImageDestinationCreateWithData((__bridge CFMutableDataRef)data, CFSTR("public.png"), 1, NULL);
    BOOL done = NO;
    if (png) {
        CGImageDestinationAddImage(png, picture, NULL);
        done = CGImageDestinationFinalize(png);
        CFRelease(png);
    }
    CGImageRelease(picture);
    return done ? data : nil;
}

@implementation JPEGEncoder {
    VTPixelTransferSessionRef _transfer;
    VTCompressionSessionRef _compression;
    CVPixelBufferPoolRef _buffers;
    int64_t _count;
}

- (void)dealloc {
    [self reset];
}

- (void)reset {
    if (_compression) {
        VTCompressionSessionInvalidate(_compression);
        CFRelease(_compression);
        _compression = NULL;
    }
    if (_transfer) {
        VTPixelTransferSessionInvalidate(_transfer);
        CFRelease(_transfer);
        _transfer = NULL;
    }
    CVPixelBufferPoolRelease(_buffers);
    _buffers = NULL;
}

- (BOOL)prepareForWidth:(size_t)width height:(size_t)height {
    if (_compression && width == _width && height == _height) return YES;
    [self reset];
    _width = width;
    _height = height;
    NSDictionary *attributes = @{
        (id)kCVPixelBufferPixelFormatTypeKey : @(kCVPixelFormatType_420YpCbCr8BiPlanarFullRange),
        (id)kCVPixelBufferWidthKey : @(width),
        (id)kCVPixelBufferHeightKey : @(height),
        (id)kCVPixelBufferIOSurfacePropertiesKey : @{},
    };
    if (CVPixelBufferPoolCreate(NULL, NULL, (__bridge CFDictionaryRef)attributes, &_buffers) ||
        VTPixelTransferSessionCreate(NULL, &_transfer) ||
        VTCompressionSessionCreate(NULL, (int)width, (int)height, kCMVideoCodecType_JPEG, NULL, NULL, NULL, NULL, NULL, &_compression)) {
        [self reset];
        return NO;
    }
    // A JPEG does not say which colors it has, and then everyone expects these.
    VTSessionSetProperty(_transfer, kVTPixelTransferPropertyKey_DestinationColorPrimaries, kCVImageBufferColorPrimaries_ITU_R_709_2);
    VTSessionSetProperty(_transfer, kVTPixelTransferPropertyKey_DestinationTransferFunction, kCVImageBufferTransferFunction_sRGB);
    VTSessionSetProperty(_transfer, kVTPixelTransferPropertyKey_DestinationYCbCrMatrix, kCVImageBufferYCbCrMatrix_ITU_R_601_4);
    VTSessionSetProperty(_transfer, kVTPixelTransferPropertyKey_DownsamplingMode, kVTDownsamplingMode_Average);
    VTSessionSetProperty(_compression, kVTCompressionPropertyKey_Quality, (__bridge CFNumberRef)@0.85);
    return YES;
}

- (NSData *)encode:(IOSurface *)surface scale:(double)scale {
    // Two rows and two columns share their color, so the size has to be even.
    size_t width = (size_t)(surface.width * scale) & ~1ul, height = (size_t)(surface.height * scale) & ~1ul;
    if (!width || !height || ![self prepareForWidth:width height:height]) return nil;

    CVPixelBufferRef screen = NULL, scaled = NULL;
    __block NSData *jpeg = nil;
    if (!CVPixelBufferCreateWithIOSurface(NULL, (__bridge IOSurfaceRef)surface, NULL, &screen) &&
        !CVPixelBufferPoolCreatePixelBuffer(NULL, _buffers, &scaled) &&
        !VTPixelTransferSessionTransferImage(_transfer, screen, scaled)) {
        OSStatus status = VTCompressionSessionEncodeFrameWithOutputHandler(
            _compression, scaled, CMTimeMake(_count++, 60), kCMTimeInvalid, NULL, NULL,
            ^(OSStatus status, VTEncodeInfoFlags flags, CMSampleBufferRef sample) {
              CMBlockBufferRef block = !status && sample ? CMSampleBufferGetDataBuffer(sample) : NULL;
              if (!block) return;
              NSMutableData *data = [NSMutableData dataWithLength:CMBlockBufferGetDataLength(block)];
              if (!CMBlockBufferCopyDataBytes(block, 0, data.length, data.mutableBytes)) jpeg = data;
            });
        // Returns after the handler, also for a frame that was dropped.
        if (!status) VTCompressionSessionCompleteFrames(_compression, kCMTimeInvalid);
    }
    CVPixelBufferRelease(screen);
    CVPixelBufferRelease(scaled);
    if (!jpeg) [self reset]; // the next frame gets a new try
    return jpeg;
}

@end
