package vm

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
)

// JuiceFSConfig holds configuration for a JuiceFS volume.
type JuiceFSConfig struct {
	MetaURL    string // e.g. "postgres://juicefs:juicefs@localhost:5432/juicefs?sslmode=disable"
	Storage    string // e.g. "minio" or "s3"
	Bucket     string // e.g. "http://localhost:9000/juicefs"
	AccessKey  string // S3/MinIO access key
	SecretKey  string // S3/MinIO secret key
	VolumeName string // e.g. "agent-volumes"
	MountPoint string // e.g. "/mnt/juicefs/agents"
	CacheDir   string // local cache directory (optional)
	CacheSize  int    // cache size in MB (0 = JuiceFS default 100GB)
}

// FormatArgs returns the arguments for `juicefs format`.
// Format is idempotent — safe to call on an already-formatted volume.
func (c *JuiceFSConfig) FormatArgs() []string {
	args := []string{"format"}
	if c.Storage != "" {
		args = append(args, "--storage", c.Storage)
	}
	if c.Bucket != "" {
		args = append(args, "--bucket", c.Bucket)
	}
	if c.AccessKey != "" {
		args = append(args, "--access-key", c.AccessKey)
	}
	if c.SecretKey != "" {
		args = append(args, "--secret-key", c.SecretKey)
	}
	args = append(args, c.MetaURL, c.VolumeName)
	return args
}

// MountArgs returns the arguments for `juicefs mount`.
func (c *JuiceFSConfig) MountArgs() []string {
	args := []string{"mount", c.MetaURL, c.MountPoint, "-d"}
	if c.CacheDir != "" {
		args = append(args, "--cache-dir", c.CacheDir)
	}
	if c.CacheSize > 0 {
		args = append(args, "--cache-size", fmt.Sprintf("%d", c.CacheSize))
	}
	return args
}

// UmountArgs returns the arguments for `juicefs umount`.
func (c *JuiceFSConfig) UmountArgs() []string {
	return []string{"umount", c.MountPoint}
}

// Format initializes a JuiceFS volume. Idempotent.
func (c *JuiceFSConfig) Format() error {
	args := c.FormatArgs()
	slog.Info("formatting JuiceFS volume", "volume", c.VolumeName, "storage", c.Storage)
	cmd := exec.Command("juicefs", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("juicefs format: %w", err)
	}
	return nil
}

// Mount mounts the JuiceFS volume at MountPoint. Creates the mount point
// directory if it doesn't exist. No-op if already mounted.
func (c *JuiceFSConfig) Mount() error {
	if IsMounted(c.MountPoint) {
		slog.Info("JuiceFS already mounted", "mountpoint", c.MountPoint)
		return nil
	}

	if err := os.MkdirAll(c.MountPoint, 0o755); err != nil {
		return fmt.Errorf("create mount point: %w", err)
	}

	args := c.MountArgs()
	slog.Info("mounting JuiceFS", "mountpoint", c.MountPoint)
	cmd := exec.Command("juicefs", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("juicefs mount: %w", err)
	}

	slog.Info("JuiceFS mounted", "mountpoint", c.MountPoint)
	return nil
}

// Umount unmounts the JuiceFS volume. No-op if not mounted.
func (c *JuiceFSConfig) Umount() error {
	if !IsMounted(c.MountPoint) {
		return nil
	}

	args := c.UmountArgs()
	slog.Info("unmounting JuiceFS", "mountpoint", c.MountPoint)
	cmd := exec.Command("juicefs", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("juicefs umount: %w", err)
	}

	slog.Info("JuiceFS unmounted", "mountpoint", c.MountPoint)
	return nil
}

// IsMounted checks whether a path is a JuiceFS mount point by reading
// /proc/mounts for a JuiceFS entry.
func IsMounted(mountPoint string) bool {
	data, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[1] == mountPoint && fields[2] == "fuse.juicefs" {
			return true
		}
	}
	return false
}

// EnsureReady checks that the juicefs binary is available.
func EnsureReady() error {
	_, err := exec.LookPath("juicefs")
	if err != nil {
		return fmt.Errorf("juicefs binary not found in PATH: %w", err)
	}
	return nil
}
