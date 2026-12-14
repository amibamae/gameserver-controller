package controllersetup

import (
	"io/fs"
	"testing"
)

// Group/world write, setuid, setgid, and sticky modes are refused whether
// they are given as Go mode bits or raw Unix bits.
func TestSetupR3UnsafeInstallModeTable(t *testing.T) {
	for mode, want := range map[fs.FileMode]bool{
		0o755: false, 0o750: false, 0o700: false, 0o644: false, 0o640: false, 0o600: false, 0o555: false, 0: false,
		fs.ModeDir | 0o750: false, fs.ModeSymlink | 0o644: false,
		0o775: true, 0o757: true, 0o777: true, 0o660: true, 0o646: true, 0o620: true, 0o602: true,
		fs.ModeSetuid | 0o755: true, fs.ModeSetgid | 0o750: true, fs.ModeSticky | 0o750: true,
		fs.ModeSetuid: true, fs.ModeSetgid: true, fs.ModeSticky: true,
		0o4755: true, 0o2750: true, 0o1750: true, 0o4000: true, 0o2000: true, 0o1000: true, 0o7000: true,
		fs.ModeDir | fs.ModeSetgid | 0o750: true, fs.ModeDir | 0o1750: true,
	} {
		if got := unsafeInstallMode(mode); got != want {
			t.Errorf("unsafeInstallMode(%v / %#o) = %t, want %t", mode, uint32(mode), got, want)
		}
	}
}
