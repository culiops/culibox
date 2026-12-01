// Package health holds CuliBox's own health facts: free space on the disks it
// writes to, what CuliBox itself stores, and (later) what runs in the boxes.
//
// Nothing here is sampled while nobody looks, and a value that could not be
// measured says so ("unavailable", "measuring") instead of reading as 0.
package health

import "time"

// Schema is the snapshot schema version. Fields are added, never renamed.
const Schema = 1

// Roles a disk can play for CuliBox.
const (
	RoleData   = "data"
	RoleClones = "clones"
	RoleDocker = "docker"
	RoleVMDisk = "vm-disk"
)

// Disk levels.
const (
	DiskOK       = "ok"
	DiskLow      = "low"
	DiskCritical = "critical"
)

// Snapshot is the sanitised health contract (#398 consumes it). Rules:
//   - no path, file name, args, env, title, workspace, repo, profile or
//     account name appears in any type reachable from it;
//   - strings are fixed enums or fixed reason text only (the allowlist in
//     TestSnapshotStringFieldsAllowlisted enforces this: a new string field
//     fails until it is added there with a reason);
//   - process names (comm) live in ProcList / BoxTop, never in a Snapshot;
//   - boxes are keyed by a box hash, sessions by session id;
//   - JSON names are snake_case; fields are added, never renamed.
type Snapshot struct {
	Schema int       `json:"schema"`
	At     time.Time `json:"at"`
	// Measuring: some part is still being measured (storage's first walk, or
	// no fresh process sample); each part carries its own signal
	// (storage.measuring, a missing server).
	Measuring bool      `json:"measuring,omitempty"`
	Disks     []Disk    `json:"disks"`
	Storage   *Storage  `json:"storage,omitempty"`
	Server    *Server   `json:"server,omitempty"`
	Children  *Children `json:"children,omitempty"`
	Boxes     []Box     `json:"boxes,omitempty"`
	VM        *VM       `json:"vm,omitempty"`
	Host      *Host     `json:"host,omitempty"`
	// Sessions are the live sessions' numbers, keyed by session id.
	Sessions []SessionUsage `json:"sessions,omitempty"`
}

// VM is the box VM's memory and docker-root disk, from inside it (macOS only).
// MemConfigured is what the VM was given (box_vm_memory_gib); MemUsed is
// MemTotal - MemAvailable inside the VM. Unavailable: none of the measured
// numbers; DiskUnavailable: no disk numbers.
type VM struct {
	At              time.Time `json:"at"`
	MemConfigured   int64     `json:"mem_configured"`
	MemUsed         int64     `json:"mem_used"`
	DiskTotal       int64     `json:"disk_total"`
	DiskFree        int64     `json:"disk_free"`
	DiskUnavailable string    `json:"disk_unavailable,omitempty"`
	Unavailable     string    `json:"unavailable,omitempty"`
}

// DiskReport is the free-space part of a Snapshot (GET /api/health/disk).
type DiskReport struct {
	Schema int       `json:"schema"`
	At     time.Time `json:"at"`
	Disks  []Disk    `json:"disks"`
}

// Disk is the free space of one filesystem and the roles it serves.
type Disk struct {
	Roles       []string  `json:"roles"`
	TotalBytes  int64     `json:"total_bytes"`
	FreeBytes   int64     `json:"free_bytes"`
	Level       string    `json:"level"`
	At          time.Time `json:"at"`
	Unavailable string    `json:"unavailable,omitempty"`
}

// Storage is what CuliBox itself stores, by fixed category.
type Storage struct {
	At         time.Time      `json:"at"`
	TookMS     int64          `json:"took_ms"`
	Partial    bool           `json:"partial"`
	Measuring  bool           `json:"measuring"`
	Categories []Category     `json:"categories"`
	Docker     *DockerStorage `json:"docker,omitempty"`

	// walkMS is what the data-folder walk alone cost (TookMS also waits for
	// docker). The cache TTL is 20 x this (spec 4.1). Not in the JSON.
	walkMS int64
}

// Category is one storage bucket; Key is one of CategoryKeys.
type Category struct {
	Key        string `json:"key"`
	Bytes      int64  `json:"bytes"`
	Count      int    `json:"count,omitempty"`
	Unreadable int    `json:"unreadable,omitempty"`
	Mounts     int    `json:"mounts,omitempty"`
}

// DockerStorage is docker's disk use. Scope is "machine" (everything the
// daemon holds) or "culibox" (only CuliBox's images and box containers).
type DockerStorage struct {
	At            time.Time `json:"at"`
	TookMS        int64     `json:"took_ms"`
	Scope         string    `json:"scope"`
	Images        DockerUse `json:"images"`
	Containers    DockerUse `json:"containers"`
	Volumes       DockerUse `json:"volumes"`
	BuildCache    DockerUse `json:"build_cache"`
	CuliBoxImages *int64    `json:"culibox_images,omitempty"`
	BoxContainers *int64    `json:"box_containers,omitempty"`
	Unavailable   string    `json:"unavailable,omitempty"`
}

// DockerUse is the size of one docker object kind and the part docker says
// can be reclaimed.
type DockerUse struct {
	Bytes       int64 `json:"bytes"`
	Reclaimable int64 `json:"reclaimable"`
}

// CategoryKeys is the fixed set of Category.Key values.
var CategoryKeys = []string{
	"boxstate.homes", "boxstate.conversations", "boxstate.kept", "boxstate.other",
	"accounts", "bundle", "store", "databases", "backups", "logs", "vm", "clone", "other", "clones",
}
