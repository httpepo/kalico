package applicator

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
)

// KeepAwakeOnPower prevents system sleep while this process lives and the
// Mac is on AC power (caffeinate -s -w <pid>): launchd skips StartInterval
// runs that fall while the Mac sleeps. No-op off macOS.
func KeepAwakeOnPower() (release func()) {
	if runtime.GOOS != "darwin" {
		return func() {}
	}
	bin, err := exec.LookPath("caffeinate")
	if err != nil {
		bin = "/usr/bin/caffeinate"
	}
	cmd := exec.Command(bin, "-s", "-w", strconv.Itoa(os.Getpid()))
	if cmd.Start() != nil {
		return func() {}
	}
	return func() {
		cmd.Process.Kill()
		cmd.Wait()
	}
}

// keepAwake holds a macOS "no idle sleep" assertion (caffeinate -i) while
// an application is in progress, so a sleeping MacBook never interrupts a
// half-filled form, also on battery. The returned function releases it.
// Elsewhere it is a no-op.
func keepAwake() (release func()) { return KeepAwake() }

// KeepAwake holds caffeinate -i (30 minutes at most) until release is called.
func KeepAwake() (release func()) {
	if runtime.GOOS != "darwin" {
		return func() {}
	}
	bin, err := exec.LookPath("caffeinate")
	if err != nil {
		bin = "/usr/bin/caffeinate"
	}
	cmd := exec.Command(bin, "-i", "-t", "1800") // safety cap: 30 minutes
	if cmd.Start() != nil {
		return func() {}
	}
	return func() {
		cmd.Process.Kill()
		cmd.Wait()
	}
}
