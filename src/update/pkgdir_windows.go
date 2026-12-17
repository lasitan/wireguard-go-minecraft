//go:build windows

package update

import "os"

// tempBase keeps packages out of the install directory (%ProgramFiles%\...),
// which is often not writable for the updater and would pollute the app folder.
func tempBase() string {
	return os.TempDir()
}
