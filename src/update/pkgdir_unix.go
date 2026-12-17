//go:build unix

package update

import "os"

// tempBase is /tmp on purpose: update packages must not land next to the
// binary (that is /root when a root-run build lives there) and must not depend
// on TMPDIR, which a systemd unit may leave unset or point elsewhere.
func tempBase() string {
	if st, err := os.Stat("/tmp"); err == nil && st.IsDir() {
		return "/tmp"
	}
	return os.TempDir()
}
