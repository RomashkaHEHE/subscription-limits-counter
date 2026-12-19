//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>

extern void slcPopupMessage(char *msg);

static const CGFloat kWidth = 300;
// The web view costs tens of MB while it exists, so it is created on a click
// and destroyed this long after the window was closed.
static const NSTimeInterval kReleaseAfter = 60;

@interface SLCPanel : NSPanel
@end
@implementation SLCPanel
- (BOOL)canBecomeKeyWindow { return YES; }
- (BOOL)canBecomeMainWindow { return NO; }
@end

@interface SLCPopup : NSObject <WKScriptMessageHandler, NSWindowDelegate>
@property(copy) NSString *html;
@property(copy) NSString *state;
@property(strong) SLCPanel *panel;
@property(strong) WKWebView *web;
@property(strong) id monitor;
@property(strong) NSTimer *releaseTimer;
@property CGFloat height;
@property BOOL showNext;
@property NSTimeInterval hiddenAt;
@end

static SLCPopup *popup;

@implementation SLCPopup

- (void)create {
	self.panel = [[SLCPanel alloc] initWithContentRect:NSMakeRect(0, 0, kWidth, self.height)
	                                         styleMask:NSWindowStyleMaskBorderless | NSWindowStyleMaskNonactivatingPanel
	                                           backing:NSBackingStoreBuffered
	                                             defer:NO];
	self.panel.level = NSPopUpMenuWindowLevel;
	self.panel.hasShadow = YES;
	self.panel.opaque = YES;
	self.panel.backgroundColor = [NSColor colorWithSRGBRed:10 / 255.0 green:10 / 255.0 blue:11 / 255.0 alpha:1];
	self.panel.hidesOnDeactivate = NO;
	self.panel.releasedWhenClosed = NO;
	self.panel.collectionBehavior = NSWindowCollectionBehaviorCanJoinAllSpaces | NSWindowCollectionBehaviorFullScreenAuxiliary;
	self.panel.appearance = [NSAppearance appearanceNamed:NSAppearanceNameDarkAqua];
	self.panel.delegate = self;

	WKWebViewConfiguration *cfg = [[WKWebViewConfiguration alloc] init];
	[cfg.userContentController addScriptMessageHandler:self name:@"slc"];
	self.web = [[WKWebView alloc] initWithFrame:NSMakeRect(0, 0, kWidth, self.height) configuration:cfg];
	[self.web setValue:@NO forKey:@"drawsBackground"];
	self.web.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
	self.panel.contentView = self.web;
	[self.web loadHTMLString:self.html baseURL:nil];
}

- (void)releaseWeb {
	self.releaseTimer = nil;
	if (!self.panel || self.panel.visible) return;
	[self.web.configuration.userContentController removeScriptMessageHandlerForName:@"slc"];
	self.panel.delegate = nil;
	self.panel.contentView = nil;
	self.web = nil;
	self.panel = nil;
}

- (void)render {
	if (self.web && self.state) [self.web evaluateJavaScript:self.state completionHandler:nil];
}

- (void)userContentController:(WKUserContentController *)c didReceiveScriptMessage:(WKScriptMessage *)m {
	if (![m.body isKindOfClass:[NSString class]]) return;
	NSString *s = m.body;
	if ([s isEqualToString:@"ready"]) { [self render]; return; }
	if ([s isEqualToString:@"hide"]) { [self hide]; return; }
	if ([s hasPrefix:@"h:"]) {
		CGFloat h = [[s substringFromIndex:2] doubleValue];
		if (h < 40 || h > 2000) return;
		self.height = h;
		if (self.showNext) {
			self.showNext = NO;
			[self show];
		} else if (self.panel.visible) {
			[self place];
		}
		return;
	}
	if ([s isEqualToString:@"open"]) [self hide];
	slcPopupMessage((char *)s.UTF8String);
}

- (void)windowDidResignKey:(NSNotification *)n { [self hide]; }

- (void)hide {
	self.showNext = NO;
	if (!self.panel.visible) return;
	[self.panel orderOut:nil];
	self.hiddenAt = [NSDate timeIntervalSinceReferenceDate];
	if (self.monitor) { [NSEvent removeMonitor:self.monitor]; self.monitor = nil; }
	[self.releaseTimer invalidate];
	self.releaseTimer = [NSTimer scheduledTimerWithTimeInterval:kReleaseAfter target:self selector:@selector(releaseWeb) userInfo:nil repeats:NO];
}

// place puts the window under the menu bar, centred on the mouse (the status
// item), inside the visible frame of that screen.
- (void)place {
	NSPoint m = [NSEvent mouseLocation];
	NSScreen *scr = [NSScreen mainScreen];
	for (NSScreen *s in [NSScreen screens]) {
		if (NSPointInRect(m, s.frame)) { scr = s; break; }
	}
	NSRect vf = scr.visibleFrame;
	CGFloat gap = 4;
	CGFloat x = m.x - kWidth / 2;
	x = MAX(NSMinX(vf) + gap, MIN(x, NSMaxX(vf) - kWidth - gap));
	CGFloat top = MIN(NSMaxY(vf), m.y) - gap;
	CGFloat y = MAX(NSMinY(vf) + gap, top - self.height);
	[self.panel setFrame:NSMakeRect(x, y, kWidth, self.height) display:YES];
}

- (void)show {
	[self.releaseTimer invalidate];
	self.releaseTimer = nil;
	[self place];
	[NSApp activateIgnoringOtherApps:YES];
	[self.panel makeKeyAndOrderFront:nil];
	[self.panel makeFirstResponder:self.web];
	__weak SLCPopup *weak = self;
	self.monitor = [NSEvent addGlobalMonitorForEventsMatchingMask:NSEventMaskLeftMouseDown | NSEventMaskRightMouseDown
	                                                      handler:^(NSEvent *e) { [weak hide]; }];
}

- (void)toggle {
	if (self.panel.visible) { [self hide]; return; }
	if (self.showNext || [NSDate timeIntervalSinceReferenceDate] - self.hiddenAt < 0.3) return;
	if (!self.panel) {
		[self create];
		self.showNext = YES; // when the page reports its height
		return;
	}
	[self render];
	[self show];
}
@end

void slcPopupCreate(char *html) {
	NSString *s = [NSString stringWithUTF8String:html];
	free(html);
	dispatch_async(dispatch_get_main_queue(), ^{
		popup = [[SLCPopup alloc] init];
		popup.html = s;
		popup.height = 260;
	});
}

void slcPopupToggle(void) {
	dispatch_async(dispatch_get_main_queue(), ^{ [popup toggle]; });
}

void slcPopupState(char *js) {
	NSString *s = [NSString stringWithUTF8String:js];
	free(js);
	dispatch_async(dispatch_get_main_queue(), ^{
		popup.state = s;
		[popup render];
	});
}
