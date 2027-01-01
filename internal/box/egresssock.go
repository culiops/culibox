package box

// A Linux box has no network (#491): its only way out is a folder of its own,
// mounted read-only at EgressMountDest, that holds a unix socket to CuliBox's
// egress proxy. internal/egress fills the folders, under EgressDirRel in the
// state root.
const (
	EgressMountDest = "/opt/agentbox-egress"
	EgressDirRel    = "egress/b"
)
