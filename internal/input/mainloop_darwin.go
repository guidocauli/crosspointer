//go:build darwin

package input

/*
void cp_main_run(void);
void cp_main_stop(void);
*/
import "C"

import "runtime"

// The main goroutine stays on the main thread, where macOS delivers the
// requests for clipboard text promised to other programs.
func init() { runtime.LockOSThread() }

// RunWithMainLoop runs f while the main thread serves the macOS run loop. A
// program without a GUI toolkit calls it from main; it returns after f.
func RunWithMainLoop(f func()) {
	go func() {
		defer C.cp_main_stop()
		f()
	}()
	C.cp_main_run()
}
