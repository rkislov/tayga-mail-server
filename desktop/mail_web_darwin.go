package main

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework WebKit -framework Cocoa
#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>

// This read-only system view exists for one message, within its Fyne slot.
// WebKit cannot navigate the application, run message scripts, open windows,
// use persistent storage or handle authentication prompts.
@interface TaygaLetter : WKWebView<WKNavigationDelegate,WKUIDelegate>
@property(copy) NSString *pending;
@property BOOL failed;
@property BOOL lockRequested;
@end

@implementation TaygaLetter
- (void)webView:(WKWebView *)w decidePolicyForNavigationAction:(WKNavigationAction *)a decisionHandler:(void (^)(WKNavigationActionPolicy))allow {
    NSURL *url=a.request.URL;
    if (a.navigationType==WKNavigationTypeOther && a.targetFrame.isMainFrame && [url.absoluteString isEqualToString:@"about:blank"]) {
        allow(WKNavigationActionPolicyAllow);
        return;
    }
    if (a.navigationType==WKNavigationTypeLinkActivated && [url.scheme.lowercaseString isEqualToString:@"https"] && url.absoluteString.length<=8192) {
        self.pending=url.absoluteString;
        self.hidden=YES;
    }
    allow(WKNavigationActionPolicyCancel);
}
- (void)webView:(WKWebView *)w didReceiveAuthenticationChallenge:(NSURLAuthenticationChallenge *)challenge completionHandler:(void (^)(NSURLSessionAuthChallengeDisposition, NSURLCredential *))complete {
    if ([challenge.protectionSpace.authenticationMethod isEqualToString:NSURLAuthenticationMethodServerTrust])
        complete(NSURLSessionAuthChallengePerformDefaultHandling,nil);
    else complete(NSURLSessionAuthChallengeCancelAuthenticationChallenge,nil);
}
- (void)webView:(WKWebView *)w didFailProvisionalNavigation:(WKNavigation *)n withError:(NSError *)error {
    if (error.code!=NSURLErrorCancelled) self.failed=YES;
}
- (void)webView:(WKWebView *)w didFailNavigation:(WKNavigation *)n withError:(NSError *)error {
    if (error.code!=NSURLErrorCancelled) self.failed=YES;
}
- (void)webViewWebContentProcessDidTerminate:(WKWebView *)w { self.failed=YES; }
- (NSMenu *)menuForEvent:(NSEvent *)event { return nil; }
- (void)willOpenMenu:(NSMenu *)menu withEvent:(NSEvent *)event {
    [menu removeAllItems];
    [menu addItemWithTitle:@"Копировать" action:@selector(copy:) keyEquivalent:@""];
}
- (BOOL)performKeyEquivalent:(NSEvent *)event {
    if ((event.modifierFlags & NSEventModifierFlagCommand) && event.keyCode==37) {
        self.hidden=YES; self.lockRequested=YES; return YES;
    }
    return [super performKeyEquivalent:event];
}
@end

static void *letterOpen(uintptr_t handle, const char *html, size_t length) {
    @autoreleasepool {
        if (![NSThread isMainThread] || !handle) return NULL;
        NSWindow *window=(__bridge NSWindow *)(void *)handle;
        if (!window.contentView) return NULL;
        NSString *document=[[NSString alloc] initWithBytes:html length:length encoding:NSUTF8StringEncoding];
        if (!document) return NULL;
        WKWebViewConfiguration *config=[WKWebViewConfiguration new];
        config.websiteDataStore=WKWebsiteDataStore.nonPersistentDataStore;
        config.defaultWebpagePreferences.allowsContentJavaScript=NO;
        config.preferences.javaScriptCanOpenWindowsAutomatically=NO;
        config.mediaTypesRequiringUserActionForPlayback=WKAudiovisualMediaTypeAll;
        TaygaLetter *web=[[TaygaLetter alloc] initWithFrame:NSMakeRect(0,0,500,350) configuration:config];
        web.hidden=YES;
        web.underPageBackgroundColor=NSColor.whiteColor;
        web.allowsBackForwardNavigationGestures=NO;
        web.allowsLinkPreview=NO;
        web.navigationDelegate=web;
        web.UIDelegate=web;
        [window.contentView addSubview:web positioned:NSWindowAbove relativeTo:nil];
        [web loadHTMLString:document baseURL:nil];
        return (__bridge_retained void *)web;
    }
}
static int letterFrame(void *handle, double x,double y,double width,double height,double cw,double ch,int hide,char **link) {
    @autoreleasepool {
        TaygaLetter *web=(__bridge TaygaLetter *)handle;
        if (web.lockRequested) return 2;
        if (web.failed || !web.superview) return 1;
        if (web.pending) {
            *link=strdup(web.pending.UTF8String);
            web.pending=nil;
            return 3;
        }
        if (hide || cw<=0 || ch<=0 || width<8 || height<8) {
            web.hidden=YES;
            return 0;
        }
        NSView *parent=web.superview;
        double sx=parent.bounds.size.width/cw,sy=parent.bounds.size.height/ch;
        NSRect rect=NSMakeRect(x*sx,(parent.isFlipped?y:ch-y-height)*sy,width*sx,height*sy);
        rect=NSIntersectionRect(NSIntegralRect(rect),parent.bounds);
        if (!NSEqualRects(web.frame,rect)) web.frame=rect;
        if (web.hidden) web.hidden=NO;
        return 0;
    }
}
static void letterClose(void *handle) {
    @autoreleasepool {
        TaygaLetter *web=(__bridge_transfer TaygaLetter *)handle;
        web.hidden=YES;
        [web stopLoading];
        web.navigationDelegate=nil;
        web.UIDelegate=nil;
        if ([web.window.firstResponder isKindOfClass:[NSView class]] &&
            [(NSView *)web.window.firstResponder isDescendantOf:web])
            [web.window makeFirstResponder:web.window.contentView];
        [web removeFromSuperview];
    }
}
*/
import "C"

import (
	"time"
	"unsafe"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver"
)

const nativeMailHTML = true

func canFormatMail(w fyne.Window) bool {
	_, ok := w.(driver.NativeWindow)
	return ok
}

func (d *desk) attachLetter(slot obj, markup string, fallback func()) bool {
	native, ok := d.w.(driver.NativeWindow)
	if !ok || markup == "" {
		return false
	}
	var view unsafe.Pointer
	native.RunNative(func(raw any) {
		if mac, ok := raw.(driver.MacWindowContext); ok && mac.NSWindow != 0 {
			view = C.letterOpen(C.uintptr_t(mac.NSWindow), (*C.char)(unsafe.Pointer(unsafe.StringData(markup))), C.size_t(len(markup)))
		}
	})
	if view == nil {
		return false
	}
	done := make(chan struct{})
	d.stopLetter = func() {
		close(done)
		C.letterClose(view)
		view = nil
	}
	// Fyne popups are drawn within the GL surface. Keep native content below
	// them by hiding it while a popup is present, and follow window resizes.
	update := func() {
		if view == nil {
			return
		}
		cv := d.w.Canvas()
		size, screen := slot.Size(), cv.Size()
		p := fyne.CurrentApp().Driver().AbsolutePositionForObject(slot)
		hide := 0
		if !slot.Visible() || cv.Overlays().Top() != nil {
			hide = 1
		}
		var link *C.char
		result := C.letterFrame(view, C.double(p.X), C.double(p.Y), C.double(size.Width), C.double(size.Height), C.double(screen.Width), C.double(screen.Height), C.int(hide), &link)
		switch result {
		case 1:
			d.closeLetter()
			fallback()
		case 2:
			d.lock()
		case 3:
			if link != nil {
				target := C.GoString(link)
				C.free(unsafe.Pointer(link))
				d.confirmMailLink(target)
			}
		}
	}
	go func() {
		ticker := time.NewTicker(120 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				fyne.DoAndWait(update)
			}
		}
	}()
	return true
}
