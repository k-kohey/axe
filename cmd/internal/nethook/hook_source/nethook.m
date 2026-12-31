// nethook applies network rules to the URLSession traffic of the process it is
// injected into with DYLD_INSERT_LIBRARIES.
//
// The rules come from the plan file named by NETHOOK_PLAN. They are read once,
// before main, and are immutable afterwards. Everything else belongs to the one
// NHProtocol instance that URLSession creates per request. Requests in flight
// therefore share no mutable state, and the code needs no lock.

#import <Foundation/Foundation.h>
#import <Security/Security.h>
#import <objc/runtime.h>

// An app that was meant to run against rules must not reach the real network by
// accident, so a plan that cannot be used ends the process.
static void __attribute__((noreturn)) NHAbort(NSString *reason) {
    NSLog(@"[nethook] %@", reason);
    abort();
}

#pragma mark - Rules

typedef NS_ENUM(NSInteger, NHKind) { NHKindPassthrough, NHKindStub, NHKindFail, NHKindProxy };

@interface NHRule : NSObject
@property (nonatomic, readonly) NSRegularExpression *url;
@property (nonatomic, readonly) BOOL matchQuery;
@property (nonatomic, readonly) NSString *method; // nil matches every method
@property (nonatomic, readonly) NHKind kind;
@property (nonatomic, readonly) NSString *summary; // for the log

// NHKindStub
@property (nonatomic, readonly) NSInteger status;
@property (nonatomic, readonly) NSDictionary<NSString *, NSString *> *headers;
@property (nonatomic, readonly) NSData *body;
@property (nonatomic, readonly) NSTimeInterval delay;
// NHKindFail
@property (nonatomic, readonly) NSInteger errorCode;
// NHKindProxy
@property (nonatomic, readonly) NSDictionary *proxySettings;
@property (nonatomic, readonly) NSArray *anchors; // SecCertificateRef
@end

@implementation NHRule

- (instancetype)initWithPlan:(NSDictionary *)plan {
    self = [super init];
    _url = [NSRegularExpression regularExpressionWithPattern:plan[@"url"] options:0 error:nil];
    if (!_url) NHAbort([NSString stringWithFormat:@"plan has an invalid URL pattern: %@", plan[@"url"]]);
    _matchQuery = [plan[@"matchQuery"] boolValue];
    _method = plan[@"method"];

    NSString *kind = plan[@"kind"];
    NSDictionary *action = plan[@"action"];
    if ([kind isEqual:@"stub"]) {
        _kind = NHKindStub;
        _status = [action[@"status"] integerValue];
        _headers = action[@"headers"];
        _body = [[NSData alloc] initWithBase64EncodedString:action[@"body"] options:0];
        _delay = [action[@"delayMs"] doubleValue] / 1000;
        _summary = [NSString stringWithFormat:@"stub %ld", (long)_status];
    } else if ([kind isEqual:@"fail"]) {
        _kind = NHKindFail;
        _errorCode = [action[@"code"] integerValue];
        _summary = [NSString stringWithFormat:@"fail %ld", (long)_errorCode];
    } else if ([kind isEqual:@"proxy"]) {
        _kind = NHKindProxy;
        NSString *host = action[@"host"];
        NSNumber *port = action[@"port"];
        // The HTTPS constants are macOS only, but iOS honours the same keys.
        _proxySettings = @{
            @"HTTPEnable": @1, @"HTTPProxy": host, @"HTTPPort": port,
            @"HTTPSEnable": @1, @"HTTPSProxy": host, @"HTTPSPort": port,
        };
        NSMutableArray *anchors = [NSMutableArray array];
        for (NSString *encoded in action[@"anchors"]) {
            NSData *der = [[NSData alloc] initWithBase64EncodedString:encoded options:0];
            id certificate = CFBridgingRelease(SecCertificateCreateWithData(NULL, (__bridge CFDataRef)der));
            if (!certificate) NHAbort(@"plan has an invalid certificate");
            [anchors addObject:certificate];
        }
        _anchors = [anchors copy];
        _summary = [NSString stringWithFormat:@"proxy %@:%@", host, port];
    } else if ([kind isEqual:@"passthrough"]) {
        _kind = NHKindPassthrough;
    } else {
        NHAbort([NSString stringWithFormat:@"plan has an unknown action: %@", kind]);
    }
    return self;
}

- (BOOL)matchesMethod:(NSString *)method url:(NSString *)url urlWithoutQuery:(NSString *)urlWithoutQuery {
    if (_method && [_method caseInsensitiveCompare:method] != NSOrderedSame) return NO;
    NSString *subject = _matchQuery ? url : urlWithoutQuery;
    return [_url firstMatchInString:subject options:0 range:NSMakeRange(0, subject.length)] != nil;
}

@end

// Written once by NHLoad before main, read-only afterwards.
static NSArray<NHRule *> *gRules;

// Returns the first rule that matches, or nil for a request that nethook leaves alone.
static NHRule *NHMatch(NSURLRequest *request) {
    NSString *scheme = request.URL.scheme.lowercaseString;
    if (![scheme isEqual:@"http"] && ![scheme isEqual:@"https"]) return nil;
    // URLSession offers a WebSocket handshake as a GET for http://. No action can complete one.
    if ([[request valueForHTTPHeaderField:@"Upgrade"].lowercaseString isEqual:@"websocket"]) return nil;

    NSString *url = [request.URL.absoluteString componentsSeparatedByString:@"#"].firstObject;
    NSString *urlWithoutQuery = [url componentsSeparatedByString:@"?"].firstObject;
    for (NHRule *rule in gRules) {
        if ([rule matchesMethod:request.HTTPMethod url:url urlWithoutQuery:urlWithoutQuery]) return rule;
    }
    return nil;
}

#pragma mark - Requests

typedef NSURLSession *(*NHSessionIMP)(id, SEL, NSURLSessionConfiguration *);
typedef NSURLSession *(*NHDelegateSessionIMP)(id, SEL, NSURLSessionConfiguration *, id<NSURLSessionDelegate>, NSOperationQueue *);

// The original session factories. Written once by NHHookSessionFactories before main.
static NHSessionIMP gSession;
static NHDelegateSessionIMP gDelegateSession;

// The error URLSession itself would report, including its localized text.
static NSError *NHError(NSInteger code, NSURL *url) {
    // The key is CFNetwork's own and undocumented. If it disappears, the fallback text is used.
    NSString *text = [[NSBundle bundleWithIdentifier:@"com.apple.CFNetwork"]
        localizedStringForKey:[NSString stringWithFormat:@"Err%ld", (long)code] value:@"The request failed." table:nil];
    return [NSError errorWithDomain:NSURLErrorDomain code:code userInfo:@{
        NSLocalizedDescriptionKey: text ?: @"The request failed.",
        NSURLErrorFailingURLErrorKey: url,
    }];
}

// Answers one request. URLSession calls startLoading and stopLoading on one
// thread and expects every message to the client on that thread too.
//
// _closed is only touched on that thread. The other instance variables are set
// in startLoading before a second thread can see the instance.
@interface NHProtocol : NSURLProtocol <NSURLSessionDataDelegate>
@end

@implementation NHProtocol {
    NHRule *_rule;
    NSThread *_thread;
    NSArray<NSRunLoopMode> *_modes;
    NSURLSessionTask *_task; // the forwarded request, for NHKindProxy
    BOOL _closed; // the client has had its last message
}

+ (BOOL)canInitWithRequest:(NSURLRequest *)request {
    NHRule *rule = NHMatch(request);
    return rule && rule.kind != NHKindPassthrough;
}

+ (NSURLRequest *)canonicalRequestForRequest:(NSURLRequest *)request {
    return request;
}

- (void)startLoading {
    _rule = NHMatch(self.request);
    _thread = NSThread.currentThread;
    NSRunLoopMode mode = NSRunLoop.currentRunLoop.currentMode ?: NSDefaultRunLoopMode;
    _modes = [NSSet setWithObjects:NSDefaultRunLoopMode, mode, nil].allObjects;
    [self log];

    switch (_rule.kind) {
        case NHKindStub:
            [self performSelector:@selector(respond) withObject:nil afterDelay:_rule.delay inModes:_modes];
            break;
        case NHKindProxy:
            [self forward];
            break;
        case NHKindFail:
            [self.client URLProtocol:self didFailWithError:NHError(_rule.errorCode, self.request.URL)];
            break;
        case NHKindPassthrough:
            break; // canInitWithRequest: never lets one get here
    }
}

- (void)stopLoading {
    _closed = YES;
    [NSObject cancelPreviousPerformRequestsWithTarget:self];
    [_task cancel];
}

// Leaves out credentials, query and fragment, because they can hold secrets.
- (void)log {
    NSURLComponents *url = [NSURLComponents componentsWithURL:self.request.URL resolvingAgainstBaseURL:YES];
    url.user = nil;
    url.password = nil;
    url.query = nil;
    url.fragment = nil;
    NSLog(@"[nethook] %@ %@ -> %@", self.request.HTTPMethod, url.string, _rule.summary);
}

- (void)respond {
    NSHTTPURLResponse *response = [[NSHTTPURLResponse alloc] initWithURL:self.request.URL
                                                              statusCode:_rule.status
                                                             HTTPVersion:@"HTTP/1.1"
                                                            headerFields:_rule.headers];
    [self.client URLProtocol:self didReceiveResponse:response cacheStoragePolicy:NSURLCacheStorageNotAllowed];
    [self.client URLProtocol:self didLoadData:_rule.body];
    [self.client URLProtocolDidFinishLoading:self];
}

#pragma mark Forwarding through a proxy

// Long enough for a busy machine to follow a redirect that the app does not refuse.
static const NSTimeInterval NHRedirectDecisionTime = 1;

static BOOL NHDecidesRedirects(id delegate) {
    return [delegate respondsToSelector:@selector(URLSession:task:willPerformHTTPRedirection:newRequest:completionHandler:)];
}

// App Transport Security rejects a certificate authority that is not installed
// in the system, even when the session's delegate accepts it. The documented
// way out is the app's Info.plist, but that would loosen every request of the
// app and let a preview succeed where the real app fails. CFNetwork's private
// _atsContext covers one session. Its value is the NSAppTransportSecurity
// dictionary as a property list.
static void NHAllowPrivateAuthority(NSURLSessionConfiguration *configuration) {
    if (![configuration respondsToSelector:NSSelectorFromString(@"set_atsContext:")]) {
        NSLog(@"[nethook] caFile has no effect on this OS version unless the app's Info.plist sets NSAllowsArbitraryLoads");
        return;
    }
    NSData *context = [NSPropertyListSerialization dataWithPropertyList:@{@"NSAllowsArbitraryLoads": @YES}
                                                                 format:NSPropertyListBinaryFormat_v1_0
                                                                options:0
                                                                  error:nil];
    [configuration setValue:context forKey:@"_atsContext"];
}

// Returns nil if the stream fails.
static NSData *NHReadAll(NSInputStream *stream) {
    NSMutableData *body = [NSMutableData data];
    uint8_t buffer[64 * 1024];
    NSInteger count;
    [stream open];
    while ((count = [stream read:buffer maxLength:sizeof buffer]) > 0) [body appendBytes:buffer length:(NSUInteger)count];
    [stream close];
    return count < 0 ? nil : body;
}

// URLSession hands every body to a protocol as a stream, which can be read once.
// A login challenge or a 307 makes the forwarding session send the body again,
// so a body of known length is read first. An app can also stream such a body
// and take its time. The thread that calls startLoading serves every request in
// the process, so the wait happens on another one. It is a thread of its own,
// because the app may need the threads of a dispatch queue to produce the body.
// A body of unknown length stays a stream, see needNewBodyStream below.
- (void)forward {
    NSInputStream *stream = self.request.HTTPBodyStream;
    if (!stream || ![self.request valueForHTTPHeaderField:@"Content-Length"]) {
        [self forwardWithBody:nil];
        return;
    }
    [NSThread detachNewThreadWithBlock:^{
        NSData *body = NHReadAll(stream);
        [self deliver:^{
            if (body) [self forwardWithBody:body];
            else [self.client URLProtocol:self didFailWithError:stream.streamError ?: NHError(NSURLErrorRequestBodyStreamExhausted, self.request.URL)];
        }];
    }];
}

// Each request gets its own session. A shared one would reuse connections, but
// it would need a table from task to protocol instance that every request
// reads and writes. Isolation is worth the extra handshake here.
- (void)forwardWithBody:(NSData *)body {
    NSURLSessionConfiguration *configuration = NSURLSessionConfiguration.defaultSessionConfiguration;
    configuration.connectionProxyDictionary = _rule.proxySettings;
    configuration.URLCache = nil;
    configuration.protocolClasses = @[]; // nothing in this process may intercept the forwarded request
    if (_rule.anchors.count > 0) NHAllowPrivateAuthority(configuration);
    NSURLSession *session = gDelegateSession(NSURLSession.class, @selector(sessionWithConfiguration:delegate:delegateQueue:),
                                             configuration, self, nil);
    // The app's session enforces the app's timeout and then calls stopLoading.
    // The timeout configured on that session is not visible here, so the forwarded request must not end first.
    NSMutableURLRequest *request = [self.request mutableCopy];
    request.timeoutInterval = configuration.timeoutIntervalForResource;
    if (body) request.HTTPBody = body; // replaces the stream
    _task = [session dataTaskWithRequest:request];
    [_task resume];
    [session finishTasksAndInvalidate]; // the session retains self until then
}

// Runs block on the client's thread, unless the request has ended by then.
- (void)deliver:(void (^)(void))block {
    [self performSelector:@selector(runUnlessClosed:) onThread:_thread withObject:[block copy] waitUntilDone:NO modes:_modes];
}

- (void)runUnlessClosed:(void (^)(void))block {
    if (!_closed) block();
}

- (void)URLSession:(NSURLSession *)session dataTask:(NSURLSessionDataTask *)task didReceiveResponse:(NSURLResponse *)response
    completionHandler:(void (^)(NSURLSessionResponseDisposition))completion {
    [self deliver:^{
        [self.client URLProtocol:self didReceiveResponse:response cacheStoragePolicy:NSURLCacheStorageNotAllowed];
    }];
    completion(NSURLSessionResponseAllow);
}

- (void)URLSession:(NSURLSession *)session dataTask:(NSURLSessionDataTask *)task didReceiveData:(NSData *)data {
    [self deliver:^{ [self.client URLProtocol:self didLoadData:data]; }];
}

- (void)URLSession:(NSURLSession *)session task:(NSURLSessionTask *)task didCompleteWithError:(NSError *)error {
    [self deliver:^{
        self->_closed = YES;
        if (error) [self.client URLProtocol:self didFailWithError:error];
        else [self.client URLProtocolDidFinishLoading:self];
    }];
}

// Hands the redirect to the app's session, which follows it or asks its delegate.
//
// When the session follows it, it calls stopLoading and starts a new request, to
// which the rules apply from the top. Whatever this instance tells the client
// between that decision and stopLoading ends up in the app's result, even the
// cancellation error that Apple's sample code sends. So nothing is sent, and the
// forwarded request waits here, in its own redirect decision, to be cancelled.
//
// An app that refuses the redirect expects the redirect response itself, but no
// call reports the refusal. Where the app can refuse, the response is therefore
// delivered after NHRedirectDecisionTime. The session keeps it back while the app
// is still deciding. What remains is an app that takes just that long and then
// follows the redirect: it may get the redirect response.
- (void)URLSession:(NSURLSession *)session task:(NSURLSessionTask *)task willPerformHTTPRedirection:(NSHTTPURLResponse *)response
        newRequest:(NSURLRequest *)request completionHandler:(void (^)(NSURLRequest *))completion {
    NSMutableURLRequest *next = [request mutableCopy];
    next.timeoutInterval = self.request.timeoutInterval; // the app sees this request, not the forwarded one
    [self deliver:^{
        [self.client URLProtocol:self wasRedirectedToRequest:next redirectResponse:response];
        if (![self appCanRefuseRedirects]) return;
        [self performSelector:@selector(deliverRedirectResponse:) withObject:completion afterDelay:NHRedirectDecisionTime inModes:self->_modes];
    }];
}

- (BOOL)appCanRefuseRedirects {
    if (!self.task) return YES; // NSURLConnection, whose delegate is unknown here
    if (@available(iOS 15.0, macOS 12.0, *)) return NHDecidesRedirects(self.task.delegate);
    return NO;
}

- (void)deliverRedirectResponse:(void (^)(NSURLRequest *))completion {
    // The app's task already has the next request, so stopLoading is on its way.
    if (self.task && ![self.task.currentRequest.URL isEqual:self.request.URL]) return;
    completion(nil);
}

// Asked for when a streamed body has to be sent again. Only the app has it, and a
// protocol cannot ask the app. Without an answer the request would never end, so
// it ends with the error that URLSession has for this case.
- (void)URLSession:(NSURLSession *)session task:(NSURLSessionTask *)task needNewBodyStream:(void (^)(NSInputStream *))completion {
    [self deliver:^{
        self->_closed = YES;
        [self.client URLProtocol:self didFailWithError:NHError(NSURLErrorRequestBodyStreamExhausted, self.request.URL)];
    }];
    completion(nil);
    [task cancel];
}

- (void)URLSession:(NSURLSession *)session didReceiveChallenge:(NSURLAuthenticationChallenge *)challenge
    completionHandler:(void (^)(NSURLSessionAuthChallengeDisposition, NSURLCredential *))completion {
    SecTrustRef trust = challenge.protectionSpace.serverTrust;
    if (trust && _rule.anchors.count > 0) {
        SecTrustSetAnchorCertificates(trust, (__bridge CFArrayRef)_rule.anchors);
        SecTrustSetAnchorCertificatesOnly(trust, false); // keep the system roots
        if (SecTrustEvaluateWithError(trust, NULL)) {
            completion(NSURLSessionAuthChallengeUseCredential, [NSURLCredential credentialForTrust:trust]);
            return;
        }
    }
    completion(NSURLSessionAuthChallengePerformDefaultHandling, nil);
}

@end

// For sessions whose delegate decides about redirects. A protocol instance sees
// the task but not the session, so the class carries this fact.
@interface NHRedirectDecidingProtocol : NHProtocol
@end

@implementation NHRedirectDecidingProtocol
- (BOOL)appCanRefuseRedirects { return YES; }
@end

#pragma mark - Installation

// Returns a configuration whose sessions offer every request to nethook first.
static NSURLSessionConfiguration *NHHook(NSURLSessionConfiguration *configuration, id<NSURLSessionDelegate> delegate) {
    // A background session runs in another process, where protocol classes do not exist.
    if (configuration.identifier) return configuration;
    // First, because the configuration of an existing session may already have the other class.
    Class protocol = NHDecidesRedirects(delegate) ? NHRedirectDecidingProtocol.class : NHProtocol.class;
    NSURLSessionConfiguration *hooked = [configuration copy];
    hooked.protocolClasses = [@[protocol] arrayByAddingObjectsFromArray:configuration.protocolClasses ?: @[]];
    return hooked;
}

// Sessions look at their own protocolClasses only, so the class has to be added
// when a session is created. This also covers apps that set protocolClasses.
static void NHHookSessionFactories(void) {
    SEL plain = @selector(sessionWithConfiguration:);
    Method method = class_getClassMethod(NSURLSession.class, plain);
    gSession = (NHSessionIMP)method_getImplementation(method);
    method_setImplementation(method, imp_implementationWithBlock(^(id cls, NSURLSessionConfiguration *configuration) {
        return gSession(cls, plain, NHHook(configuration, nil));
    }));

    SEL withDelegate = @selector(sessionWithConfiguration:delegate:delegateQueue:);
    method = class_getClassMethod(NSURLSession.class, withDelegate);
    gDelegateSession = (NHDelegateSessionIMP)method_getImplementation(method);
    method_setImplementation(method, imp_implementationWithBlock(
        ^(id cls, NSURLSessionConfiguration *configuration, id<NSURLSessionDelegate> delegate, NSOperationQueue *queue) {
            return gDelegateSession(cls, withDelegate, NHHook(configuration, delegate), delegate, queue);
        }));
}

__attribute__((constructor)) static void NHLoad(void) {
    const char *path = getenv("NETHOOK_PLAN");
    if (!path) return;

    @autoreleasepool {
        NSError *error = nil;
        NSData *data = [NSData dataWithContentsOfFile:@(path) options:0 error:&error];
        NSArray *plan = data ? [NSJSONSerialization JSONObjectWithData:data options:0 error:&error] : nil;
        if (!plan) NHAbort([NSString stringWithFormat:@"cannot read plan %s: %@", path, error]);

        NSMutableArray<NHRule *> *rules = [NSMutableArray array];
        for (NSDictionary *rule in plan) [rules addObject:[[NHRule alloc] initWithPlan:rule]];
        gRules = [rules copy];

        [NSURLProtocol registerClass:NHProtocol.class]; // for sharedSession and NSURLConnection
        NHHookSessionFactories();
    }
}
