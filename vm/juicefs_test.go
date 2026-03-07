package vm

import (
	"os/exec"
	"testing"
)

func TestJuiceFSConfig_FormatArgs(t *testing.T) {
	cfg := JuiceFSConfig{
		MetaURL:    "postgres://juicefs:juicefs@localhost:5432/juicefs?sslmode=disable",
		Storage:    "minio",
		Bucket:     "http://localhost:9000/juicefs",
		AccessKey:  "minioadmin",
		SecretKey:  "minioadmin",
		VolumeName: "agent-volumes",
		MountPoint: "/mnt/juicefs/agents",
	}

	args := cfg.FormatArgs()

	// Must contain: format --storage minio --bucket <url> --access-key ... --secret-key ... <meta> <name>
	if len(args) < 10 {
		t.Fatalf("expected at least 10 args, got %d: %v", len(args), args)
	}
	if args[0] != "format" {
		t.Errorf("args[0] = %q, want 'format'", args[0])
	}
	// Last two args: meta URL and volume name
	if args[len(args)-1] != "agent-volumes" {
		t.Errorf("last arg = %q, want 'agent-volumes'", args[len(args)-1])
	}
	if args[len(args)-2] != cfg.MetaURL {
		t.Errorf("second-to-last arg = %q, want meta URL", args[len(args)-2])
	}
}

func TestJuiceFSConfig_MountArgs(t *testing.T) {
	cfg := JuiceFSConfig{
		MetaURL:    "postgres://juicefs:juicefs@localhost:5432/juicefs?sslmode=disable",
		MountPoint: "/mnt/juicefs/agents",
	}

	args := cfg.MountArgs()

	// Must contain: mount <meta> <mountpoint> -d
	if len(args) < 3 {
		t.Fatalf("expected at least 3 args, got %d: %v", len(args), args)
	}
	if args[0] != "mount" {
		t.Errorf("args[0] = %q, want 'mount'", args[0])
	}
	if args[1] != cfg.MetaURL {
		t.Errorf("args[1] = %q, want meta URL", args[1])
	}
	if args[2] != cfg.MountPoint {
		t.Errorf("args[2] = %q, want mount point", args[2])
	}
}

func TestJuiceFSConfig_UmountArgs(t *testing.T) {
	cfg := JuiceFSConfig{
		MountPoint: "/mnt/juicefs/agents",
	}

	args := cfg.UmountArgs()

	if len(args) != 2 {
		t.Fatalf("expected 2 args, got %d: %v", len(args), args)
	}
	if args[0] != "umount" {
		t.Errorf("args[0] = %q, want 'umount'", args[0])
	}
	if args[1] != cfg.MountPoint {
		t.Errorf("args[1] = %q, want mount point", args[1])
	}
}

func TestIsMounted_NotMounted(t *testing.T) {
	// A path that definitely isn't a JuiceFS mount.
	if IsMounted("/tmp/definitely-not-juicefs-" + t.Name()) {
		t.Error("expected false for non-mounted path")
	}
}

func TestJuiceFSBinaryCheck(t *testing.T) {
	// Just verify the lookup logic works (binary may or may not exist).
	_, err := exec.LookPath("juicefs")
	// We don't fail either way — just confirm no panic.
	_ = err
}
