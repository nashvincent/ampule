//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func reconcileJails() error {
	ids, err := discoverJailIDs(filepath.Join("/sys/fs/cgroup", "ampule"), filepath.Join(jailBase, "firecracker"))
	if err != nil {
		return err
	}
	return reconcileDiscoveredJails(ids, stopJail, cleanupJail)
}

const (
	jailerBinary    = "/usr/local/bin/jailer"
	firecrackerPath = "/usr/local/bin/firecracker"
	jailBase        = "/srv/ampule/jailer"
	dataBase        = "/var/lib/ampule"
	artifactBase    = "/opt/ampule/artifacts"
	vmUID           = "10003"
	vmGID           = "10003"
)

func runJailer(jailID, attemptID, sessionID string) error {
	jailDirectory := filepath.Join(jailBase, "firecracker", jailID)
	jailRoot := filepath.Join(jailDirectory, "root")
	if _, err := os.Lstat(jailDirectory); !os.IsNotExist(err) {
		if err == nil {
			return fmt.Errorf("jail already exists")
		}
		return fmt.Errorf("inspect jail: %w", err)
	}
	if err := os.MkdirAll(jailRoot, 0o750); err != nil {
		return fmt.Errorf("create jail root: %w", err)
	}
	// The node and jailed VM share a non-privileged resource group. Parents
	// remain root-owned and non-writable, but group traversal lets the node use
	// the jailed API and VSOCK sockets after the jailer owns the root directory.
	if err := os.Chown(jailDirectory, 0, 10003); err != nil {
		return fmt.Errorf("set jail traversal group: %w", err)
	}
	if err := os.Chmod(jailDirectory, 0o750); err != nil {
		return fmt.Errorf("secure jail directory: %w", err)
	}
	resources := []struct {
		base   string
		rel    string
		target string
		write  bool
	}{
		{artifactBase, "vmlinux-6.1.177", "kernel", false},
		{dataBase, filepath.Join("attempts", attemptID, "rootfs.ext4"), "rootfs.ext4", true},
		{dataBase, filepath.Join("sessions", sessionID, "workspace.ext4"), "workspace.ext4", true},
	}
	for _, resource := range resources {
		target := filepath.Join(jailRoot, resource.target)
		if err := safeLink(resource.base, resource.rel, target); err != nil {
			_ = os.RemoveAll(jailDirectory)
			return fmt.Errorf("link %s: %w", resource.target, err)
		}
		if resource.write {
			// The hard link and node-owned source are one inode. Grant only the
			// fixed jailed-VM group read/write authority; kernel remains read-only.
			if err := os.Chown(target, -1, 10003); err != nil {
				_ = os.RemoveAll(jailDirectory)
				return fmt.Errorf("set %s VM group: %w", resource.target, err)
			}
			if err := os.Chmod(target, 0o660); err != nil {
				_ = os.RemoveAll(jailDirectory)
				return fmt.Errorf("set %s VM permissions: %w", resource.target, err)
			}
		}
	}

	arguments := []string{
		jailerBinary,
		"--id", jailID,
		"--exec-file", firecrackerPath,
		"--uid", vmUID,
		"--gid", vmGID,
		"--chroot-base-dir", jailBase,
		"--new-pid-ns",
		"--cgroup-version", "2",
		"--parent-cgroup", "ampule",
		"--cgroup", "memory.max=536870912",
		"--cgroup", "pids.max=64",
		"--resource-limit", "no-file=4096",
		"--", "--api-sock", "/run/firecracker.socket",
	}
	return syscall.Exec(jailerBinary, arguments, []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"})
}

func safeLink(base, relative, target string) error {
	baseFD, err := unix.Open(base, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(baseFD)
	fileFD, err := unix.Openat2(baseFD, relative, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	})
	if err != nil {
		return err
	}
	defer unix.Close(fileFD)
	var stat unix.Stat_t
	if err := unix.Fstat(fileFD, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("source is not a regular file")
	}
	return unix.Linkat(fileFD, "", unix.AT_FDCWD, target, unix.AT_EMPTY_PATH)
}

func cleanupJail(jailID string) error {
	cgroup := filepath.Join("/sys/fs/cgroup/ampule", jailID)
	if info, err := os.Lstat(cgroup); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("jail cgroup is not a real directory")
		}
		if events, err := os.ReadFile(filepath.Join(cgroup, "cgroup.events")); err == nil && strings.Contains(string(events), "populated 1") {
			return fmt.Errorf("jail cgroup is still populated")
		} else if err != nil {
			return fmt.Errorf("inspect jail cgroup: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect jail cgroup: %w", err)
	}
	jailDirectory := filepath.Join(jailBase, "firecracker", jailID)
	info, err := os.Lstat(jailDirectory)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("jail path is not a real directory")
		}
		if err := os.RemoveAll(jailDirectory); err != nil {
			return err
		}
	}
	if err := os.Remove(cgroup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove empty jail cgroup: %w", err)
	}
	return nil
}

func stopJail(jailID string) error {
	return stopJailAt(filepath.Join("/sys/fs/cgroup", "ampule"), jailID)
}

func stopJailAt(cgroupRoot, jailID string) error {
	cgroup := filepath.Join(cgroupRoot, jailID)
	info, err := os.Lstat(cgroup)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("jail cgroup is not a real directory")
	}
	if err := os.WriteFile(filepath.Join(cgroup, "cgroup.kill"), []byte("1\n"), 0o200); err != nil {
		return fmt.Errorf("kill jail cgroup: %w", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		events, err := os.ReadFile(filepath.Join(cgroup, "cgroup.events"))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("verify jail cgroup: %w", err)
		}
		if strings.Contains(string(events), "populated 0") {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return fmt.Errorf("jail cgroup remained populated after kill")
}
