//go:build darwin

// The macOS pasteboard for CrossPointer - Guido Cauli <guido.cauli@gmail.com>
// The text of another computer is promised through a data provider and
// fetched only when a program pastes.

#import <AppKit/AppKit.h>
#include <stdlib.h>
#include <string.h>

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

long cp_clip_offer(unsigned long gen) {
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
