package vm

// FirecrackerConfig holds all configuration for launching and managing
// Firecracker microVMs. Field groupings match the Python dataclass.
type FirecrackerConfig struct {
	// Binary paths
	FirecrackerBin string `json:"firecracker_bin"`
	JailerBin      string `json:"jailer_bin,omitempty"`

	// Boot assets
	KernelImagePath string `json:"kernel_image_path"`
	RootfsPath      string `json:"rootfs_path"`
	BootArgs        string `json:"boot_args"`

	// VM defaults
	DefaultMemoryMB int `json:"default_memory_mb"`
	DefaultVCPUs    int `json:"default_vcpus"`

	// State drive
	StateDriveTemplate string `json:"state_drive_template,omitempty"`
	StateDriveSizeMB   int    `json:"state_drive_size_mb"`

	// Networking
	NetworkEnabled  bool   `json:"network_enabled"`
	TapDevicePrefix string `json:"tap_device_prefix"`
	BridgeName      string `json:"bridge_name,omitempty"`

	// Vsock
	VsockEnabled bool `json:"vsock_enabled"`
	VsockCIDBase int  `json:"vsock_cid_base"`

	// Guest-side paths
	GuestStateDBMount string `json:"guest_state_db_mount"`
	GuestStateDBPath  string `json:"guest_state_db_path"`
	GuestControlPort  int    `json:"guest_control_port"`

	// Communication mode: "vsock" or "tcp"
	ControlMode string `json:"control_mode"`

	// Jailer settings (used when JailerBin is set)
	JailerChrootBase    string `json:"jailer_chroot_base"`
	JailerUID           int    `json:"jailer_uid"`
	JailerGID           int    `json:"jailer_gid"`
	JailerCgroupVersion int    `json:"jailer_cgroup_version"`
	JailerNetNS         string `json:"jailer_netns,omitempty"`

	// Secrets
	GuestSecretsMount string `json:"guest_secrets_mount"`
	SecretsConfigPath string `json:"secrets_config_path,omitempty"`

	// Snapshot store
	SnapshotStoreBackend      string `json:"snapshot_store_backend"`
	SnapshotStoreS3Bucket     string `json:"snapshot_store_s3_bucket,omitempty"`
	SnapshotStoreS3Prefix     string `json:"snapshot_store_s3_prefix"`
	SnapshotStoreS3Region     string `json:"snapshot_store_s3_region,omitempty"`
	SnapshotStoreS3EndpointURL string `json:"snapshot_store_s3_endpoint_url,omitempty"`

	// Shared data
	SharedDataEnabled    bool   `json:"shared_data_enabled"`
	SharedDataImagePath  string `json:"shared_data_image_path,omitempty"`
	SharedDataDriveID    string `json:"shared_data_drive_id"`
	SharedDataGuestMount string `json:"shared_data_guest_mount"`

	// Timeouts
	BootTimeoutSeconds     float64 `json:"boot_timeout_seconds"`
	SnapshotTimeoutSeconds float64 `json:"snapshot_timeout_seconds"`
	APIReadyTimeoutSeconds float64 `json:"api_ready_timeout_seconds"`
}

// DefaultFirecrackerConfig returns a FirecrackerConfig with all Python defaults.
func DefaultFirecrackerConfig() *FirecrackerConfig {
	return &FirecrackerConfig{
		// Binary paths
		FirecrackerBin: "firecracker",
		JailerBin:      "",

		// Boot assets
		KernelImagePath: "/opt/firecracker/vmlinux",
		RootfsPath:      "/opt/firecracker/rootfs.ext4",
		BootArgs:        "console=ttyS0 reboot=k panic=1 pci=off init=/sbin/init",

		// VM defaults
		DefaultMemoryMB: 256,
		DefaultVCPUs:    1,

		// State drive
		StateDriveTemplate: "",
		StateDriveSizeMB:   64,

		// Networking
		NetworkEnabled:  true,
		TapDevicePrefix: "vmtap",
		BridgeName:      "",

		// Vsock
		VsockEnabled: true,
		VsockCIDBase: 100,

		// Guest-side paths
		GuestStateDBMount: "/data",
		GuestStateDBPath:  "/data/state.db",
		GuestControlPort:  8080,

		// Communication mode
		ControlMode: "vsock",

		// Jailer settings
		JailerChrootBase:    "/srv/jailer",
		JailerUID:           1000,
		JailerGID:           1000,
		JailerCgroupVersion: 2,
		JailerNetNS:         "",

		// Secrets
		GuestSecretsMount: "/tmp/secrets",
		SecretsConfigPath: "",

		// Snapshot store
		SnapshotStoreBackend:       "local",
		SnapshotStoreS3Bucket:      "",
		SnapshotStoreS3Prefix:      "snapshots/",
		SnapshotStoreS3Region:      "",
		SnapshotStoreS3EndpointURL: "",

		// Shared data
		SharedDataEnabled:    false,
		SharedDataImagePath:  "",
		SharedDataDriveID:    "shared",
		SharedDataGuestMount: "/data/shared",

		// Timeouts
		BootTimeoutSeconds:     30.0,
		SnapshotTimeoutSeconds: 60.0,
		APIReadyTimeoutSeconds: 10.0,
	}
}
