//go:build dot && linux

package pryon

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// Root is where the Fire OS partition is mounted for the helper. /tmp is RAM on the Dot, so the mounts go with a
// reboot and are made again on the first start after it.
const Root = "/tmp/techo5-fireos"

// partitions are the Dot's two Fire OS system slots. Either one carries the engine; the first that has the model is
// used.
var partitions = []string{"/dev/mmcblk0p13", "/dev/mmcblk0p14"}

var (
	prepared    sync.Mutex
	preparedErr error
	preparedOK  bool
	availOnce   sync.Once
	available   bool
)

// Available is whether the word can be offered: the helper is installed and a Fire OS partition with the model is
// there. Asked once; the answer does not change while the daemon runs.
func Available() bool {
	availOnce.Do(func() {
		err := prepare()
		available = err == nil
		if err != nil {
			slog.Info("Amazon's wake word engine is not available", "err", err)
		}
	})
	return available
}

// helperPath is where the helper is: on PATH, else next to the daemon.
func helperPath() string {
	if path, err := exec.LookPath(Helper); err == nil {
		return path
	}
	if exe, err := os.Executable(); err == nil {
		path := filepath.Join(filepath.Dir(exe), Helper)
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return ""
}

// mounted is whether something is mounted at path.
func mounted(path string) bool {
	raw, err := os.ReadFile("/proc/self/mounts")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[1] == path {
			return true
		}
	}
	return false
}

// prepare mounts what the helper needs and puts the helper in it. Safe to call again: what is already mounted is
// left alone, and the helper is copied afresh, so an updated one is the one that runs.
func prepare() error {
	prepared.Lock()
	defer prepared.Unlock()
	if preparedOK {
		return copyHelper()
	}
	if helperPath() == "" {
		return fmt.Errorf("%s: not installed", Helper)
	}
	if err := mountSystem(); err != nil {
		return err
	}
	inner := []struct {
		at, src, fstype string
		flags           uintptr
		data            string
	}{
		{"data", "tmpfs", "tmpfs", syscall.MS_NOSUID | syscall.MS_NODEV, "size=8m,mode=0755"},
		{"proc", "proc", "proc", syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC, ""},
		{"dev", "/dev", "", syscall.MS_BIND, ""},
		// The engine reads the CPU's features from /sys; without it the model's runtime will not start.
		{"sys", "/sys", "", syscall.MS_BIND, ""},
	}
	for _, m := range inner {
		at := filepath.Join(Root, m.at)
		if mounted(at) {
			continue
		}
		if err := syscall.Mount(m.src, at, m.fstype, m.flags, m.data); err != nil {
			return fmt.Errorf("mounting %s: %w", at, err)
		}
	}
	if err := copyHelper(); err != nil {
		return err
	}
	preparedOK = true
	return nil
}

// mountSystem mounts the first Fire OS partition that has the model, read-only.
func mountSystem() error {
	if mounted(Root) {
		if _, err := os.Stat(filepath.Join(Root, Manifest)); err == nil {
			return nil
		}
		return fmt.Errorf("%s is mounted but has no %s", Root, Manifest)
	}
	if err := os.MkdirAll(Root, 0o755); err != nil {
		return err
	}
	var errs []error
	for _, dev := range partitions {
		if _, err := os.Stat(dev); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := syscall.Mount(dev, Root, "ext4", syscall.MS_RDONLY|syscall.MS_NOSUID|syscall.MS_NODEV, ""); err != nil {
			errs = append(errs, fmt.Errorf("mounting %s: %w", dev, err))
			continue
		}
		if _, err := os.Stat(filepath.Join(Root, Manifest)); err == nil {
			slog.Info("Fire OS mounted for Amazon's wake word engine", "partition", dev, "at", Root)
			return nil
		}
		_ = syscall.Unmount(Root, 0)
		errs = append(errs, fmt.Errorf("%s has no %s", dev, Manifest))
	}
	return errors.Join(errs...)
}

// copyHelper puts the helper in the chroot's /data, the one place in it that can be written.
func copyHelper() error {
	src, err := os.Open(helperPath())
	if err != nil {
		return err
	}
	defer src.Close()
	dst := filepath.Join(Root, "data", Helper)
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, src); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// Start runs a helper. It returns once the process is started; the model loads in the next second or so, and
// Ready says when it has.
func Start() (*Process, error) {
	if err := prepare(); err != nil {
		return nil, err
	}
	cmd := &exec.Cmd{
		Path: "/data/" + Helper,
		Args: []string{Helper, Manifest},
		Env:  []string{"ANDROID_ROOT=/system", "ANDROID_DATA=/data", "PATH=/system/bin"},
		Dir:  "/",
		SysProcAttr: &syscall.SysProcAttr{
			Chroot:    Root,
			Pdeathsig: syscall.SIGKILL, // not left running if the daemon dies
		},
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	errs, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting %s: %w", Helper, err)
	}
	go func() {
		s := bufio.NewScanner(errs)
		for s.Scan() {
			// Bionic's linker on Fire OS 7 does not know the PIE flag today's linkers set, and says so each start.
			if line := s.Text(); !strings.Contains(line, "unsupported flags DT_FLAGS_1") {
				slog.Warn("pryon helper", "line", line)
			}
		}
	}()
	p := newProcess(in, out, func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	go func() {
		err := cmd.Wait()
		p.dead.Store(true)
		slog.Warn("pryon helper exited", "err", err)
	}()
	slog.Info("pryon helper started", "pid", cmd.Process.Pid)
	return p, nil
}
