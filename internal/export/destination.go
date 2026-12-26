package export

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const (
	mountTable = "/proc/self/mountinfo"
	// The fields of a mountinfo line: the mount point is the fifth, and
	// the filesystem type the first after the separator.
	mountPointField    = 4
	mountInfoSeparator = "-"
	rootMount          = "/"
	overlayFilesystem  = "overlay"
	// accessWrite and accessSearch are access(2)'s W_OK and X_OK.
	accessWrite  = 2
	accessSearch = 1

	notWritableProblem = "%s cannot be saved to: %s is not writable by composewright; give its user access to that folder, or choose another"
	notFolderProblem   = "%s cannot be saved to: %s is a file, not a folder"
	insideContainer    = "%s is inside composewright's own container, not on the Docker host: nothing mounts it. Mount the host folder into the container at the same path (-v %s:%s) and save again, or save under the data folder"
	inMemoryProblem    = "%s is kept in memory (%s at %s): files saved there are gone when composewright restarts. Choose a folder mounted from the host"
)

// memoryFilesystems keep their files in memory.
var memoryFilesystems = []string{"tmpfs", "ramfs"}

// mount is one mounted filesystem: where, and of which type.
type mount struct {
	point      string
	filesystem string
}

// readMounts lists what is mounted for this process; a variable so tests
// can describe a container.
var readMounts = func() []mount {
	content, err := os.ReadFile(mountTable)
	if err != nil {
		return nil
	}
	var mounts []mount
	scanner := bufio.NewScanner(bytes.NewReader(content))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		for index, field := range fields {
			if field == mountInfoSeparator && index+1 < len(fields) && len(fields) > mountPointField {
				mounts = append(mounts, mount{point: fields[mountPointField], filesystem: fields[index+1]})
				break
			}
		}
	}
	return mounts
}

// checkDestination refuses a folder a save would not survive in or cannot
// reach, before anything is written, and says what to do instead: a path
// below a file, a folder composewright may not write to, and, when
// composewright runs in a container, a path that only exists inside that
// container or in memory. Bind sources and save folders are paths on the
// Docker host; one that is not mounted into the container at the same
// path would otherwise be written into the container and never reach it.
func checkDestination(directory string) error {
	existing, err := nearestExisting(directory)
	if err != nil {
		return err
	}
	if info, err := os.Stat(existing); err == nil && !info.IsDir() {
		return fmt.Errorf(notFolderProblem, directory, existing)
	}
	covering, inContainer := coveringMount(existing, readMounts())
	if inContainer && covering.point == rootMount {
		host := filepath.Dir(directory)
		return fmt.Errorf(insideContainer, directory, host, host)
	}
	if inContainer && slices.Contains(memoryFilesystems, covering.filesystem) {
		return fmt.Errorf(inMemoryProblem, directory, covering.filesystem, covering.point)
	}
	if err := syscall.Access(existing, accessWrite|accessSearch); err != nil {
		return fmt.Errorf(notWritableProblem, directory, existing)
	}
	return nil
}

// nearestExisting is the deepest folder of directory's path that exists.
func nearestExisting(directory string) (string, error) {
	for current := filepath.Clean(directory); ; current = filepath.Dir(current) {
		_, err := os.Lstat(current)
		switch {
		case err == nil:
			return current, nil
		case !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR):
			return "", err
		case current == filepath.Dir(current):
			return current, nil
		}
	}
}

// coveringMount is the mount a path lies on, the deepest whose mount
// point holds it, and whether this process runs in a container: its root
// is an overlay, as an image's layers are.
func coveringMount(target string, mounts []mount) (mount, bool) {
	var covering mount
	inContainer := false
	for _, each := range mounts {
		if each.point == rootMount && each.filesystem == overlayFilesystem {
			inContainer = true
		}
		holds := each.point == rootMount || target == each.point || strings.HasPrefix(target, each.point+string(filepath.Separator))
		if holds && len(each.point) >= len(covering.point) {
			covering = each
		}
	}
	return covering, inContainer
}
