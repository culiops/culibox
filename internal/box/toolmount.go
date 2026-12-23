package box

// ToolMount is the mount of a host folder that holds programs, at boxPath in
// the box: read-only, as every extra mount is, and identity-checked, so a folder
// swapped after its last check on the host never reaches the agent. id is the
// identity that check read, nil where the box VM reads it (macOS, see CheckID).
func ToolMount(host, boxPath string, id *FileID) Mount {
	return Mount{Host: host, Box: boxPath, ID: id, CheckID: true, kind: mountTool}
}

// toolMountName names a ToolMount in a refusal: by the kind's name, or as a
// plain folder when the mount has words of its own (ReplacedMsg), which says it
// is not a folder of that kind.
func toolMountName(mt Mount) string {
	if mt.ReplacedMsg != "" {
		return "folder " + mt.Host
	}
	return ToolFolderKind + " " + mt.Host
}

// toolMountReplaced is the refusal when the box does not show the checked folder
// at a ToolMount: ReplacedMsg when the mount has one, else the kind's words. It
// is the context mounts' kind of refusal, so callers show it the same way, but
// the folder is never called a context path.
func toolMountReplaced(mt Mount) error {
	if mt.ReplacedMsg != "" {
		return &ctxMountError{ctxPathError{msg: mt.ReplacedMsg}}
	}
	return &ctxMountError{ctxPathError{msg: mt.Host + ": this " + ToolFolderKind +
		" was replaced since the box started; end the sessions in this box, then start again"}}
}
