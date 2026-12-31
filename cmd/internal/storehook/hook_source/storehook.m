// storehook reads and writes the UserDefaults and the keychain items of the app
// that it is injected into with DYLD_INSERT_LIBRARIES.
//
// It listens on the Unix socket named by STOREHOOK_SOCKET. Each connection
// carries one request and one response. Both are property lists, because these
// have exactly the types that UserDefaults stores. app.go is the other end.
//
// STOREHOOK_VALUES may name a file with a list of requests from values.go. The hook
// performs them before the code of the app runs, so the app starts with the values.
//
// The process has to be the app itself: only there does a write notify the
// observers of UserDefaults, and only there does iOS give access to the app's
// keychain items.

#import <Foundation/Foundation.h>
#import <Security/Security.h>
#import <sys/socket.h>
#import <sys/stat.h>
#import <sys/un.h>

#pragma mark - Responses

typedef NSDictionary<NSString *, id> SHResponse;

static SHResponse *SHValue(id value) { return @{@"value": value}; }

static SHResponse *SHError(NSString *message) { return @{@"error": message}; }

static SHResponse *SHNotFound(void) { return @{@"notFound": @YES}; }

#pragma mark - UserDefaults

// Main thread only, because the observers of a value run on the thread that changes it.
static SHResponse *SHDefaults(NSString *operation, NSDictionary *request) {
    NSString *suite = request[@"suite"];
    NSUserDefaults *defaults =
        suite ? [[NSUserDefaults alloc] initWithSuiteName:suite] : NSUserDefaults.standardUserDefaults;
    if (!defaults) {
        return SHError([NSString stringWithFormat:@"iOS does not open %@ as a suite. The app's own defaults have no suite name.", suite]);
    }

    // dictionaryRepresentation would add the defaults of the system and those that the app only registers.
    NSDictionary *stored = [defaults persistentDomainForName:suite ?: NSBundle.mainBundle.bundleIdentifier] ?: @{};
    NSString *key = request[@"key"];
    if ([operation isEqual:@"defaults.list"]) return SHValue(stored);
    if ([operation isEqual:@"defaults.get"]) {
        id value = [defaults objectForKey:key]; // what the app gets, so also a registered value
        return value ? SHValue(value) : SHNotFound();
    }
    if ([operation isEqual:@"defaults.delete"]) {
        if (!stored[key]) return SHNotFound();
        [defaults removeObjectForKey:key];
    } else {
        [defaults setObject:request[@"value"] forKey:key];
    }
    // The caller may end the app next, which would lose a change that is only in memory.
    [defaults synchronize];
    return @{};
}

#pragma mark - Keychain

static SHResponse *SHKeychainError(OSStatus status) {
    if (status == errSecItemNotFound) return SHNotFound();
    NSString *message = CFBridgingRelease(SecCopyErrorMessageString(status, NULL));
    if (status == errSecMissingEntitlement) {
        message = @"The app has no entitlement for this. Either it was built without code signing, or its "
                   "entitlements do not contain the access group.";
    }
    return SHError([NSString stringWithFormat:@"%@ (keychain error %d)", message, (int)status]);
}

// Text attributes come back as data if the app stored them as data.
static NSString *SHText(id attribute) {
    if (![attribute isKindOfClass:NSData.class]) return attribute ?: @"";
    return [[NSString alloc] initWithData:attribute encoding:NSUTF8StringEncoding]
               ?: [attribute base64EncodedStringWithOptions:0];
}

static NSDictionary *SHPasswords(void) {
    return @{
        (__bridge id)kSecClass: (__bridge id)kSecClassGenericPassword,
        // Always the case on iOS. It keeps the tests on macOS away from the login keychain.
        (__bridge id)kSecUseDataProtectionKeychain: @YES,
    };
}

// Returns a query for the generic password that the request names.
static NSMutableDictionary *SHPassword(NSDictionary *request) {
    NSMutableDictionary *query = [SHPasswords() mutableCopy];
    query[(__bridge id)kSecAttrService] = request[@"service"];
    query[(__bridge id)kSecAttrAccount] = request[@"account"];
    query[(__bridge id)kSecAttrAccessGroup] = request[@"accessGroup"]; // nil adds nothing
    return query;
}

// Finds the attributes of all items that match the query, also of those that iCloud synchronizes.
static OSStatus SHFind(NSDictionary *query, NSArray<NSDictionary *> **items) {
    NSMutableDictionary *search = [query mutableCopy];
    search[(__bridge id)kSecAttrSynchronizable] = (__bridge id)kSecAttrSynchronizableAny;
    search[(__bridge id)kSecMatchLimit] = (__bridge id)kSecMatchLimitAll;
    search[(__bridge id)kSecReturnAttributes] = @YES;
    CFTypeRef found = NULL;
    OSStatus status = SecItemCopyMatching((__bridge CFDictionaryRef)search, &found);
    *items = CFBridgingRelease(found);
    return status;
}

static SHResponse *SHKeychainList(void) {
    NSArray<NSDictionary *> *items;
    OSStatus status = SHFind(SHPasswords(), &items);
    if (status != errSecSuccess && status != errSecItemNotFound) return SHKeychainError(status);

    NSMutableArray *list = [NSMutableArray array];
    for (NSDictionary *item in items) {
        [list addObject:@{
            @"service": SHText(item[(__bridge id)kSecAttrService]),
            @"account": SHText(item[(__bridge id)kSecAttrAccount]),
            @"accessGroup": SHText(item[(__bridge id)kSecAttrAccessGroup]),
        }];
    }
    return SHValue(list);
}

static SHResponse *SHKeychain(NSString *operation, NSDictionary *request) {
    if ([operation isEqual:@"keychain.list"]) return SHKeychainList();

    NSMutableDictionary *query = SHPassword(request);
    NSArray<NSDictionary *> *items;
    OSStatus status = SHFind(query, &items);

    BOOL set = [operation isEqual:@"keychain.set"];
    NSDictionary *content = set ? @{(__bridge id)kSecValueData: request[@"value"]} : nil;
    if (set && status == errSecItemNotFound) {
        [query addEntriesFromDictionary:content];
        // Some libraries, such as SwiftKeychainWrapper, set this attribute and look for it.
        // Those that do not are not affected by it.
        query[(__bridge id)kSecAttrGeneric] = [request[@"account"] dataUsingEncoding:NSUTF8StringEncoding];
        status = SecItemAdd((__bridge CFDictionaryRef)query, NULL);
        return status == errSecSuccess ? @{} : SHKeychainError(status);
    }
    if (status != errSecSuccess) return SHKeychainError(status);
    if (items.count > 1) {
        // SecItemUpdate and SecItemDelete would change all of them.
        NSArray *groups = [items valueForKey:(__bridge id)kSecAttrAccessGroup];
        return SHError([NSString stringWithFormat:@"Several access groups have this item. Choose one of them: %@",
                                                  [groups componentsJoinedByString:@", "]]);
    }

    for (id attribute in @[(__bridge id)kSecAttrAccessGroup, (__bridge id)kSecAttrSynchronizable]) {
        query[attribute] = items.firstObject[attribute];
    }
    if (set) {
        // Unlike a new item, an updated one keeps the attributes that the app gave it.
        status = SecItemUpdate((__bridge CFDictionaryRef)query, (__bridge CFDictionaryRef)content);
        return status == errSecSuccess ? @{} : SHKeychainError(status);
    }
    if ([operation isEqual:@"keychain.delete"]) {
        status = SecItemDelete((__bridge CFDictionaryRef)query);
        return status == errSecSuccess ? @{} : SHKeychainError(status);
    }
    query[(__bridge id)kSecReturnData] = @YES; // keychain.get
    CFTypeRef found = NULL;
    status = SecItemCopyMatching((__bridge CFDictionaryRef)query, &found);
    NSData *data = CFBridgingRelease(found);
    return status == errSecSuccess ? SHValue(data ?: NSData.data) : SHKeychainError(status);
}

#pragma mark - Values at launch

// What went wrong. Written before the server starts, and only read afterwards.
static NSString *SHValuesError;

static void SHStoreValues(const char *path) {
    NSData *data = [NSData dataWithContentsOfFile:@(path)];
    NSArray *requests =
        data ? [NSPropertyListSerialization propertyListWithData:data options:0 format:nil error:nil] : nil;
    if (![requests isKindOfClass:NSArray.class]) {
        SHValuesError = @"The app cannot read the file with the values.";
        return;
    }
    NSMutableArray *errors = [NSMutableArray array];
    for (NSDictionary *request in requests) {
        NSString *operation = request[@"operation"];
        // No thread is needed: this one is the main thread, and nobody waits for it yet.
        NSString *error = [operation hasPrefix:@"keychain."] ? SHKeychain(operation, request)[@"error"]
                                                             : SHDefaults(operation, request)[@"error"];
        if (error) [errors addObject:[NSString stringWithFormat:@"%@: %@", request[@"name"], error]];
    }
    if (errors.count) SHValuesError = [errors componentsJoinedByString:@"\n"];
}

#pragma mark - Server

static SHResponse *SHPerform(NSDictionary *request) {
    NSString *operation = request[@"operation"];
    if ([operation isEqual:@"values.check"]) return SHValuesError ? SHError(SHValuesError) : @{};
    if ([operation hasPrefix:@"keychain."]) return SHKeychain(operation, request);
    __block SHResponse *response;
    dispatch_sync(dispatch_get_main_queue(), ^{ response = SHDefaults(operation, request); });
    return response;
}

static void SHAnswer(int client) {
    NSFileHandle *connection = [[NSFileHandle alloc] initWithFileDescriptor:client closeOnDealloc:YES];
    // A client that says nothing must not keep the others waiting. One that has gone must not
    // end the app with SIGPIPE.
    struct timeval patience = {.tv_sec = 5};
    setsockopt(client, SOL_SOCKET, SO_RCVTIMEO, &patience, sizeof patience);
    setsockopt(client, SOL_SOCKET, SO_SNDTIMEO, &patience, sizeof patience);
    setsockopt(client, SOL_SOCKET, SO_NOSIGPIPE, &(int){1}, sizeof(int));

    NSData *data = [connection readDataToEndOfFileAndReturnError:nil];
    NSDictionary *request =
        data.length ? [NSPropertyListSerialization propertyListWithData:data options:0 format:nil error:nil] : nil;
    if (![request isKindOfClass:NSDictionary.class]) return; // only somebody checked whether the app is up

    NSError *error;
    NSData *response = [NSPropertyListSerialization dataWithPropertyList:SHPerform(request)
                                                                  format:NSPropertyListBinaryFormat_v1_0
                                                                 options:0
                                                                   error:&error];
    if (!response) NSLog(@"[storehook] cannot encode a response: %@", error);
    [connection writeData:response ?: NSData.data error:nil];
}

static int SHListen(const char *path) {
    struct sockaddr_un address = {.sun_family = AF_UNIX};
    if (strlcpy(address.sun_path, path, sizeof address.sun_path) >= sizeof address.sun_path) {
        errno = ENAMETOOLONG;
        return -1;
    }
    int listener = socket(AF_UNIX, SOCK_STREAM, 0);
    if (listener < 0) return -1;
    unlink(path); // left behind by an app that was killed
    // Nobody can connect before listen, so no other user gets in before chmod either.
    if (bind(listener, (struct sockaddr *)&address, sizeof address) < 0 || chmod(path, S_IRUSR | S_IWUSR) < 0 ||
        listen(listener, 16) < 0) {
        int reason = errno;
        close(listener);
        errno = reason;
        return -1;
    }
    return listener;
}

// Runs before main, so the app accepts connections for as long as it runs.
__attribute__((constructor)) static void SHLoad(void) {
    const char *values = getenv("STOREHOOK_VALUES");
    if (values) SHStoreValues(values);

    const char *path = getenv("STOREHOOK_SOCKET");
    if (!path) return;
    int listener = SHListen(path);
    if (listener < 0) {
        NSLog(@"[storehook] cannot listen on %s: %s", path, strerror(errno));
        return;
    }
    [NSThread detachNewThreadWithBlock:^{
        while (YES) {
            int client = accept(listener, NULL, NULL);
            if (client < 0) {
                if (errno != EINTR && errno != ECONNABORTED) sleep(1); // e.g. the app has too many open files
                continue;
            }
            @autoreleasepool { SHAnswer(client); }
        }
    }];
}
