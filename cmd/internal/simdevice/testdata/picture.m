// Turns a surface with known colors into a PNG and a JPEG, for TestPictures:
//
//   picture <width> <height> <scale> <PNG file> <JPEG file>
//
// The left half of the surface is red and the right half is blue. Its rows are longer than that, as
// those of a simulator can be, and go on in green.

#import "../helper/picture.h"

int main(int argc, const char *argv[]) {
    @autoreleasepool {
        if (argc != 6) return 2;
        size_t width = (size_t)atoi(argv[1]), height = (size_t)atoi(argv[2]), stride = (width + 40) * 4;
        IOSurface *surface = [[IOSurface alloc] initWithProperties:@{
            IOSurfacePropertyKeyWidth : @(width),
            IOSurfacePropertyKeyHeight : @(height),
            IOSurfacePropertyKeyBytesPerElement : @4,
            IOSurfacePropertyKeyBytesPerRow : @(stride),
            IOSurfacePropertyKeyPixelFormat : @((uint32_t)'BGRA'),
        }];
        if (!surface || (size_t)surface.bytesPerRow != stride) return 3;
        [surface lockWithOptions:0 seed:NULL];
        for (size_t y = 0; y < height; y++) {
            uint32_t *row = (uint32_t *)((char *)surface.baseAddress + y * stride);
            for (size_t x = 0; x < stride / 4; x++) row[x] = x >= width ? 0xff00ff00 : x < width / 2 ? 0xffc82814 : 0xff1428c8;
        }
        [surface unlockWithOptions:0 seed:NULL];

        JPEGEncoder *encoder = [JPEGEncoder new];
        [encoder encode:surface scale:1]; // another size before, as if the screen had changed
        NSData *jpeg = [encoder encode:surface scale:atof(argv[3])], *png = pngOfSurface(surface);
        if (![jpeg isEqual:[encoder encode:surface scale:atof(argv[3])]] || ![png isEqual:pngOfSurface(surface)]) return 4;
        return [png writeToFile:@(argv[4]) atomically:NO] && [jpeg writeToFile:@(argv[5]) atomically:NO] ? 0 : 5;
    }
}
