// An app for the tests. It prints how it learns about changes of its defaults,
// and ends when its standard input does.
#import <Foundation/Foundation.h>

@interface Observer : NSObject
@end

@implementation Observer
- (void)observeValueForKeyPath:(NSString *)key ofObject:(id)defaults change:(NSDictionary *)change context:(void *)context {
    printf("%s is %s, %s thread\n", key.UTF8String, [[defaults objectForKey:key] description].UTF8String ?: "gone",
           NSThread.isMainThread ? "main" : "another");
    fflush(stdout);
}
@end

int main(void) {
    @autoreleasepool {
        NSUserDefaults *defaults = NSUserDefaults.standardUserDefaults;
        [defaults registerDefaults:@{@"registered": @"by the app", @"registeredFloat": @0.1f}];
        Observer *observer = [Observer new];
        [defaults addObserver:observer forKeyPath:@"title" options:0 context:NULL];

        [NSThread detachNewThreadWithBlock:^{
            while (getchar() != EOF) {}
            exit(0);
        }];
        if (getenv("PROBE_HANGS")) {
            while (YES) sleep(1);
        }
        CFRunLoopRun();
    }
}
