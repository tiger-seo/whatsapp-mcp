package privateprobe

import "golang.org/x/sys/unix"

func probeRenameNoReplace(root int, from, to string) error {
	return unix.RenameatxNp(root, from, root, to, unix.RENAME_EXCL)
}
