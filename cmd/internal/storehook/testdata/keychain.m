// An in-memory keychain for the tests, because macOS gives a program without a
// provisioning profile no access to the kind of keychain that iOS has. It behaves
// like the one of the iOS simulator as far as storehook.m uses it.
#import <Foundation/Foundation.h>
#import <Security/Security.h>

#define K(constant) ((__bridge id)constant)

static NSString *const defaultGroup = @"TEAM.main";
static NSMutableArray<NSMutableDictionary *> *items;

// Not a constructor: storehook may ask for items before those of this library have run.
static void load(void) {
    if (items) return;
    items = [NSMutableArray array];
    // Some apps store the account as data, and some synchronize items with iCloud.
    [items addObject:[@{
        K(kSecAttrService): @"seeded", K(kSecAttrAccount): [@"as data" dataUsingEncoding:NSUTF8StringEncoding],
        K(kSecAttrAccessGroup): defaultGroup, K(kSecAttrSynchronizable): @YES,
        K(kSecValueData): [@"from the app" dataUsingEncoding:NSUTF8StringEncoding],
    } mutableCopy]];
}

static id text(id value) {
    return [value isKindOfClass:NSData.class] ? [[NSString alloc] initWithData:value encoding:NSUTF8StringEncoding] : value;
}

// Every other function starts with this one. storehook calls them all on one thread.
static OSStatus find(NSDictionary *query, NSArray **found) {
    load();
    // Without this key, macOS would use the login keychain of the user.
    if (![query[K(kSecUseDataProtectionKeychain)] isEqual:@YES]) abort();
    if (![query[K(kSecClass)] isEqual:K(kSecClassGenericPassword)]) abort();
    NSString *group = query[K(kSecAttrAccessGroup)];
    if (group && ![@[defaultGroup, @"TEAM.shared"] containsObject:group]) return errSecMissingEntitlement;

    *found = [items filteredArrayUsingPredicate:[NSPredicate predicateWithBlock:^BOOL(NSDictionary *item, id _) {
        for (id key in @[K(kSecAttrService), K(kSecAttrAccount), K(kSecAttrAccessGroup)]) {
            if (query[key] && ![text(query[key]) isEqual:text(item[key])]) return NO;
        }
        id synchronizable = query[K(kSecAttrSynchronizable)] ?: @NO;
        return [synchronizable isEqual:K(kSecAttrSynchronizableAny)] || [synchronizable isEqual:item[K(kSecAttrSynchronizable)]];
    }]];
    return (*found).count ? errSecSuccess : errSecItemNotFound;
}

static OSStatus copyMatching(CFDictionaryRef query, CFTypeRef *result) {
    NSDictionary *q = (__bridge NSDictionary *)query;
    NSArray *found;
    OSStatus status = find(q, &found);
    if (status != errSecSuccess) return status;
    if ([q[K(kSecReturnData)] boolValue]) {
        *result = CFBridgingRetain([found.firstObject[K(kSecValueData)] copy]);
    } else {
        *result = CFBridgingRetain([[NSArray alloc] initWithArray:found copyItems:YES]);
    }
    return errSecSuccess;
}

static OSStatus add(CFDictionaryRef attributes, CFTypeRef *result) {
    NSMutableDictionary *item = [(__bridge NSDictionary *)attributes mutableCopy];
    item[K(kSecAttrAccessGroup)] = item[K(kSecAttrAccessGroup)] ?: defaultGroup;
    item[K(kSecAttrSynchronizable)] = item[K(kSecAttrSynchronizable)] ?: @NO;
    // Queries of some libraries match only items with this attribute.
    if (![text(item[K(kSecAttrGeneric)]) isEqual:text(item[K(kSecAttrAccount)])]) abort();
    NSArray *found;
    OSStatus status = find(item, &found);
    if (status == errSecItemNotFound) [items addObject:item];
    return status == errSecItemNotFound ? errSecSuccess : status ?: errSecDuplicateItem;
}

static OSStatus update(CFDictionaryRef query, CFDictionaryRef changes) {
    NSArray *found;
    OSStatus status = find((__bridge NSDictionary *)query, &found);
    for (NSMutableDictionary *item in found) [item addEntriesFromDictionary:(__bridge NSDictionary *)changes];
    return status;
}

static OSStatus delete(CFDictionaryRef query) {
    NSArray *found;
    OSStatus status = find((__bridge NSDictionary *)query, &found);
    [items removeObjectsInArray:found];
    return status;
}

#define INTERPOSE(replacement, original) \
    __attribute__((used, section("__DATA,__interpose"))) static struct { const void *new, *old; } \
        interpose_##original = {(const void *)replacement, (const void *)original}

INTERPOSE(copyMatching, SecItemCopyMatching);
INTERPOSE(add, SecItemAdd);
INTERPOSE(update, SecItemUpdate);
INTERPOSE(delete, SecItemDelete);
