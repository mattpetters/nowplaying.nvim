//go:build darwin && cgo

package audio

/*
#cgo LDFLAGS: -framework ScreenCaptureKit -framework CoreMedia -framework AudioToolbox -framework Foundation

#include <stdlib.h>

extern int  audio_capture_available(void);
extern int  audio_capture_start(const char *bundle_id);
extern void audio_capture_stop(void);
extern int  audio_capture_read(float *buf, int max_samples);
extern int  audio_capture_last_error(char *buf, int len);
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"
)

// Failure codes returned by audio_capture_start, mirroring the NP_ERR_*
// constants in capture_darwin.m.
const (
	errUnsupported = -1
	errContent     = -2
	errNoApp       = -3
	errNoDisplay   = -4
	errAddOutput   = -5
	errStart       = -6
)

// ErrPermissionDenied reports that macOS withheld the "Screen & System Audio
// Recording" permission the capture stream needs. The caller is expected to
// fall back to simulated visuals and tell the user to grant it.
var ErrPermissionDenied = errors.New("screen recording permission denied")

// ErrAppNotRunning reports that the application we wanted to tap is not running.
var ErrAppNotRunning = errors.New("target application is not running")

func captureAvailable() bool {
	return C.audio_capture_available() != 0
}

// lastError returns the detail string recorded by the most recent failed
// start attempt, or "" if the ObjC layer recorded nothing.
func lastError() string {
	buf := make([]byte, 512)
	n := C.audio_capture_last_error((*C.char)(unsafe.Pointer(&buf[0])), C.int(len(buf)))
	if n <= 0 {
		return ""
	}
	return string(buf[:n])
}

func captureStart(bundleID string) error {
	cbid := C.CString(bundleID)
	defer C.free(unsafe.Pointer(cbid))

	rc := int(C.audio_capture_start(cbid))
	if rc == 0 {
		return nil
	}

	detail := lastError()
	if detail == "" {
		detail = fmt.Sprintf("capture start failed (code %d)", rc)
	}

	switch rc {
	case errUnsupported:
		return fmt.Errorf("%w: %s", ErrNotSupported, detail)
	case errContent:
		return fmt.Errorf("%w: %s", ErrPermissionDenied, detail)
	case errNoApp:
		return fmt.Errorf("%w: %s", ErrAppNotRunning, detail)
	case errNoDisplay, errAddOutput, errStart:
		return errors.New(detail)
	default:
		return errors.New(detail)
	}
}

func captureStop() {
	C.audio_capture_stop()
}

func captureRead(buf []float32) int {
	if len(buf) == 0 {
		return 0
	}
	return int(C.audio_capture_read(
		(*C.float)(unsafe.Pointer(&buf[0])),
		C.int(len(buf)),
	))
}
