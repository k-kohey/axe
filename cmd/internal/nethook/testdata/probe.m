// probe sends the requests described on stdin, all at once, and prints what the
// app side of URLSession saw. It knows nothing about nethook.
//
// stdin:  [{"session":"shared","url":"https://...","method":"GET","headers":{},"body":"...","upload":false,"stream":false,"streamAfterMs":0,"decideAfterMs":0,"cancelAfterMs":10}]
// stdout: [{"completions":1,"status":200,"url":"...","headers":{},"body":"...","error":"NSURLErrorDomain -1001","message":"..."}]

#import <Foundation/Foundation.h>

// Collects the outcome of one request. Every access is on the results queue.
@interface Outcome : NSObject
@property (nonatomic) NSInteger completions;
@property (nonatomic) NSDictionary *fields;
@end
@implementation Outcome
@end

static dispatch_queue_t gResults;
static dispatch_group_t gPending;

static void Record(Outcome *outcome, NSData *data, NSURLResponse *response, NSError *error) {
    dispatch_async(gResults, ^{
        if (++outcome.completions > 1) return;
        NSMutableDictionary *fields = [NSMutableDictionary dictionary];
        if ([response isKindOfClass:NSHTTPURLResponse.class]) {
            NSHTTPURLResponse *http = (NSHTTPURLResponse *)response;
            fields[@"status"] = @(http.statusCode);
            fields[@"headers"] = http.allHeaderFields;
            fields[@"url"] = http.URL.absoluteString;
        }
        fields[@"body"] = [[NSString alloc] initWithData:data ?: [NSData data] encoding:NSUTF8StringEncoding] ?: @"<not UTF-8>";
        if (error) {
            fields[@"error"] = [NSString stringWithFormat:@"%@ %ld", error.domain, (long)error.code];
            fields[@"message"] = error.localizedDescription;
        }
        outcome.fields = fields;
        dispatch_group_leave(gPending);
    });
}

// Receives through delegate callbacks, which run one at a time on the session's serial queue.
@interface Receiver : NSObject <NSURLSessionDataDelegate>
@property (nonatomic) NSMapTable<NSURLSessionTask *, Outcome *> *outcomes; // complete before the first task resumes
@property (nonatomic) NSMapTable<NSURLSessionTask *, NSMutableData *> *data;
@property (nonatomic) NSMapTable<NSURLSessionTask *, NSData *> *streams; // bodies of streamed uploads
@property (nonatomic) NSMapTable<NSURLSessionTask *, NSNumber *> *streamAfterMs; // time until the app has the body
@property (nonatomic) NSMapTable<NSURLSessionTask *, NSNumber *> *decideAfterMs; // time to think about a redirect
@property (nonatomic) BOOL refusesRedirects;
@end
@implementation Receiver
- (instancetype)init {
    self = [super init];
    _outcomes = [NSMapTable strongToStrongObjectsMapTable];
    _data = [NSMapTable strongToStrongObjectsMapTable];
    _streams = [NSMapTable strongToStrongObjectsMapTable];
    _streamAfterMs = [NSMapTable strongToStrongObjectsMapTable];
    _decideAfterMs = [NSMapTable strongToStrongObjectsMapTable];
    return self;
}
- (void)URLSession:(NSURLSession *)session task:(NSURLSessionTask *)task willPerformHTTPRedirection:(NSHTTPURLResponse *)response
        newRequest:(NSURLRequest *)request completionHandler:(void (^)(NSURLRequest *))completion {
    NSURLRequest *decision = self.refusesRedirects ? nil : request;
    NSNumber *delay = [self.decideAfterMs objectForKey:task];
    if (!delay) return completion(decision);
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, delay.longLongValue * NSEC_PER_MSEC),
                   dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), ^{ completion(decision); });
}
- (void)URLSession:(NSURLSession *)session task:(NSURLSessionTask *)task needNewBodyStream:(void (^)(NSInputStream *))completion {
    NSData *body = [self.streams objectForKey:task];
    NSInputStream *input;
    NSOutputStream *output;
    [NSStream getBoundStreamsWithBufferSize:body.length inputStream:&input outputStream:&output];
    completion(input);
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, [self.streamAfterMs objectForKey:task].longLongValue * NSEC_PER_MSEC),
                   dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), ^{
        [output open];
        [output write:body.bytes maxLength:body.length];
        [output close];
    });
}
- (void)URLSession:(NSURLSession *)session dataTask:(NSURLSessionDataTask *)task didReceiveData:(NSData *)chunk {
    NSMutableData *data = [self.data objectForKey:task];
    if (!data) [self.data setObject:data = [NSMutableData data] forKey:task];
    [data appendData:chunk];
}
- (void)URLSession:(NSURLSession *)session task:(NSURLSessionTask *)task didCompleteWithError:(NSError *)error {
    Record([self.outcomes objectForKey:task], [self.data objectForKey:task], task.response, error);
}
@end

int main(void) {
    @autoreleasepool {
        gResults = dispatch_queue_create("probe.results", DISPATCH_QUEUE_SERIAL);
        gPending = dispatch_group_create();

        Receiver *follower = [Receiver new];
        Receiver *refuser = [Receiver new];
        refuser.refusesRedirects = YES;
        NSDictionary<NSString *, Receiver *> *receivers = @{@"delegate": follower, @"refusesRedirects": refuser};
        NSURLSession *plain = [NSURLSession sessionWithConfiguration:NSURLSessionConfiguration.defaultSessionConfiguration];
        NSURLSessionConfiguration *appProtocols = NSURLSessionConfiguration.defaultSessionConfiguration;
        appProtocols.protocolClasses = @[];
        NSDictionary<NSString *, NSURLSession *> *sessions = @{
            @"shared": NSURLSession.sharedSession,
            @"default": plain,
            @"taskRefusesRedirects": plain, // through a delegate of the task
            @"ephemeral": [NSURLSession sessionWithConfiguration:NSURLSessionConfiguration.ephemeralSessionConfiguration],
            @"delegate": [NSURLSession sessionWithConfiguration:NSURLSessionConfiguration.defaultSessionConfiguration
                                                       delegate:follower
                                                  delegateQueue:nil],
            @"refusesRedirects": [NSURLSession sessionWithConfiguration:plain.configuration
                                                               delegate:refuser
                                                          delegateQueue:nil],
            @"appProtocols": [NSURLSession sessionWithConfiguration:appProtocols],
        };

        NSArray<NSDictionary *> *specs = [NSJSONSerialization JSONObjectWithData:[NSFileHandle.fileHandleWithStandardInput readDataToEndOfFile]
                                                                         options:0
                                                                           error:nil];
        NSMutableArray<Outcome *> *outcomes = [NSMutableArray array];
        NSMutableArray<NSURLSessionTask *> *tasks = [NSMutableArray array];
        for (NSDictionary *spec in specs) {
            NSMutableURLRequest *request = [NSMutableURLRequest requestWithURL:[NSURL URLWithString:spec[@"url"]]];
            request.HTTPMethod = spec[@"method"] ?: @"GET";
            request.allHTTPHeaderFields = spec[@"headers"];
            NSData *body = [spec[@"body"] dataUsingEncoding:NSUTF8StringEncoding];
            BOOL upload = [spec[@"upload"] boolValue];
            BOOL stream = [spec[@"stream"] boolValue]; // needs a session with a delegate
            if (!upload && !stream) request.HTTPBody = body;

            Outcome *outcome = [Outcome new];
            [outcomes addObject:outcome];
            dispatch_group_enter(gPending);
            NSString *name = spec[@"session"] ?: @"shared";
            NSURLSession *session = sessions[name];
            NSURLSessionTask *task;
            if ([request.URL.scheme isEqual:@"ws"]) { // the outcome is the first message
                NSURLSessionWebSocketTask *socket = [session webSocketTaskWithURL:request.URL];
                [socket receiveMessageWithCompletionHandler:^(NSURLSessionWebSocketMessage *message, NSError *error) {
                    Record(outcome, [message.string dataUsingEncoding:NSUTF8StringEncoding], nil, error);
                }];
                task = socket;
            } else if (receivers[name]) {
                if (stream) task = [session uploadTaskWithStreamedRequest:request];
                else if (upload) task = [session uploadTaskWithRequest:request fromData:body];
                else task = [session dataTaskWithRequest:request];
                [receivers[name].outcomes setObject:outcome forKey:task];
                [receivers[name].streams setObject:body forKey:task];
                [receivers[name].streamAfterMs setObject:spec[@"streamAfterMs"] forKey:task];
                [receivers[name].decideAfterMs setObject:spec[@"decideAfterMs"] forKey:task];
            } else {
                void (^done)(NSData *, NSURLResponse *, NSError *) = ^(NSData *data, NSURLResponse *response, NSError *error) {
                    Record(outcome, data, response, error);
                };
                task = upload ? [session uploadTaskWithRequest:request fromData:body completionHandler:done]
                              : [session dataTaskWithRequest:request completionHandler:done];
                if ([name isEqual:@"taskRefusesRedirects"]) task.delegate = refuser;
            }
            [tasks addObject:task];
        }

        [tasks enumerateObjectsUsingBlock:^(NSURLSessionTask *task, NSUInteger i, BOOL *stop) {
            [task resume];
            NSNumber *cancelAfter = specs[i][@"cancelAfterMs"];
            if (!cancelAfter) return;
            dispatch_after(dispatch_time(DISPATCH_TIME_NOW, cancelAfter.longLongValue * NSEC_PER_MSEC),
                           dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), ^{ [task cancel]; });
        }];

        // A request that never completes is reported with 0 completions.
        dispatch_group_wait(gPending, dispatch_time(DISPATCH_TIME_NOW, 60 * NSEC_PER_SEC));
        [NSThread sleepForTimeInterval:0.3]; // let a second completion show up, if there is one

        NSMutableArray *report = [NSMutableArray array];
        dispatch_sync(gResults, ^{
            for (Outcome *outcome in outcomes) {
                NSMutableDictionary *fields = [outcome.fields mutableCopy] ?: [NSMutableDictionary dictionary];
                fields[@"completions"] = @(outcome.completions);
                [report addObject:fields];
            }
        });
        [NSFileHandle.fileHandleWithStandardOutput writeData:[NSJSONSerialization dataWithJSONObject:report options:0 error:nil]];
    }
    return 0;
}
