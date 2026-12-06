//go:build darwin

// The macOS pasteboard for CrossPointer - Guido Cauli <guido.cauli@gmail.com>
// The text of another computer is promised through a data provider and
// fetched only when a program pastes.

#import <AppKit/AppKit.h>
#include <stdlib.h>
#include <string.h>
#include <pthread.h>

extern char *cpClipFetch(unsigned long gen); // Go: malloc'd UTF-8, or NULL

@interface CPProvider : NSObject <NSPasteboardItemDataProvider>
@property unsigned long gen;
@end

@implementation CPProvider
- (void)pasteboard:(NSPasteboard *)pb item:(NSPasteboardItem *)item provideDataForType:(NSString *)type {
	char *s = cpClipFetch(self.gen);
	if (s == NULL) return;
	NSString *str = [[NSString alloc] initWithUTF8String:s];
	free(s);
	if (str != nil) {
		[item setString:str forType:type];
		[str release];
	}
}
- (void)pasteboardFinishedWithDataProvider:(NSPasteboard *)pb {
}
@end

static CPProvider *cp_provider = nil; // kept alive while it may be asked

long cp_clip_count(void) {
	@autoreleasepool {
		return (long)[[NSPasteboard generalPasteboard] changeCount];
	}
}

char *cp_clip_read(void) {
	@autoreleasepool {
		NSString *s = [[NSPasteboard generalPasteboard] stringForType:NSPasteboardTypeString];
		if (s == nil) return NULL;
		const char *u = [s UTF8String];
		return u ? strdup(u) : NULL;
	}
}

static long cp_do_offer(unsigned long gen) {
	@autoreleasepool {
		NSPasteboard *pb = [NSPasteboard generalPasteboard];
		CPProvider *p = [[CPProvider alloc] init];
		p.gen = gen;
		NSPasteboardItem *item = [[[NSPasteboardItem alloc] init] autorelease];
		if (![item setDataProvider:p forTypes:@[NSPasteboardTypeString]]) {
			[p release];
			return -1;
		}
		[pb clearContents];
		BOOL ok = [pb writeObjects:@[item]];
		if (cp_provider != nil) [cp_provider release];
		cp_provider = p;
		return ok ? (long)[pb changeCount] : -1;
	}
}

// The pasteboard asks the provider through the run loop of the thread that
// wrote the promise: the promises are written on a thread whose run loop
// always runs, since a command-line program has no main run loop.
static CFRunLoopRef cp_loop = NULL;
static dispatch_semaphore_t cp_ready;
static pthread_once_t cp_once = PTHREAD_ONCE_INIT;

static void cp_noop(CFRunLoopTimerRef t, void *info) {}

static void *cp_thread(void *arg) {
	CFRunLoopTimerRef keep = CFRunLoopTimerCreate(NULL, CFAbsoluteTimeGetCurrent() + 1e10, 1e10, 0, 0, cp_noop, NULL);
	CFRunLoopAddTimer(CFRunLoopGetCurrent(), keep, kCFRunLoopCommonModes);
	cp_loop = CFRunLoopGetCurrent();
	CFRetain(cp_loop);
	dispatch_semaphore_signal(cp_ready);
	for (;;) CFRunLoopRun();
	return NULL;
}

static void cp_start(void) {
	cp_ready = dispatch_semaphore_create(0);
	pthread_t t;
	pthread_create(&t, NULL, cp_thread, NULL);
	pthread_detach(t);
	dispatch_semaphore_wait(cp_ready, DISPATCH_TIME_FOREVER);
}

long cp_clip_offer(unsigned long gen) {
	pthread_once(&cp_once, cp_start);
	__block long r = -1;
	dispatch_semaphore_t done = dispatch_semaphore_create(0);
	CFRunLoopPerformBlock(cp_loop, kCFRunLoopCommonModes, ^{
		r = cp_do_offer(gen);
		dispatch_semaphore_signal(done);
	});
	CFRunLoopWakeUp(cp_loop);
	dispatch_semaphore_wait(done, DISPATCH_TIME_FOREVER);
	dispatch_release(done);
	return r;
}

// The pasteboard asks for promised data on the main thread: a command-line
// program serves the main run loop with cp_main_run while it works elsewhere.
static volatile int cp_main_stopped = 0;

void cp_main_run(void) {
	CFRunLoopTimerRef keep = CFRunLoopTimerCreate(NULL, CFAbsoluteTimeGetCurrent() + 1e10, 1e10, 0, 0, cp_noop, NULL);
	CFRunLoopAddTimer(CFRunLoopGetMain(), keep, kCFRunLoopCommonModes);
	while (!cp_main_stopped) {
		CFRunLoopRun();
	}
}

void cp_main_stop(void) {
	cp_main_stopped = 1;
	CFRunLoopStop(CFRunLoopGetMain());
}
