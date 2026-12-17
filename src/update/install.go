package update

import (
	"fmt"
	"io"
	"os"
)

// InstallBinary stages src next to exe and swaps it in atomically.
//
// The download lives in DownloadDir() (/tmp on unix, %TEMP% on windows) which is
// usually a different filesystem from the install directory, and rename(2)
// cannot cross devices. So the bytes are copied to exe+".new" first, then
// ReplaceExecutable performs the same-directory rename dance.
func InstallBinary(exe, src string) error {
	staged := exe + ".new"
	if err := copyExecutable(src, staged); err != nil {
		return fmt.Errorf("stage new binary: %w", err)
	}
	if err := ReplaceExecutable(exe, staged); err != nil {
		_ = os.Remove(staged)
		return err
	}
	return nil
}

// copyExecutable copies src to dst with mode 0755 and flushes it, so a power
// loss right after the rename cannot leave a truncated binary in place.
func copyExecutable(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dst)
		return err
	}
	if err := os.Chmod(dst, 0o755); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}
