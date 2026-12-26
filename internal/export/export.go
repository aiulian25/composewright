// Package export writes a stored project to disk: a plain folder, or the
// template layout Arcane watches (data/templates/<name>/).
package export

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/aiulian25/composewright/internal/atomicfile"
	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/ir"
)

const (
	arcanePrefix = "arcane:"
	fileMode     = 0o600
	dirMode      = 0o700

	ComposeName    = "compose.yaml"
	EnvName        = ".env"
	EnvExampleName = ".env.example"
	DeployName     = "DEPLOY.md"

	// privateUmask makes every file Shell creates readable by its owner
	// alone until its chmod; currentFolder is where a top-level file sits.
	privateUmask  = 0o077
	currentFolder = "."
	// backupMarker names the link that keeps a replaced file until the
	// whole bundle is in.
	backupMarker = ".replaced-"
)

// unsupportedErrors are how a filesystem says it lacks an operation.
var unsupportedErrors = []syscall.Errno{syscall.EPERM, syscall.ENOTSUP, syscall.EOPNOTSUPP, syscall.ENOSYS, syscall.ENOLCK}

var ErrExists = errors.New("file exists; pass --overwrite to replace it")

// ErrPartial is a save that failed and could not put every earlier file
// back: the folder holds part of it, as the error says.
var ErrPartial = errors.New("the folder holds part of this save")

// Bundle is what an export writes. Env carries secrets in plain text;
// EnvExample carries none. Secrets are the secrets passed as files and
// Config the repository's files the services mount, each by its path
// beside compose.yaml, such as secrets/postgres_password or
// config/nginx.conf.
type Bundle struct {
	Project    string
	Compose    []byte
	Env        []byte
	EnvExample []byte
	Deploy     []byte
	Secrets    map[string][]byte
	Config     map[string][]byte
}

// Check refuses a bundle whose secret or config files would not land in
// their own folders: one named as compose.yaml, .env or DEPLOY.md, or as a
// file of the other kind, would replace what the person reviewed.
func (bundle Bundle) Check() error {
	for name := range bundle.Secrets {
		if !ir.IsSecretPath(name) {
			return fmt.Errorf("secret file %q must be a file of its own directly under %s/", name, ir.SecretsDirectory)
		}
	}
	for name := range bundle.Config {
		if !ir.IsConfigPath(name) {
			return fmt.Errorf("bundled file %q must be a file of its own directly under %s/", name, ir.ConfigDirectory)
		}
	}
	return nil
}

// file is one file an export writes, with its mode.
type file struct {
	content []byte
	mode    fs.FileMode
}

type Written struct {
	Directory      string   `json:"directory"`
	Files          []string `json:"files"`
	ContainsSecret bool     `json:"contains_secrets"`
}

// Write exports to target: "arcane:DIR" writes an Arcane template without
// secrets into DIR/<project>/; any other value is a folder for compose.yaml,
// .env (0600), DEPLOY.md and the secret files (0600, in a 0700 folder). The
// config files go to both, readable by the container's user (0644). An
// empty target uses profile.storage.save_dir.
func Write(target string, profile config.Profile, bundle Bundle, overwrite bool) (Written, error) {
	directory, files, secrets, err := destinationFiles(target, profile, bundle)
	if err != nil {
		return Written{}, err
	}
	return write(directory, files, overwrite, secrets)
}

// destinationFiles are the folder a target names and the files a save puts
// there, and whether they hold secrets: an Arcane template gets none.
func destinationFiles(target string, profile config.Profile, bundle Bundle) (directory string, files map[string]file, secrets bool, err error) {
	if err := bundle.Check(); err != nil {
		return "", nil, false, err
	}
	if templates, isArcane := strings.CutPrefix(target, arcanePrefix); isArcane {
		files = map[string]file{ComposeName: {bundle.Compose, fileMode}, EnvExampleName: {bundle.EnvExample, fileMode}}
		withMode(files, bundle.Config, ir.ConfigFileMode)
		return filepath.Join(templates, bundle.Project), files, false, nil
	}
	if directory, err = folder(target, profile, bundle.Project); err != nil {
		return "", nil, false, err
	}
	files = map[string]file{ComposeName: {bundle.Compose, fileMode}, EnvName: {bundle.Env, fileMode}, DeployName: {bundle.Deploy, fileMode}}
	withMode(files, bundle.Secrets, fileMode)
	withMode(files, bundle.Config, ir.ConfigFileMode)
	return directory, files, true, nil
}

// Preview is what a save to a target would do, found without writing
// anything: the folder, every file by its path in it, the ones already
// there, and why the folder cannot be saved to, if it cannot.
type Preview struct {
	Directory string
	Files     []string
	// Existing are the files of Files the folder already holds: a save
	// asks before it replaces them.
	Existing []string
	// Problem says why the folder cannot be saved to; nil when it can.
	Problem error
}

// Look previews a save of bundle to target.
func Look(target string, profile config.Profile, bundle Bundle) (Preview, error) {
	directory, files, _, err := destinationFiles(target, profile, bundle)
	if err != nil {
		return Preview{}, err
	}
	preview := Preview{Directory: directory, Files: slices.Sorted(maps.Keys(files)), Problem: checkDestination(directory)}
	for _, name := range preview.Files {
		if _, err := os.Lstat(filepath.Join(directory, filepath.FromSlash(name))); err == nil {
			preview.Existing = append(preview.Existing, name)
		}
	}
	return preview, nil
}

// withMode adds contents to files, each with mode.
func withMode(files map[string]file, contents map[string][]byte, mode fs.FileMode) {
	for name, content := range contents {
		files[name] = file{content: content, mode: mode}
	}
}

// Shell is the bundle as commands that write compose.yaml, .env, DEPLOY.md,
// each secret file and each config file with the modes Write gives them.
// Every content and path is one single-quoted printf argument, so the shell
// reads it as data whatever it holds, and each file holds its content
// exactly: no newline ends up in a password. The umask keeps every file
// private from the moment it is created. A bundle that fails Check is
// refused.
func Shell(bundle Bundle) ([]byte, error) {
	if err := bundle.Check(); err != nil {
		return nil, err
	}
	var script strings.Builder
	fmt.Fprintf(&script, "umask %03o\n", privateUmask)
	files := map[string]file{ComposeName: {bundle.Compose, fileMode}, EnvName: {bundle.Env, fileMode}, DeployName: {bundle.Deploy, fileMode}}
	withMode(files, bundle.Secrets, fileMode)
	withMode(files, bundle.Config, ir.ConfigFileMode)
	paths := slices.Sorted(maps.Keys(files))
	for _, folder := range slices.Compact(directoriesOf(paths)) {
		if folder != currentFolder {
			fmt.Fprintf(&script, "mkdir -p -m %o %s\n", dirMode, shellQuoted(folder))
		}
	}
	for _, name := range paths {
		quotedName := shellQuoted(name)
		fmt.Fprintf(&script, "%s > %s\nchmod %o %s\n", shellWrite(files[name].content), quotedName, files[name].mode, quotedName)
	}
	return []byte(script.String()), nil
}

// shellWrite is the command that prints content exactly. A shell word
// cannot hold a NUL byte, so content with one goes through base64.
func shellWrite(content []byte) string {
	if bytes.IndexByte(content, 0) < 0 {
		return "printf '%s' " + shellQuoted(string(content))
	}
	return "printf '%s' " + shellQuoted(base64.StdEncoding.EncodeToString(content)) + " | base64 -d"
}

// DeployCommand is the command that starts the stack saved in directory,
// the folder quoted so the shell reads it literally.
func DeployCommand(directory string) string {
	return "cd " + shellQuoted(directory) + " && docker compose up -d"
}

func directoriesOf(paths []string) []string {
	folders := make([]string, 0, len(paths))
	for _, name := range paths {
		folders = append(folders, path.Dir(name))
	}
	return folders
}

// shellQuoted is value in single quotes, each quote in it closed, escaped
// and reopened, so the shell reads it literally.
func shellQuoted(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func folder(target string, profile config.Profile, project string) (string, error) {
	if target != "" {
		return target, nil
	}
	saveDir := profile.Storage.SaveDir
	if strings.Contains(saveDir, config.LayoutBase) && profile.Storage.BasePath == "" {
		return "", errors.New("no destination: pass --to DIR, or set profile.storage.base_path for the default save folder")
	}
	return strings.NewReplacer(config.LayoutBase, profile.Storage.BasePath, config.LayoutProject, project).Replace(saveDir), nil
}

// write writes files inside directory, the folder the person chose, opened
// once as a root: every folder and file below it resolves inside it, so a
// symbolic link there can never lead a file elsewhere. The chosen folder may
// itself be a link or a mount.
func write(directory string, files map[string]file, overwrite, secrets bool) (Written, error) {
	if err := checkDestination(directory); err != nil {
		return Written{}, err
	}
	if err := os.MkdirAll(directory, dirMode); err != nil {
		return Written{}, err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return Written{}, err
	}
	defer root.Close()
	names := []string{ComposeName, EnvName, EnvExampleName, DeployName}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	names = slices.DeleteFunc(names, func(name string) bool {
		_, present := files[name]
		return !present
	})
	written := Written{Directory: directory, ContainsSecret: secrets}
	if err := refuseEscapes(root, names); err != nil {
		return written, err
	}
	if !overwrite {
		if err := refuseExisting(root, names); err != nil {
			return written, err
		}
	}
	unlock, err := lockFolder(root)
	if err != nil {
		return written, err
	}
	defer unlock()
	staged, made, err := stage(root, names, files)
	if err == nil {
		err = commit(root, names, staged, overwrite)
	}
	cleanupErr := removeStaged(root, staged)
	if err != nil {
		cleanupErr = errors.Join(cleanupErr, removeMade(root, made))
	}
	if err != nil || cleanupErr != nil {
		return written, errors.Join(err, cleanupErr)
	}
	for _, name := range names {
		written.Files = append(written.Files, filepath.Join(directory, filepath.FromSlash(name)))
	}
	return written, nil
}

// placed is a file a commit put in place, with the hard link that keeps
// the one it replaced, if any, until the whole bundle is in.
type placed struct {
	name   string
	backup string
}

// lockFolder holds the destination for one save at a time, so two saves
// to one folder never interleave their files. A filesystem that cannot lock,
// as some network mounts cannot, is saved to without one.
func lockFolder(root *os.Root) (func(), error) {
	folder, err := root.Open(currentFolder)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(folder.Fd()), syscall.LOCK_EX) //nolint:gosec // G115: a file descriptor fits an int
	if err != nil && !unsupported(err) {
		return nil, errors.Join(err, folder.Close())
	}
	return func() { _ = folder.Close() }, nil
}

// unsupported reports whether err says the filesystem lacks an operation,
// such as hard links on exFAT or locks on some network mounts, rather than
// that the operation failed.
func unsupported(err error) bool {
	return slices.ContainsFunc(unsupportedErrors, func(target syscall.Errno) bool { return errors.Is(err, target) })
}

// stage writes every file of the bundle in full beside where it goes,
// before any is put in place, so a full disk or a folder that cannot be
// made fails the save with the destination unchanged. made are the folders
// it had to create, outermost first.
func stage(root *os.Root, names []string, files map[string]file) (staged map[string]string, made []string, err error) {
	staged = map[string]string{}
	for _, name := range names {
		made = append(made, missingFolders(root, path.Dir(name))...)
		if err := root.MkdirAll(path.Dir(name), dirMode); err != nil {
			return staged, made, err
		}
		temporaryName, err := atomicfile.StageIn(root, name, files[name].content, files[name].mode)
		if err != nil {
			return staged, made, err
		}
		staged[name] = temporaryName
	}
	return staged, made, nil
}

// missingFolders are the folders on the way to folder that do not exist
// yet, outermost first.
func missingFolders(root *os.Root, folder string) []string {
	var missing []string
	prefix := ""
	for part := range strings.SplitSeq(folder, "/") {
		prefix = path.Join(prefix, part)
		if _, err := root.Lstat(prefix); errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, prefix)
		}
	}
	return missing
}

// removeMade removes the folders a failed save created, innermost first; one
// that something else has since written into stays.
func removeMade(root *os.Root, made []string) error {
	var err error
	for _, folder := range slices.Backward(made) {
		removeErr := root.Remove(folder)
		if removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) && !errors.Is(removeErr, syscall.ENOTEMPTY) {
			err = errors.Join(err, removeErr)
		}
	}
	return err
}

// commit puts every staged file in place, or none: a file that appeared
// since the check is never replaced without overwrite, and when one cannot
// be placed every file put in before it is put back as it was.
func commit(root *os.Root, names []string, staged map[string]string, overwrite bool) error {
	done := make([]placed, 0, len(names))
	for _, name := range names {
		backup, err := place(root, name, staged[name], overwrite)
		if err != nil {
			if rollbackErr := rollback(root, done); rollbackErr != nil {
				return fmt.Errorf("%w: %w; putting the earlier files back: %w", ErrPartial, err, rollbackErr)
			}
			return fmt.Errorf("nothing in the folder was changed: %w", err)
		}
		done = append(done, placed{name: name, backup: backup})
	}
	var cleanupErr error
	for _, file := range done {
		if file.backup != "" {
			cleanupErr = errors.Join(cleanupErr, root.Remove(file.backup))
		}
		cleanupErr = errors.Join(cleanupErr, atomicfile.SyncIn(root, file.name))
	}
	return cleanupErr
}

// place puts one staged file at name and returns the name its predecessor
// is kept under, if it had one.
func place(root *os.Root, name, temporaryName string, overwrite bool) (string, error) {
	if !overwrite {
		return "", placeNew(root, name, temporaryName)
	}
	backup, err := setAside(root, name)
	if err != nil {
		return "", err
	}
	if err := root.Rename(temporaryName, name); err != nil {
		return "", errors.Join(err, rollback(root, []placed{{name: name, backup: backup}}))
	}
	return backup, nil
}

// placeNew links the staged file at name, which fails rather than replace
// a file. Where the filesystem has no links it checks and renames instead.
func placeNew(root *os.Root, name, temporaryName string) error {
	err := root.Link(temporaryName, name)
	if err != nil && unsupported(err) {
		if _, statErr := root.Lstat(name); !errors.Is(statErr, fs.ErrNotExist) {
			return fmt.Errorf("%s: %w", name, ErrExists)
		}
		return root.Rename(temporaryName, name)
	}
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s: %w", name, ErrExists)
	}
	return err
}

// setAside keeps what is at name under a backup name until the whole
// bundle is in, and returns that name; nothing there needs none. A file is
// kept by a hard link, so name is never missing; a symbolic link, or a file
// where links are unsupported, is moved. A folder is never replaced.
func setAside(root *os.Root, name string) (string, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s is a folder, not a file", name)
	}
	backup := name + backupMarker + rand.Text()
	if info.Mode().IsRegular() && root.Link(name, backup) == nil {
		return backup, nil
	}
	return backup, root.Rename(name, backup)
}

// rollback puts back, newest first, what a failed commit replaced, and
// removes what it added.
func rollback(root *os.Root, done []placed) error {
	var err error
	for _, file := range slices.Backward(done) {
		if file.backup != "" {
			err = errors.Join(err, root.Rename(file.backup, file.name))
			continue
		}
		if removeErr := root.Remove(file.name); !errors.Is(removeErr, fs.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}
	return err
}

// removeStaged removes the temporary files a save leaves: a link put them
// in place, or the save failed before they were.
func removeStaged(root *os.Root, staged map[string]string) error {
	var err error
	for _, temporaryName := range staged {
		if removeErr := root.Remove(temporaryName); !errors.Is(removeErr, fs.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}
	return err
}

// refuseEscapes checks, before anything is written, that every folder on
// the way to each file either does not exist yet or resolves inside root: a
// symbolic link there, dangling or leading out, refuses the export, which
// leaves the folder as it was.
func refuseEscapes(root *os.Root, names []string) error {
	for _, name := range names {
		folder := ""
		for part := range strings.SplitSeq(path.Dir(name), "/") {
			folder = path.Join(folder, part)
			info, err := root.Lstat(folder)
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			if err != nil {
				return fmt.Errorf("%s: %w", folder, err)
			}
			if info.Mode()&fs.ModeSymlink == 0 {
				continue
			}
			if _, err := root.Stat(folder); err != nil {
				return fmt.Errorf("%s is a link that leads outside %s: %w", folder, root.Name(), err)
			}
		}
	}
	return nil
}

// refuseExisting checks every file an export would write before it writes
// any, so a refused export leaves the folder as it was.
func refuseExisting(root *os.Root, names []string) error {
	for _, name := range names {
		_, err := root.Lstat(name)
		if err == nil {
			return fmt.Errorf("%s: %w", name, ErrExists)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
