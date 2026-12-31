//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <UserNotifications/UserNotifications.h>
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>
#include "tray_darwin.h"

extern void goTrayOnOpenUI(void);
extern void goTrayOnSendClipboard(void);
extern void goTrayOnOpenDir(void);
extern void goTrayOnToggleDND(void);
extern void goTrayOnToggleAuto(void);
extern void goTrayOnQuit(void);
extern int  goTrayIsDND(void);
extern int  goTrayIsAutostart(void);

@interface ClipDropTrayDelegate : NSObject <NSApplicationDelegate, NSMenuDelegate, UNUserNotificationCenterDelegate> {
@public
    NSStatusItem *_statusItem;
    NSMenu *_menu;
    NSMenuItem *_statusHeaderItem;
    NSMenuItem *_dndItem;
    NSMenuItem *_autoItem;
    NSString *_currentTooltip;
    BOOL _stopping;
    BOOL _notificationsReady;
}
- (void)setupWithIconData:(NSData *)pngData disabled:(BOOL)disabled tooltip:(NSString *)tooltip;
- (void)applyIconData:(NSData *)pngData disabled:(BOOL)disabled tooltip:(NSString *)tooltip;
- (void)teardown;
@end

static ClipDropTrayDelegate *gDelegate = nil;
static atomic_bool gStopRequested = false;
static atomic_bool gNotificationsAvailable = false;

static BOOL clipdropHasBundleIdentifier(void) {
    NSString *bid = [[NSBundle mainBundle] bundleIdentifier];
    return (bid != nil && [bid length] > 0);
}

static void clipdropWakeAndStopApp(void) {
    NSApplication *app = [NSApplication sharedApplication];
    [app stop:nil];
    NSEvent *ev = [NSEvent otherEventWithType:NSEventTypeApplicationDefined
                                     location:NSZeroPoint
                                modifierFlags:0
                                    timestamp:0
                                 windowNumber:0
                                      context:nil
                                      subtype:0
                                        data1:0
                                        data2:0];
    if (ev != nil) {
        [app postEvent:ev atStart:YES];
    }
}

@implementation ClipDropTrayDelegate

- (void)setupWithIconData:(NSData *)pngData disabled:(BOOL)disabled tooltip:(NSString *)tooltip {
    _stopping = NO;
    _notificationsReady = NO;
    _currentTooltip = [tooltip copy];

    _statusItem = [[[NSStatusBar systemStatusBar] statusItemWithLength:NSSquareStatusItemLength] retain];

    _menu = [[NSMenu alloc] initWithTitle:@"ClipDrop"];
    [_menu setAutoenablesItems:NO];
    [_menu setDelegate:self];

    _statusHeaderItem = [[NSMenuItem alloc] initWithTitle:(_currentTooltip ?: @"跨端快投")
                                                   action:nil
                                            keyEquivalent:@""];
    [_statusHeaderItem setEnabled:NO];
    [_menu addItem:_statusHeaderItem];
    [_menu addItem:[NSMenuItem separatorItem]];

    NSMenuItem *openItem = [[NSMenuItem alloc] initWithTitle:@"打开跨端快投"
                                                      action:@selector(onOpenUI:)
                                               keyEquivalent:@""];
    [openItem setTarget:self];
    [_menu addItem:openItem];
    [openItem release];

    NSMenuItem *sendClipItem = [[NSMenuItem alloc] initWithTitle:@"发送当前剪贴板"
                                                          action:@selector(onSendClipboard:)
                                                   keyEquivalent:@""];
    [sendClipItem setTarget:self];
    [_menu addItem:sendClipItem];
    [sendClipItem release];

    NSMenuItem *openDirItem = [[NSMenuItem alloc] initWithTitle:@"打开接收文件夹"
                                                         action:@selector(onOpenDir:)
                                                  keyEquivalent:@""];
    [openDirItem setTarget:self];
    [_menu addItem:openDirItem];
    [openDirItem release];

    [_menu addItem:[NSMenuItem separatorItem]];

    _dndItem = [[NSMenuItem alloc] initWithTitle:@"暂停接收（免打扰）"
                                          action:@selector(onToggleDND:)
                                   keyEquivalent:@""];
    [_dndItem setTarget:self];
    [_menu addItem:_dndItem];

    _autoItem = [[NSMenuItem alloc] initWithTitle:@"登录时自动启动"
                                           action:@selector(onToggleAuto:)
                                    keyEquivalent:@""];
    [_autoItem setTarget:self];
    [_menu addItem:_autoItem];

    [_menu addItem:[NSMenuItem separatorItem]];

    NSMenuItem *quitItem = [[NSMenuItem alloc] initWithTitle:@"退出"
                                                      action:@selector(onQuit:)
                                               keyEquivalent:@"q"];
    [quitItem setTarget:self];
    [_menu addItem:quitItem];
    [quitItem release];

    [_statusItem setMenu:_menu];
    [self applyIconData:pngData disabled:disabled tooltip:tooltip];

    if (clipdropHasBundleIdentifier()) {
        @try {
            UNUserNotificationCenter *center = [UNUserNotificationCenter currentNotificationCenter];
            [center setDelegate:self];
            [center requestAuthorizationWithOptions:(UNAuthorizationOptionAlert | UNAuthorizationOptionSound)
                                  completionHandler:^(BOOL granted, NSError *error) {
                                      (void)granted;
                                      (void)error;
                                  }];
            _notificationsReady = YES;
            atomic_store(&gNotificationsAvailable, true);
        } @catch (NSException *ex) {
            (void)ex;
            _notificationsReady = NO;
            atomic_store(&gNotificationsAvailable, false);
        }
    }
}

- (void)applyIconData:(NSData *)pngData disabled:(BOOL)disabled tooltip:(NSString *)tooltip {
    if (tooltip != nil) {
        NSString *copied = [tooltip copy];
        [_currentTooltip release];
        _currentTooltip = copied;
    }

    NSStatusBarButton *btn = [_statusItem button];
    if (btn != nil) {
        if (pngData != nil && [pngData length] > 0) {
            NSImage *img = [[NSImage alloc] initWithData:pngData];
            if (img != nil) {
                [img setSize:NSMakeSize(18.0, 18.0)];
                [img setTemplate:YES];
                [img setAccessibilityDescription:@"跨端快投"];
                [btn setImage:img];
                [img release];
            }
        }
        [btn setAppearsDisabled:disabled];
        [btn setToolTip:(_currentTooltip ?: @"跨端快投")];
    }
    if (_statusHeaderItem != nil) {
        [_statusHeaderItem setTitle:(_currentTooltip ?: @"跨端快投")];
    }
}

- (void)teardown {
    _stopping = YES;
    atomic_store(&gNotificationsAvailable, false);
    if (_notificationsReady) {
        _notificationsReady = NO;
        @try {
            [[UNUserNotificationCenter currentNotificationCenter] setDelegate:nil];
        } @catch (NSException *ex) {
            (void)ex;
        }
    }
    if (_menu != nil) {
        [_menu cancelTracking];
        [_menu setDelegate:nil];
    }
    if (_statusItem != nil) {
        [_statusItem setMenu:nil];
        [[NSStatusBar systemStatusBar] removeStatusItem:_statusItem];
        [_statusItem release];
        _statusItem = nil;
    }
    [_menu release];
    _menu = nil;
    [_statusHeaderItem release];
    _statusHeaderItem = nil;
    [_dndItem release];
    _dndItem = nil;
    [_autoItem release];
    _autoItem = nil;
    [_currentTooltip release];
    _currentTooltip = nil;
}

- (void)dealloc {
    [self teardown];
    [super dealloc];
}

- (void)menuNeedsUpdate:(NSMenu *)menu {
    (void)menu;
    if (_statusHeaderItem != nil) {
        [_statusHeaderItem setTitle:(_currentTooltip ?: @"跨端快投")];
    }
    if (_dndItem != nil) {
        [_dndItem setState:(goTrayIsDND() ? NSControlStateValueOn : NSControlStateValueOff)];
    }
    if (_autoItem != nil) {
        [_autoItem setState:(goTrayIsAutostart() ? NSControlStateValueOn : NSControlStateValueOff)];
    }
}

- (void)onOpenUI:(id)sender {
    (void)sender;
    goTrayOnOpenUI();
}

- (void)onSendClipboard:(id)sender {
    (void)sender;
    goTrayOnSendClipboard();
}

- (void)onOpenDir:(id)sender {
    (void)sender;
    goTrayOnOpenDir();
}

- (void)onToggleDND:(id)sender {
    (void)sender;
    goTrayOnToggleDND();
}

- (void)onToggleAuto:(id)sender {
    (void)sender;
    goTrayOnToggleAuto();
}

- (void)onQuit:(id)sender {
    (void)sender;
    _stopping = YES;
    goTrayOnQuit();
}

- (void)applicationDidFinishLaunching:(NSNotification *)notification {
    (void)notification;
    if (atomic_load(&gStopRequested)) {
        [self teardown];
        clipdropWakeAndStopApp();
    }
}

- (BOOL)applicationShouldHandleReopen:(NSApplication *)sender hasVisibleWindows:(BOOL)flag {
    (void)sender;
    (void)flag;
    goTrayOnOpenUI();
    return NO;
}

- (NSApplicationTerminateReply)applicationShouldTerminate:(NSApplication *)sender {
    (void)sender;
    if (!_stopping) {
        _stopping = YES;
        goTrayOnQuit();
    }
    // Allow Go's RunLoop to exit cleanly and run defers; backstop timer guarantees
    // macOS logout/shutdown is never stalled even if Go takes longer than expected.
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(1500 * NSEC_PER_MSEC)),
                   dispatch_get_main_queue(), ^{
                       [[NSApplication sharedApplication] replyToApplicationShouldTerminate:YES];
                   });
    return NSTerminateLater;
}

- (void)applicationWillTerminate:(NSNotification *)notification {
    (void)notification;
    if (!_stopping) {
        _stopping = YES;
        goTrayOnQuit();
    }
}

- (void)userNotificationCenter:(UNUserNotificationCenter *)center
       willPresentNotification:(UNNotification *)notification
         withCompletionHandler:(void (^)(UNNotificationPresentationOptions options))completionHandler {
    (void)center;
    (void)notification;
    if (@available(macOS 11.0, *)) {
        completionHandler(UNNotificationPresentationOptionBanner |
                          UNNotificationPresentationOptionList |
                          UNNotificationPresentationOptionSound);
    } else {
        completionHandler(UNNotificationPresentationOptionSound);
    }
}

- (void)userNotificationCenter:(UNUserNotificationCenter *)center
didReceiveNotificationResponse:(UNNotificationResponse *)response
         withCompletionHandler:(void (^)(void))completionHandler {
    (void)center;
    (void)response;
    goTrayOnOpenUI();
    completionHandler();
}

@end

void clipdrop_tray_run(const void *iconBytes, int iconLen, int disabled, const char *tooltip) {
    @autoreleasepool {
        atomic_store(&gStopRequested, false);
        atomic_store(&gNotificationsAvailable, false);

        NSApplication *app = [NSApplication sharedApplication];
        [app setActivationPolicy:NSApplicationActivationPolicyAccessory];

        NSData *pngData = (iconBytes != NULL && iconLen > 0)
            ? [NSData dataWithBytes:iconBytes length:(NSUInteger)iconLen]
            : nil;
        NSString *tip = (tooltip != NULL)
            ? [NSString stringWithUTF8String:tooltip]
            : @"跨端快投 · 正在连接…";

        ClipDropTrayDelegate *delegate = [[ClipDropTrayDelegate alloc] init];
        gDelegate = delegate;
        [app setDelegate:delegate];
        [delegate setupWithIconData:pngData disabled:(disabled != 0) tooltip:tip];

        if (!atomic_load(&gStopRequested)) {
            [app run];
        }

        [app setDelegate:nil];
        [delegate teardown];
        if (gDelegate == delegate) {
            gDelegate = nil;
        }
        [delegate release];
    }
}

void clipdrop_tray_set_status(const void *iconBytes, int iconLen, int disabled, const char *tooltip) {
    @autoreleasepool {
        NSData *pngData = (iconBytes != NULL && iconLen > 0)
            ? [[NSData alloc] initWithBytes:iconBytes length:(NSUInteger)iconLen]
            : nil;
        NSString *tip = (tooltip != NULL)
            ? [[NSString alloc] initWithUTF8String:tooltip]
            : nil;

        // Under MRC, Block_copy retains captured ObjC pointers and Block_release releases them;
        // release our outer ownership immediately after dispatch_async to keep retain counts balanced.
        dispatch_async(dispatch_get_main_queue(), ^{
            @autoreleasepool {
                if (gDelegate != nil) {
                    [gDelegate applyIconData:pngData disabled:(disabled != 0) tooltip:tip];
                }
            }
        });
        [pngData release];
        [tip release];
    }
}

int clipdrop_tray_notify(const char *title, const char *body) {
    @autoreleasepool {
        if (!atomic_load(&gNotificationsAvailable) || !clipdropHasBundleIdentifier()) {
            return 0;
        }
        NSString *nsTitle = (title != NULL)
            ? [[NSString alloc] initWithUTF8String:title]
            : [[NSString alloc] initWithString:@"跨端快投"];
        NSString *nsBody = (body != NULL)
            ? [[NSString alloc] initWithUTF8String:body]
            : [[NSString alloc] initWithString:@""];

        int ok = 0;
        @try {
            UNMutableNotificationContent *content = [[UNMutableNotificationContent alloc] init];
            [content setTitle:(nsTitle ?: @"跨端快投")];
            [content setBody:(nsBody ?: @"")];
            [content setSound:[UNNotificationSound defaultSound]];

            NSString *reqID = [[NSUUID UUID] UUIDString];
            UNNotificationRequest *req = [UNNotificationRequest requestWithIdentifier:reqID
                                                                              content:content
                                                                              trigger:nil];
            // UNUserNotificationCenter is thread-safe; posting synchronously lets us catch
            // any bundle/runtime NSException immediately and fall back to osascript in Go.
            [[UNUserNotificationCenter currentNotificationCenter] addNotificationRequest:req
                                                                   withCompletionHandler:nil];
            [content release];
            ok = 1;
        } @catch (NSException *ex) {
            (void)ex;
            atomic_store(&gNotificationsAvailable, false);
            ok = 0;
        }
        [nsTitle release];
        [nsBody release];
        return ok;
    }
}

void clipdrop_tray_stop(void) {
    atomic_store(&gStopRequested, true);
    dispatch_async(dispatch_get_main_queue(), ^{
        @autoreleasepool {
            if (gDelegate != nil) {
                [gDelegate teardown];
            }
            clipdropWakeAndStopApp();
        }
    });
}
