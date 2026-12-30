package health

import (
	"path/filepath"
	"strings"
)

// categoryOf is the storage category of one top-level entry of the data
// folder, by its name and whether it is a directory. The boxstate folder is
// split one level down by boxstateKey; categoryOf reports its catch-all.
func categoryOf(top string, isDir bool) string {
	if !isDir && (strings.HasSuffix(top, ".bak") || strings.Contains(top, ".pre-")) {
		return "backups"
	}
	switch {
	case top == "boxstate":
		return "boxstate.other"
	case top == "accounts" || top == "accounts.json":
		return "accounts"
	case top == "bundle" || top == "bundle.imports" || (isDir && (top == "library" || top == "library-sessions" || top == "tools")):
		return "bundle"
	case top == "store":
		return "store"
	case strings.HasPrefix(top, "audit.db") || top == "audit.mark" || strings.HasPrefix(top, "analytics.db"):
		return "databases"
	case top == "backups" && isDir:
		return "backups"
	case strings.HasPrefix(top, "service.log"):
		return "logs"
	case isDir && (top == "vm" || top == "docker"):
		return "vm"
	case top == "clone-bases" || top == "clone-fetch" || top == "handback":
		return "clone"
	}
	return "other"
}

// boxstateKey is the category of one direct child of the boxstate folder.
func boxstateKey(child string) string {
	switch {
	case strings.HasPrefix(child, "ab-box-"):
		return "boxstate.homes"
	case child == ".conversations":
		return "boxstate.conversations"
	case child == ".kept":
		return "boxstate.kept"
	}
	return "boxstate.other"
}

// categoryOfRel is the category of any entry, given its path relative to the
// data folder. Only the first one or two path elements decide; nothing below
// them is ever looked at, so no deeper name can reach a result.
func categoryOfRel(rel string, isDir bool) string {
	if rel == "." || rel == "" {
		return "other"
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if parts[0] == "boxstate" && len(parts) > 1 {
		return boxstateKey(parts[1])
	}
	return categoryOf(parts[0], isDir || len(parts) > 1)
}
