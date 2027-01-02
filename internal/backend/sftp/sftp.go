package sftp

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"path"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/restic/restic/internal/backend"
	"github.com/restic/restic/internal/backend/layout"
	"github.com/restic/restic/internal/backend/limiter"
	"github.com/restic/restic/internal/backend/location"
	"github.com/restic/restic/internal/backend/util"
	"github.com/restic/restic/internal/debug"
	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/feature"
	"github.com/restic/restic/internal/terminal"

	"github.com/cenkalti/backoff/v4"
	"github.com/pkg/sftp"
	"golang.org/x/sync/errgroup"
)

// SFTP is a backend in a directory accessed via SFTP.
type SFTP struct {
	c *sftp.Client
	p string

	cmd    *exec.Cmd
	result <-chan error

	posixRename       bool
	chmodBeforeRemove atomic.Bool

	rs       reconnectState
	errorLog func(string, ...interface{})

	layout.Layout
	Config
	util.Modes
}

var _ backend.Backend = &SFTP{}

var errTooShort = fmt.Errorf("file is too short")

func NewFactory() location.Factory {
	return location.NewLimitedBackendFactory("sftp", ParseConfig, location.NoPassword, limiter.WrapBackendConstructor(Create), limiter.WrapBackendConstructor(Open))
}

func startClient(cfg Config, errorLog func(string, ...any)) (*SFTP, error) {
	program, args, err := buildSSHCommand(cfg)
	if err != nil {
		return nil, err
	}

	debug.Log("start client %v %v", program, args)
	// Connect to a remote host and request the sftp subsystem via the 'ssh'
	// command.  This assumes that passwordless login is correctly configured.
	cmd := exec.Command(program, args...)

	// prefix the errors with the program name
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, errors.Wrap(err, "cmd.StderrPipe")
	}

	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			errorLog("subprocess %v: %v\n", program, sc.Text())
		}
	}()

	// get stdin and stdout
	wr, err := cmd.StdinPipe()
	if err != nil {
		return nil, errors.Wrap(err, "cmd.StdinPipe")
	}
	rd, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.Wrap(err, "cmd.StdoutPipe")
	}

	bg, err := terminal.StartForeground(cmd)
	if err != nil {
		if errors.Is(err, exec.ErrDot) {
			return nil, errors.Errorf("cannot implicitly run relative executable %v found in current directory, use -o sftp.command=./<command> to override", cmd.Path)
		}
		return nil, err
	}

	// wait in a different goroutine
	ch := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		debug.Log("ssh command exited, err %v", err)
		// Closing the channel makes every receive after the first return
		// immediately, so the exit can be observed more than once.
		ch <- errors.Wrap(err, "ssh command exited")
		close(ch)
	}()

	// open the SFTP session
	client, err := sftp.NewClientPipe(rd, wr,
		// write multiple packets (32kb) in parallel per file
		// not strictly necessary as we use ReadFromWithConcurrency
		sftp.UseConcurrentWrites(true),
		// increase send buffer per file to 4MB
		sftp.MaxConcurrentRequestsPerFile(128))
	if err != nil {
		// Hand the terminal back and make sure the process is gone. A failed
		// reconnect is not fatal, so restic keeps running after this and
		// would otherwise collect one ssh process per attempt.
		_ = bg()
		_ = cmd.Process.Kill()
		return nil, errors.Errorf("unable to start the sftp session, error: %v", err)
	}

	err = bg()
	if err != nil {
		_ = client.Close()
		_ = cmd.Process.Kill()
		return nil, errors.Wrap(err, "bg")
	}

	_, posixRename := client.HasExtension("posix-rename@openssh.com")
	return &SFTP{
		c:           client,
		cmd:         cmd,
		result:      ch,
		posixRename: posixRename,
		Layout:      layout.NewDefaultLayout(cfg.Path, path.Join),
	}, nil
}

// Open opens an sftp backend as described by the config by running
// "ssh" with the appropriate arguments (or cfg.Command, if set).
func Open(_ context.Context, cfg Config, errorLog func(string, ...any)) (*SFTP, error) {
	debug.Log("open backend with config %#v", cfg)

	sftp, err := startClient(cfg, errorLog)
	if err != nil {
		debug.Log("unable to start program: %v", err)
		return nil, err
	}

	sftp.errorLog = errorLog
	return open(sftp, cfg)
}

func open(sftp *SFTP, cfg Config) (*SFTP, error) {
	fi, err := sftp.c.Stat(sftp.Layout.Filename(backend.Handle{Type: backend.ConfigFile}))
	m := util.DeriveModesFromFileInfo(fi, err)
	debug.Log("using (%03O file, %03O dir) permissions", m.File, m.Dir)

	sftp.Config = cfg
	sftp.p = cfg.Path
	sftp.Modes = m
	return sftp, nil
}

func (r *SFTP) mkdirAllDataSubdirs(ctx context.Context, c *sftp.Client, nconn uint) error {
	// Run multiple MkdirAll calls concurrently. These involve multiple
	// round-trips and we do a lot of them, so this whole operation can be slow
	// on high-latency links.
	g, _ := errgroup.WithContext(ctx)
	// Use errgroup's built-in semaphore, because r.sem is not initialized yet.
	g.SetLimit(int(nconn))

	for _, d := range r.Paths() {
		g.Go(func() error {
			// First try Mkdir, then chmod: for most directories in Paths
			// this is two round trips. pkg/sftp has no mkdir that sets a
			// mode. When the parent is missing, fall back to mkdirAll, which
			// adds a Stat and recurses, taking several more round trips.
			if err := c.Mkdir(d); err == nil {
				return errors.Wrapf(c.Chmod(d, r.Modes.Dir), "Chmod %v", d)
			}
			return errors.Wrapf(r.mkdirAll(c, d, r.Modes.Dir), "MkdirAll %v", d)
		})
	}

	return g.Wait()
}

// mkdirAll creates dir and any missing parent directories with the given mode.
// (*sftp.Client).MkdirAll does not accept a mode, so directories would
// otherwise inherit the SFTP server's umask.
func (r *SFTP) mkdirAll(c *sftp.Client, dir string, mode os.FileMode) error {
	// If dir already exists, leave it and its mode untouched.
	if fi, err := c.Stat(dir); err == nil {
		if fi.IsDir() {
			return nil
		}
		return &os.PathError{Op: "mkdir", Path: dir, Err: syscall.ENOTDIR}
	}

	// Create the parent directory first, then dir itself.
	if parent := path.Dir(dir); parent != dir && parent != "." {
		if err := r.mkdirAll(c, parent, mode); err != nil {
			return err
		}
	}

	if err := c.Mkdir(dir); err != nil {
		// Ignore the error if another connection created dir concurrently.
		if fi, statErr := c.Lstat(dir); statErr == nil && fi.IsDir() {
			return nil
		}
		return err
	}

	return c.Chmod(dir, mode)
}

// IsNotExist returns true if the error is caused by a not existing file.
func (r *SFTP) IsNotExist(err error) bool {
	return errors.Is(err, os.ErrNotExist)
}

func (r *SFTP) IsPermanentError(err error) bool {
	return r.IsNotExist(err) || errors.Is(err, errTooShort) || errors.Is(err, os.ErrPermission)
}

func buildSSHCommand(cfg Config) (cmd string, args []string, err error) {
	if cfg.Command != "" {
		args, err := backend.SplitShellStrings(cfg.Command)
		if err != nil {
			return "", nil, err
		}
		if cfg.Args != "" {
			return "", nil, errors.New("cannot specify both sftp.command and sftp.args options")
		}

		return args[0], args[1:], nil
	}

	cmd = "ssh"

	host, port := cfg.Host, cfg.Port

	args = []string{host}
	if port != "" {
		args = append(args, "-p", port)
	}
	if cfg.User != "" {
		args = append(args, "-l", cfg.User)
	}
	if cfg.ServerAliveInterval > 0 {
		args = append(args, "-o", fmt.Sprintf("ServerAliveInterval=%d", cfg.ServerAliveInterval))
	}
	if cfg.ServerAliveCountMax > 0 {
		args = append(args, "-o", fmt.Sprintf("ServerAliveCountMax=%d", cfg.ServerAliveCountMax))
	}

	if cfg.Args != "" {
		a, err := backend.SplitShellStrings(cfg.Args)
		if err != nil {
			return "", nil, err
		}

		args = append(args, a...)
	}

	args = append(args, "-s", "sftp")
	return cmd, args, nil
}

// Create creates an sftp backend as described by the config by running "ssh"
// with the appropriate arguments (or cfg.Command, if set).
func Create(ctx context.Context, cfg Config, errorLog func(string, ...any)) (*SFTP, error) {
	sftp, err := startClient(cfg, errorLog)
	if err != nil {
		debug.Log("unable to start program: %v", err)
		return nil, err
	}

	sftp.errorLog = errorLog
	sftp.Modes = util.DefaultModes

	// test if config file already exists
	_, err = sftp.c.Lstat(sftp.Layout.Filename(backend.Handle{Type: backend.ConfigFile}))
	if err == nil {
		return nil, errors.New("config file already exists")
	}

	// create paths for data and refs
	if err = sftp.mkdirAllDataSubdirs(ctx, sftp.c, cfg.Connections); err != nil {
		return nil, err
	}

	// repurpose existing connection
	return open(sftp, cfg)
}

func (r *SFTP) Properties() backend.Properties {
	r.rs.mu.Lock()
	posixRename := r.posixRename
	r.rs.mu.Unlock()
	return backend.Properties{
		Connections:      r.Config.Connections,
		HasAtomicReplace: posixRename,
	}
}

// Hasher may return a hash function for calculating a content hash for the backend
func (r *SFTP) Hasher() hash.Hash {
	return nil
}

// tempSuffix generates a random string suffix that should be sufficiently long
// to avoid accidental conflicts
func tempSuffix() string {
	var nonce [16]byte
	_, err := rand.Read(nonce[:])
	if err != nil {
		panic(err)
	}
	return hex.EncodeToString(nonce[:])
}

func setFileReadonly(client *sftp.Client, path string, mode os.FileMode) error {
	// clear owner/group/other write bits
	readonlyMode := mode &^ 0o222
	err := client.Chmod(path, readonlyMode)

	// if the operation is not supported in the sftp server we ignore it.
	if errors.Is(err, sftp.ErrSSHFxOpUnsupported) {
		return nil
	}
	return err
}

// Save stores data in the backend at the handle.
func (r *SFTP) Save(_ context.Context, h backend.Handle, rd backend.RewindReader) (err error) {
	c, posixRename, err := r.ensureConnection()
	if err != nil {
		return err
	}
	defer func() { r.disconnect(c, err) }()

	filename := r.Filename(h)
	tmpFilename := filename + "-restic-temp-" + tempSuffix()
	dirname := r.Dirname(h)

	// create new file
	f, err := c.OpenFile(tmpFilename, os.O_CREATE|os.O_EXCL|os.O_WRONLY)

	if r.IsNotExist(err) {
		// error is caused by a missing directory, try to create it
		mkdirErr := r.mkdirAll(c, r.Dirname(h), r.Modes.Dir)
		if mkdirErr != nil {
			debug.Log("error creating dir %v: %v", r.Dirname(h), mkdirErr)
		} else {
			// try again
			f, err = c.OpenFile(tmpFilename, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
		}
	}

	if err != nil {
		return errors.Wrapf(err, "OpenFile %v", tmpFilename)
	}

	// pkg/sftp doesn't allow creating with a mode.
	// Chmod while the file is still empty.
	if err == nil {
		err = f.Chmod(r.Modes.File)
		if err != nil {
			_ = f.Close()
			return errors.Wrapf(err, "Chmod %v", tmpFilename)
		}
	}

	defer func() {
		if err == nil {
			return
		}

		// Try not to leave a partial file behind.
		rmErr := c.Remove(f.Name())
		if rmErr != nil {
			debug.Log("sftp: failed to remove broken file %v: %v",
				f.Name(), rmErr)
		}
	}()

	// save data, make sure to use the optimized sftp upload method
	wbytes, err := f.ReadFromWithConcurrency(rd, 0)
	if err != nil {
		_ = f.Close()
		err = r.checkNoSpace(c, dirname, rd.Length(), err)
		return errors.Wrapf(err, "Write %v", tmpFilename)
	}

	// sanity check
	if wbytes != rd.Length() {
		_ = f.Close()
		return errors.Errorf("Write %v: wrote %d bytes instead of the expected %d bytes", tmpFilename, wbytes, rd.Length())
	}
	err = f.Close()
	if err != nil {
		return errors.Wrapf(err, "Close %v", tmpFilename)
	}

	// Prefer POSIX atomic rename if available.
	if posixRename {
		err = c.PosixRename(tmpFilename, filename)
	} else {
		err = c.Rename(tmpFilename, filename)
	}
	if err != nil {
		return errors.Wrapf(err, "Rename %v", tmpFilename)
	}
	err = setFileReadonly(c, filename, r.Modes.File)
	return errors.Wrapf(err, "setFileReadonly %v", filename)
}

// checkNoSpace checks if err was likely caused by lack of available space
// on the remote, and if so, makes it permanent.
func (r *SFTP) checkNoSpace(c *sftp.Client, dir string, size int64, origErr error) error {
	// The SFTP protocol has a message for ENOSPC,
	// but pkg/sftp doesn't export it and OpenSSH's sftp-server
	// sends FX_FAILURE instead.

	e, ok := origErr.(*sftp.StatusError)
	_, hasExt := c.HasExtension("statvfs@openssh.com")
	if !ok || e.FxCode() != sftp.ErrSSHFxFailure || !hasExt {
		return origErr
	}

	fsinfo, err := c.StatVFS(dir)
	if err != nil {
		debug.Log("sftp: StatVFS returned %v", err)
		return origErr
	}
	if fsinfo.Favail == 0 || fsinfo.Frsize*fsinfo.Bavail < uint64(size) {
		err := errors.New("sftp: no space left on device")
		return backoff.Permanent(err)
	}
	return origErr
}

// Load runs fn with a reader that yields the contents of the file at h at the
// given offset.
func (r *SFTP) Load(ctx context.Context, h backend.Handle, length int, offset int64, fn func(rd io.Reader) error) error {
	c, _, err := r.ensureConnection()
	if err != nil {
		return err
	}

	err = util.DefaultLoad(ctx, h, length, offset, r.openReaderWith(c), func(rd io.Reader) error {
		if length == 0 || !feature.Flag.Enabled(feature.BackendErrorRedesign) {
			return fn(rd)
		}

		// there is no direct way to efficiently check whether the file is too short
		// rd is already a LimitedReader which can be used to track the number of bytes read
		err := fn(rd)

		// check the underlying reader to be agnostic to however fn() handles the returned error
		_, rderr := rd.Read([]byte{0})
		if rderr == io.EOF && rd.(*util.LimitedReadCloser).N != 0 {
			// file is too short
			return fmt.Errorf("%w: %v", errTooShort, err)
		}

		return err
	})
	r.disconnect(c, err)
	return err
}

func (r *SFTP) openReaderWith(c *sftp.Client) func(ctx context.Context, h backend.Handle, length int, offset int64) (io.ReadCloser, error) {
	return func(_ context.Context, h backend.Handle, length int, offset int64) (io.ReadCloser, error) {
		f, err := c.Open(r.Filename(h))
		if err != nil {
			return nil, errors.Wrapf(err, "Open %v", r.Filename(h))
		}

		if offset > 0 {
			_, err = f.Seek(offset, 0)
			if err != nil {
				_ = f.Close()
				return nil, errors.Wrapf(err, "Seek %v", r.Filename(h))
			}
		}

		if length > 0 {
			// unlimited reads usually use io.Copy which needs WriteTo support at the underlying reader
			// limited reads are usually combined with io.ReadFull which reads all required bytes into a buffer in one go
			return util.LimitReadCloser(f, int64(length)), nil
		}

		return f, nil
	}
}

// Stat returns information about a blob.
func (r *SFTP) Stat(_ context.Context, h backend.Handle) (backend.FileInfo, error) {
	c, _, err := r.ensureConnection()
	if err != nil {
		return backend.FileInfo{}, err
	}

	fi, err := c.Lstat(r.Filename(h))
	if err != nil {
		r.disconnect(c, err)
		return backend.FileInfo{}, errors.Wrapf(err, "Lstat %v", r.Filename(h))
	}

	return backend.FileInfo{Size: fi.Size(), Name: h.Name}, nil
}

// Remove removes the content stored at name.
func (r *SFTP) Remove(_ context.Context, h backend.Handle) (err error) {
	c, _, err := r.ensureConnection()
	if err != nil {
		return err
	}
	defer func() { r.disconnect(c, err) }()

	path := r.Filename(h)

	if r.chmodBeforeRemove.Load() {
		return r.removeWithChmod(c, path)
	}

	// optimistically try to remove the file
	err = c.Remove(path)
	if err == nil {
		return nil
	}
	if !errors.Is(err, os.ErrPermission) {
		return errors.Wrapf(err, "Remove %v", path)
	}

	// fallback to chmod + remove
	// this is necessary on Windows where read-only files cannot be deleted without chmod.
	err = r.removeWithChmod(c, path)
	if err != nil {
		return err
	}
	r.chmodBeforeRemove.Store(true)
	return nil
}

func (r *SFTP) removeWithChmod(c *sftp.Client, path string) error {
	err := c.Chmod(path, r.Modes.File)
	if err != nil {
		return errors.Wrapf(err, "Chmod %v", path)
	}

	return errors.Wrapf(c.Remove(path), "Remove %v", path)
}

// List runs fn for each file in the backend which has the type t. When an
// error occurs (or fn returns an error), List stops and returns it.
func (r *SFTP) List(ctx context.Context, t backend.FileType, fn func(backend.FileInfo) error) error {
	c, _, err := r.ensureConnection()
	if err != nil {
		return err
	}

	basedir, subdirs := r.Basedir(t)
	walker := c.Walk(basedir)
	for {
		ok := walker.Step()
		if !ok {
			break
		}

		if walkErr := walker.Err(); walkErr != nil {
			if r.IsNotExist(walkErr) {
				debug.Log("ignoring non-existing directory")
				return nil
			}
			r.disconnect(c, walkErr)
			return errors.Wrapf(walkErr, "Walk %v", basedir)
		}

		if walker.Path() == basedir {
			continue
		}

		if walker.Stat().IsDir() && !subdirs {
			walker.SkipDir()
			continue
		}

		fi := walker.Stat()
		if !fi.Mode().IsRegular() {
			continue
		}

		debug.Log("send %v\n", path.Base(walker.Path()))

		rfi := backend.FileInfo{
			Name: path.Base(walker.Path()),
			Size: fi.Size(),
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		err := fn(rfi)
		if err != nil {
			return err
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}
	}

	return ctx.Err()
}

var closeTimeout = 2 * time.Second

// Close closes the sftp connection and terminates the underlying command.
func (r *SFTP) Close() error {
	if r == nil {
		return nil
	}

	// Take the connection away under the lock so that a concurrent disconnect
	// does not tear down the same client a second time.
	r.rs.mu.Lock()
	r.rs.closed = true
	c, cmd, result := r.c, r.cmd, r.result
	r.c, r.cmd, r.result = nil, nil, nil
	r.rs.mu.Unlock()

	if c == nil {
		return nil
	}

	err := errors.Wrap(c.Close(), "Close")
	debug.Log("Close returned error %v", err)

	// wait for closeTimeout before killing the process
	select {
	case err := <-result:
		return err
	case <-time.After(closeTimeout):
	}

	if cmd != nil {
		if err := cmd.Process.Kill(); err != nil {
			return err
		}
	}

	//nolint:staticcheck // get the error, but ignore it
	_ = <-result
	return nil
}

func (r *SFTP) deleteRecursive(ctx context.Context, c *sftp.Client, name string) error {
	entries, err := c.ReadDir(name)
	if err != nil {
		return errors.Wrapf(err, "ReadDir %v", name)
	}

	for _, fi := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		itemName := path.Join(name, fi.Name())
		if fi.IsDir() {
			err := r.deleteRecursive(ctx, c, itemName)
			if err != nil {
				return err
			}

			err = c.RemoveDirectory(itemName)
			if err != nil {
				return errors.Wrapf(err, "RemoveDirectory %v", itemName)
			}

			continue
		}

		err := c.Remove(itemName)
		if err != nil {
			return errors.Wrapf(err, "Remove %v", itemName)
		}
	}

	return nil
}

// Delete removes all data in the backend.
func (r *SFTP) Delete(ctx context.Context) error {
	c, _, err := r.ensureConnection()
	if err != nil {
		return err
	}
	err = r.deleteRecursive(ctx, c, r.p)
	r.disconnect(c, err)
	return err
}

// Warmup not implemented
func (r *SFTP) Warmup(_ context.Context, _ []backend.Handle) ([]backend.Handle, error) {
	return []backend.Handle{}, nil
}
func (r *SFTP) WarmupWait(_ context.Context, _ []backend.Handle) error { return nil }
