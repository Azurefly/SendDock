//go:build darwin && cgo

#import <Foundation/Foundation.h>
#import <LocalAuthentication/LocalAuthentication.h>
#import <Security/Security.h>
#import <dispatch/dispatch.h>
#import <string.h>

static OSStatus SDRead(NSDictionary *fields, unsigned char *out) {
    CFTypeRef result=NULL;
    OSStatus rc=SecItemCopyMatching((CFDictionaryRef)fields,&result);
    if (rc==errSecSuccess) {
        if(result && CFGetTypeID(result)==CFDataGetTypeID() && CFDataGetLength((CFDataRef)result)==32) {
            memcpy(out, CFDataGetBytePtr((CFDataRef)result), 32);
        } else rc=errSecDecode;
    }
    if(result) CFRelease(result);
    return rc;
}

// One LocalAuthentication challenge gates a session's two reads. Neither Touch ID information
// nor the macOS login password is requested by the web UI or passed to Go.
int SDKeychain(const char *account,const char *reason,int create,unsigned char *out,unsigned char *alsoFiles) {
    @autoreleasepool {
        NSString *name=[NSString stringWithUTF8String:account];
        NSString *service=@"local.senddock.personal.v2";
        NSDictionary *identity=@{
           (id)kSecClass:(id)kSecClassGenericPassword,
           (id)kSecAttrService:service,
           (id)kSecAttrAccount:name,
           (id)kSecAttrSynchronizable:@NO
        };
        NSMutableDictionary *fields=[NSMutableDictionary dictionaryWithDictionary:identity];
        if (create) {
            fields[(id)kSecAttrLabel]=[NSString stringWithFormat:@"SendDock · %@",[name hasSuffix:@"-files"]?@"文件解锁":@"本机身份"];
            fields[(id)kSecValueData]=[NSData dataWithBytes:out length:32];
            return (int)SecItemAdd((CFDictionaryRef)fields,NULL);
        }
        LAContext *context=[[LAContext alloc] init];
        context.touchIDAuthenticationAllowableReuseDuration=0;
        NSError *error=nil;
        if (![context canEvaluatePolicy:LAPolicyDeviceOwnerAuthentication error:&error]) {
            [context release];
            return -128;
        }
        dispatch_semaphore_t waiting=dispatch_semaphore_create(0);
        __block BOOL success=NO;
        [context evaluatePolicy:LAPolicyDeviceOwnerAuthentication
          localizedReason:[NSString stringWithUTF8String:reason]
          reply:^(BOOL ok,NSError *err) {
              success=ok;
              dispatch_semaphore_signal(waiting);
          }];
        dispatch_semaphore_wait(waiting,DISPATCH_TIME_FOREVER);
        dispatch_release(waiting);
        [context invalidate];
        [context release];
        if(!success) return -128;
        fields[(id)kSecReturnData]=@YES;
        fields[(id)kSecMatchLimit]=(id)kSecMatchLimitOne;
        OSStatus rc=SDRead(fields, out);
        if(rc!=errSecSuccess || !alsoFiles) return (int)rc;
        if(![name hasSuffix:@"-profile"]) return (int)errSecParam;
        NSString *device=[name substringToIndex:name.length-@"-profile".length];
        fields[(id)kSecAttrAccount]=[device stringByAppendingString:@"-files"];
        return (int)SDRead(fields, alsoFiles);
    }
}
