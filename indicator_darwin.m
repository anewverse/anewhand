//go:build darwin && cgo

#import "desktop_darwin.h"
#import <AppKit/AppKit.h>
#import <ApplicationServices/ApplicationServices.h>

// Passive status only. No key window, activation, event monitor or recording.
// Keep the chip outside the controls and out of window-only captures.
@interface AHIndicator : NSObject
@property(nonatomic,strong) NSPanel *panel;
@property(nonatomic,strong) NSTimer *timer;
@property(nonatomic,strong) NSRunningApplication *app;
@property(nonatomic,strong) id target;
@property(nonatomic) CGWindowID windowNumber;
@property(nonatomic) int pid;
@property(nonatomic) int index;
@property(nonatomic,copy) NSString *title;
@end

static id readAX(AXUIElementRef e, CFStringRef key) {
    CFTypeRef result = NULL;
    if (!e || AXUIElementCopyAttributeValue(e, key, &result) != kAXErrorSuccess) return nil;
    return CFBridgingRelease(result);
}

@implementation AHIndicator
- (BOOL)locate:(CGRect *)frame {
    if (!self.app.active || self.app.terminated) return NO;
    if (self.index >= 0) {
        // Pin once; a different AX window must not inherit this badge.
        AXUIElementRef root = AXUIElementCreateApplication(self.pid);
        if (!root) return NO;
        AXUIElementSetMessagingTimeout(root,0.06);
        if (!self.target) {
            NSArray *windows = readAX(root,kAXWindowsAttribute);
            if (self.index < (int)windows.count) {
                id w = windows[self.index];
                NSString *title = readAX((__bridge AXUIElementRef)w,kAXTitleAttribute);
                if ([[(title ?: @"") stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceAndNewlineCharacterSet] isEqual:self.title]) self.target = w;
            }
        }
        id focused=readAX(root,kAXFocusedWindowAttribute);
        CFRelease(root);
        if (!self.target || ![self.target isEqual:focused]) return NO;
        AXUIElementRef w=(__bridge AXUIElementRef)self.target;
        AXUIElementSetMessagingTimeout(w,0.06);
        id pos=readAX(w,kAXPositionAttribute), size=readAX(w,kAXSizeAttribute);
        return pos && size && AXValueGetValue((__bridge AXValueRef)pos,kAXValueCGPointType,&frame->origin) &&
            AXValueGetValue((__bridge AXValueRef)size,kAXValueCGSizeType,&frame->size);
    }
    NSArray *list = CFBridgingRelease(CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements,kCGNullWindowID));
    for (NSDictionary *info in list) {
        if ([info[(id)kCGWindowOwnerPID] intValue]!=self.pid || [info[(id)kCGWindowLayer] intValue]!=0 ||
            [info[(id)kCGWindowAlpha] doubleValue]<=0) continue;
        CGWindowID number=[info[(id)kCGWindowNumber] unsignedIntValue];
        if (!self.windowNumber) self.windowNumber=number;
        return number==self.windowNumber && CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)info[(id)kCGWindowBounds],frame);
    }
    return NO;
}
- (void)refresh {
    CGRect box;
    if (![self locate:&box] || CGRectIsEmpty(box)) {
        if (self.panel.visible) [self.panel orderOut:nil];
        return;
    }
    CGFloat top=CGDisplayBounds(CGMainDisplayID()).size.height - box.origin.y;
    NSRect target=NSMakeRect(box.origin.x, top-box.size.height, box.size.width, box.size.height);
    NSRect visible=NSZeroRect;
    for (NSScreen *screen in NSScreen.screens) {
        NSRect part=NSIntersectionRect(screen.visibleFrame, target);
        if (part.size.width*part.size.height > visible.size.width*visible.size.height) visible=part;
    }
    if (visible.size.width<96 || visible.size.height<26) { [self.panel orderOut:nil]; return; }
    // Float immediately above the title bar, or inset near its centre if maximised.
    NSPoint origin=NSMakePoint(NSMinX(visible)+4,NSMaxY(visible)+3);
    BOOL fits=NO;
    for (NSScreen *screen in NSScreen.screens)
        if (NSContainsRect(screen.visibleFrame,NSMakeRect(origin.x,origin.y,88,22))) fits=YES;
    if (!fits) origin=NSMakePoint(round(NSMidX(visible)-44),NSMaxY(visible)-25);
    [self.panel setFrameOrigin:origin];
    if (!self.panel.visible) [self.panel orderFrontRegardless];
}
- (void)start {
    if (!NSApp) return;
    self.app=[NSRunningApplication runningApplicationWithProcessIdentifier:self.pid];
    if (!self.app) return;
    NSPanel *p=[[NSPanel alloc] initWithContentRect:NSMakeRect(0,0,88,22)
        styleMask:NSWindowStyleMaskBorderless|NSWindowStyleMaskNonactivatingPanel backing:NSBackingStoreBuffered defer:NO];
    p.becomesKeyOnlyIfNeeded=YES;
    p.hidesOnDeactivate=NO;
    p.opaque=NO;
    p.backgroundColor=NSColor.clearColor;
    p.hasShadow=NO;
    p.ignoresMouseEvents=YES;
    p.level=NSFloatingWindowLevel;
    p.collectionBehavior=NSWindowCollectionBehaviorCanJoinAllSpaces|NSWindowCollectionBehaviorFullScreenAuxiliary|NSWindowCollectionBehaviorIgnoresCycle;
    p.contentView.wantsLayer=YES;
    p.contentView.layer.cornerRadius=11;
    p.contentView.layer.backgroundColor=[NSColor colorWithSRGBRed:0.36 green:0.32 blue:0.86 alpha:0.98].CGColor;
    NSImageView *icon=[[NSImageView alloc] initWithFrame:NSMakeRect(7,3,16,16)];
    if (@available(macOS 11.0,*)) {
        icon.image=[NSImage imageWithSystemSymbolName:@"person.crop.rectangle" accessibilityDescription:@"AnewHand"];
        icon.contentTintColor=NSColor.whiteColor;
    }
    [p.contentView addSubview:icon];
    NSTextField *label=[NSTextField labelWithString:@"AnewHand"];
    label.font=[NSFont systemFontOfSize:10.5 weight:NSFontWeightSemibold];
    label.textColor=NSColor.whiteColor;
    label.frame=NSMakeRect(25,4,61,14);
    [p.contentView addSubview:label];
    self.panel=p;
    [self refresh];
    __weak AHIndicator *weakSelf=self;
    self.timer=[NSTimer timerWithTimeInterval:0.15 repeats:YES block:^(NSTimer *timer){ [weakSelf refresh]; }];
    [NSRunLoop.mainRunLoop addTimer:self.timer forMode:NSRunLoopCommonModes];
}
- (void)stop {
    [self.timer invalidate];
    self.timer=nil;
    [self.panel orderOut:nil];
    self.panel=nil;
    self.target=nil;
}
@end

void *ah_indicator(int pid,int index,const char *title) {
    @autoreleasepool {
        AHIndicator *indicator=[AHIndicator new];
        indicator.pid=pid;
        indicator.index=index;
        indicator.title=[NSString stringWithUTF8String:title];
        dispatch_async(dispatch_get_main_queue(),^{[indicator start];});
        return (__bridge_retained void *)indicator;
    }
}
void ah_indicator_end(void *token) {
    if (!token) return;
    AHIndicator *indicator=CFBridgingRelease(token);
    dispatch_async(dispatch_get_main_queue(),^{[indicator stop];});
}
