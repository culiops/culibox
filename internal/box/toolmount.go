package box

// ToolMount is the mount of a host folder that holds programs, at boxPath in
// the box: read-only, as every extra mount is, and identity-checked, so a folder
// swapped after its last check on the host never reaches the agent. id is the
// identity that check read, nil where the box VM reads it (macOS, see CheckID).
func ToolMount(host, boxPath string, id *FileID) Mount {
	return Mount{Host: host, Box: boxPath, ID: id, CheckID: true, kind: mountTool}
}

// toolMountReplaced is the refusal when the box does not show the checked folder
// at a ToolMount. It is the context mounts' kind of refusal, so callers show it
// the same way, in words of its own: the folder is not a context path.
func toolMountReplaced(mt Mount) error {
	return &ctxMountError{ctxPathError{mt.Host + ": this " + ToolFolderKind +
		" was replaced since the box started; end the sessions in this box, then start again"}}
}
