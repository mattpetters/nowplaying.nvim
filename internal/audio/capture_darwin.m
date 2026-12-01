// capture_darwin.m — ScreenCaptureKit audio capture for macOS 13+.
// Exposes a C API consumed by capture_darwin.go via cgo.

#import <ScreenCaptureKit/ScreenCaptureKit.h>
#import <CoreMedia/CoreMedia.h>
#import <AudioToolbox/AudioToolbox.h>
#import <os/lock.h>
#include <stdarg.h>
#include <stdio.h>
#include <string.h>

// Failure codes returned by audio_capture_start.
#define NP_ERR_UNSUPPORTED  -1
#define NP_ERR_CONTENT      -2
#define NP_ERR_NO_APP       -3
#define NP_ERR_NO_DISPLAY   -4
#define NP_ERR_ADD_OUTPUT   -5
#define NP_ERR_START        -6

// --- Ring buffer ---
// Power-of-2 ring buffer for passing float32 PCM samples from the
// ScreenCaptureKit callback (arbitrary dispatch queue) to Go (~30Hz poll).

#define RING_BITS 16
#define RING_SIZE (1 << RING_BITS)  // 65536 samples (~1.5s at 44.1kHz)
#define RING_MASK (RING_SIZE - 1)

static float g_ring[RING_SIZE];
static uint32_t g_wpos = 0;
static uint32_t g_rpos = 0;
static os_unfair_lock g_lock = OS_UNFAIR_LOCK_INIT;

// --- Stream output delegate ---

API_AVAILABLE(macos(13.0))
@interface NPAudioDelegate : NSObject <SCStreamOutput>
@end

@implementation NPAudioDelegate

- (void)stream:(SCStream *)stream
    didOutputSampleBuffer:(CMSampleBufferRef)sampleBuffer
                   ofType:(SCStreamOutputType)type {
    if (type != SCStreamOutputTypeAudio) return;

    AudioBufferList abl;
    CMBlockBufferRef blockBuf = NULL;
    OSStatus status = CMSampleBufferGetAudioBufferListWithRetainedBlockBuffer(
        sampleBuffer, NULL, &abl, sizeof(abl), NULL, NULL,
        kCMSampleBufferFlag_AudioBufferList_Assure16ByteAlignment,
        &blockBuf);
    if (status != noErr) return;

    float *samples = (float *)abl.mBuffers[0].mData;
    uint32_t count = abl.mBuffers[0].mDataByteSize / sizeof(float);

    os_unfair_lock_lock(&g_lock);
    for (uint32_t i = 0; i < count; i++) {
        g_ring[g_wpos & RING_MASK] = samples[i];
        g_wpos++;
    }
    os_unfair_lock_unlock(&g_lock);

    if (blockBuf) CFRelease(blockBuf);
}

@end

// --- Global state ---

static SCStream *g_stream API_AVAILABLE(macos(13.0)) = nil;
static NPAudioDelegate *g_delegate API_AVAILABLE(macos(13.0)) = nil;

// --- C API ---

int audio_capture_available(void) {
    if (@available(macOS 13.0, *)) {
        return 1;
    }
    return 0;
}

// Records why the last start attempt failed, for the Go layer to surface.
static char g_last_error[512];

static void np_set_error(const char *fmt, ...) {
    va_list ap;
    va_start(ap, fmt);
    vsnprintf(g_last_error, sizeof(g_last_error), fmt, ap);
    va_end(ap);
}

int audio_capture_last_error(char *buf, int len) {
    if (!buf || len <= 0) return 0;
    strncpy(buf, g_last_error, (size_t)len - 1);
    buf[len - 1] = '\0';
    return (int)strlen(buf);
}

int audio_capture_start(const char *bundle_id) {
    if (!(@available(macOS 13.0, *))) {
        np_set_error("macOS 13 or later is required for audio capture");
        return NP_ERR_UNSUPPORTED;
    }

    g_last_error[0] = '\0';
    NSString *bid = [NSString stringWithUTF8String:bundle_id];

    // Step 1: fetch shareable content and wait for it.
    //
    // The stream MUST NOT be created or started from inside this completion
    // handler — doing so reliably fails with CoreGraphics error 1003
    // ("Start stream failed"). Hand the content back to the calling thread
    // and build the stream there instead.
    __block SCShareableContent *content = nil;
    __block NSError *fetchErr = nil;
    dispatch_semaphore_t fetchSem = dispatch_semaphore_create(0);

    [SCShareableContent getShareableContentExcludingDesktopWindows:YES
        onScreenWindowsOnly:NO
        completionHandler:^(SCShareableContent *c, NSError *error) {
            content = [c retain];
            fetchErr = [error retain];
            dispatch_semaphore_signal(fetchSem);
        }];

    if (dispatch_semaphore_wait(fetchSem,
            dispatch_time(DISPATCH_TIME_NOW, 5 * NSEC_PER_SEC)) != 0) {
        dispatch_release(fetchSem);
        np_set_error("timed out querying shareable content");
        return NP_ERR_CONTENT;
    }
    dispatch_release(fetchSem);

    if (fetchErr || !content) {
        // Almost always a denied "Screen & System Audio Recording" permission.
        np_set_error("screen recording permission denied or unavailable: %s",
            fetchErr ? fetchErr.localizedDescription.UTF8String : "no content");
        [content release];
        [fetchErr release];
        return NP_ERR_CONTENT;
    }
    [fetchErr release];

    // Step 2: locate the target application and a display to scope the filter.
    SCRunningApplication *targetApp = nil;
    NSMutableArray *excluded = [NSMutableArray array];
    for (SCRunningApplication *app in content.applications) {
        if ([app.bundleIdentifier isEqualToString:bid]) {
            targetApp = app;
        } else {
            [excluded addObject:app];
        }
    }
    if (!targetApp) {
        np_set_error("application %s is not running", bundle_id);
        [content release];
        return NP_ERR_NO_APP;
    }

    SCDisplay *display = content.displays.firstObject;
    if (!display) {
        np_set_error("no display available to attach the capture stream");
        [content release];
        return NP_ERR_NO_DISPLAY;
    }

    // Step 3: build the stream on this thread and start it.
    SCContentFilter *filter = [[SCContentFilter alloc]
        initWithDisplay:display
        excludingApplications:excluded
        exceptingWindows:@[]];

    SCStreamConfiguration *config = [[SCStreamConfiguration alloc] init];
    config.capturesAudio = YES;
    config.excludesCurrentProcessAudio = YES;
    config.channelCount = 1;
    config.sampleRate = 44100;
    // Minimize video overhead — we only want audio.
    config.width = 2;
    config.height = 2;
    config.minimumFrameInterval = CMTimeMake(1, 1);

    g_delegate = [[NPAudioDelegate alloc] init];
    g_stream = [[SCStream alloc] initWithFilter:filter
        configuration:config
        delegate:nil];

    [filter release];
    [config release];
    [content release];

    NSError *addErr = nil;
    [g_stream addStreamOutput:g_delegate
        type:SCStreamOutputTypeAudio
        sampleHandlerQueue:dispatch_get_global_queue(QOS_CLASS_USER_INTERACTIVE, 0)
        error:&addErr];
    if (addErr) {
        np_set_error("could not attach audio output: %s",
            addErr.localizedDescription.UTF8String);
        [g_stream release]; g_stream = nil;
        [g_delegate release]; g_delegate = nil;
        return NP_ERR_ADD_OUTPUT;
    }

    __block NSError *startErr = nil;
    dispatch_semaphore_t startSem = dispatch_semaphore_create(0);
    [g_stream startCaptureWithCompletionHandler:^(NSError *err) {
        startErr = [err retain];
        dispatch_semaphore_signal(startSem);
    }];

    if (dispatch_semaphore_wait(startSem,
            dispatch_time(DISPATCH_TIME_NOW, 5 * NSEC_PER_SEC)) != 0) {
        dispatch_release(startSem);
        np_set_error("timed out starting the capture stream");
        [g_stream release]; g_stream = nil;
        [g_delegate release]; g_delegate = nil;
        return NP_ERR_START;
    }
    dispatch_release(startSem);

    if (startErr) {
        np_set_error("could not start capture stream: %s",
            startErr.localizedDescription.UTF8String);
        [startErr release];
        [g_stream release]; g_stream = nil;
        [g_delegate release]; g_delegate = nil;
        return NP_ERR_START;
    }

    return 0;
}

void audio_capture_stop(void) {
    if (@available(macOS 13.0, *)) {
        if (g_stream) {
            dispatch_semaphore_t sem = dispatch_semaphore_create(0);
            [g_stream stopCaptureWithCompletionHandler:^(NSError *err) {
                (void)err;
                dispatch_semaphore_signal(sem);
            }];
            dispatch_semaphore_wait(sem,
                dispatch_time(DISPATCH_TIME_NOW, 2 * NSEC_PER_SEC));
            g_stream = nil;
            g_delegate = nil;
        }
    }
}

int audio_capture_read(float *buf, int max_samples) {
    os_unfair_lock_lock(&g_lock);
    uint32_t avail = g_wpos - g_rpos;
    if (avail > RING_SIZE) {
        // Writer lapped reader — skip to latest data.
        g_rpos = g_wpos - RING_SIZE;
        avail = RING_SIZE;
    }
    uint32_t to_read = avail < (uint32_t)max_samples
        ? avail : (uint32_t)max_samples;
    for (uint32_t i = 0; i < to_read; i++) {
        buf[i] = g_ring[g_rpos & RING_MASK];
        g_rpos++;
    }
    os_unfair_lock_unlock(&g_lock);
    return (int)to_read;
}
