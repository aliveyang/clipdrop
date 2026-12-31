//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <CoreFoundation/CoreFoundation.h>
#import <CoreGraphics/CoreGraphics.h>
#include <limits.h>
#include <stdlib.h>
#include <string.h>
#include "clipboard_darwin.h"

int clipdrop_pb_write_text(const char *utf8, int length) {
    @autoreleasepool {
        NSString *str = nil;
        if (utf8 == NULL || length <= 0) {
            str = [[NSString alloc] initWithString:@""];
        } else {
            str = [[NSString alloc] initWithBytes:utf8
                                           length:(NSUInteger)length
                                         encoding:NSUTF8StringEncoding];
        }
        if (str == nil) {
            return -1;
        }
        NSPasteboard *pb = [NSPasteboard generalPasteboard];
        [pb clearContents];
        BOOL ok = [pb setString:str forType:NSPasteboardTypeString];
        [str release];
        return ok ? 0 : -1;
    }
}

int clipdrop_pb_read_text(char **outBuf, int *outLen) {
    @autoreleasepool {
        if (outBuf == NULL || outLen == NULL) {
            return -1;
        }
        *outBuf = NULL;
        *outLen = 0;

        NSPasteboard *pb = [NSPasteboard generalPasteboard];
        NSString *str = [pb stringForType:NSPasteboardTypeString];
        if (str == nil) {
            return -1;
        }
        NSData *data = [str dataUsingEncoding:NSUTF8StringEncoding];
        if (data == nil) {
            return -1;
        }
        NSUInteger len = [data length];
        if (len == 0) {
            return 0;
        }
        if (len > (NSUInteger)INT_MAX) {
            return -1;
        }
        char *buf = (char *)malloc(len);
        if (buf == NULL) {
            return -1;
        }
        memcpy(buf, [data bytes], len);
        *outBuf = buf;
        *outLen = (int)len;
        return 0;
    }
}

int clipdrop_pb_write_files(const char **paths, int count) {
    @autoreleasepool {
        if (paths == NULL || count <= 0) {
            return 0;
        }
        NSFileManager *fm = [NSFileManager defaultManager];
        NSMutableArray<NSURL *> *urls = [[NSMutableArray alloc] initWithCapacity:(NSUInteger)count];
        for (int i = 0; i < count; i++) {
            if (paths[i] == NULL) {
                continue;
            }
            NSString *p = [fm stringWithFileSystemRepresentation:paths[i] length:strlen(paths[i])];
            if (p != nil) {
                NSURL *u = [NSURL fileURLWithPath:p];
                if (u != nil) {
                    [urls addObject:u];
                }
            }
        }
        if ([urls count] == 0) {
            [urls release];
            return -1;
        }
        NSPasteboard *pb = [NSPasteboard generalPasteboard];
        [pb clearContents];
        BOOL ok = [pb writeObjects:urls];
        [urls release];
        return ok ? 0 : -1;
    }
}

int clipdrop_is_screen_locked(void) {
    @autoreleasepool {
        CFDictionaryRef dict = CGSessionCopyCurrentDictionary();
        if (dict == NULL) {
            return 0;
        }
        int locked = 0;
        CFTypeRef val = CFDictionaryGetValue(dict, CFSTR("CGSSessionScreenIsLocked"));
        if (val != NULL && CFGetTypeID(val) == CFBooleanGetTypeID()) {
            locked = CFBooleanGetValue((CFBooleanRef)val) ? 1 : 0;
        }
        CFRelease(dict);
        return locked;
    }
}
