package library

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/culiops/culibox/internal/toolstore"
)

// Texts of the tool store's part of the Library. Each is one constant so the
// founder can change it in one place.
const (
	ToolNoFingerprintText  = "Paste the fingerprint the publisher lists for this file."
	ToolMismatchText       = "The downloaded file does not match the fingerprint. CuliBox kept nothing."
	ToolDownloadText       = "CuliBox could not download this file. Try again."
	ToolRedirectText       = "The download moved to another site, which CuliBox does not follow."
	ToolNoProgramText      = "No program was found in this download."
	ToolNoArchText         = "Not available for this computer's processor."
	ToolTooLargeFormat     = "This download is too large (limit: %d MB)."
	ToolOtherArchFormat    = "This program is built for another kind of processor. Choose the publisher's file for Linux on %s."
	ToolOtherSystemFormat  = "This program is not built for Linux. Choose the publisher's file for Linux on %s."
	ProgramOtherArchFormat = "%s will not run in a box: it is built for another kind of processor."
	ProgramOtherSysFormat  = "%s will not run in a box: it is not built for Linux."
	ToolDiskFormat         = "There is not enough free disk space for this (it needs %d GB)."
	ToolTimeFormat         = "The install took longer than %d minutes and was stopped."

	// toolContentFormat takes one of the reasons under it.
	toolContentFormat     = "CuliBox did not install this: %s."
	toolReasonLinkOut     = "it contains a link that leads out of the tool or to nothing"
	toolReasonHardLink    = "it contains a hard link"
	toolReasonDevice      = "it contains a device file"
	toolReasonCaseClash   = "two files have names that differ only in capital letters"
	toolReasonManyFormat  = "it holds too many files (limit: %d)"
	toolReasonLargeFormat = "it is too large when unpacked (limit: %d GB)"
	toolReasonBadName     = "it contains a file name CuliBox cannot keep"

	// ToolInstallingFormat takes the tool's name (code installing).
	ToolInstallingFormat = "%s is installing. Cancel the install first."

	ToolStoreFullFormat      = "The tool store is full (limit: %d GB). Uninstall or remove a tool you do not use."
	ToolDockerSilentText     = "Docker did not answer. Try again."
	toolLastFailedPrefix     = "The last install failed: " // then why, where nothing else says that it failed
	ToolDiskText             = "There is not enough free disk space for this."
	ToolCancelledText        = "The install was cancelled."
	ToolStoreDamagedText     = "CuliBox cannot read which tools are installed. The full error is in the CuliBox log."
	ToolFailedText           = "CuliBox could not finish this. The full error is in the CuliBox log."
	ToolSumsText             = "CuliBox could not read a fingerprint for this file at that address. Paste the fingerprint itself."
	ToolSumsTooLargeFormat   = "The file at the fingerprint's address is too large (limit: %d KB). Paste the fingerprint itself."
	ToolFormatText           = "CuliBox can unpack .tar.gz, .tar.xz and .zip files. Choose one of those from the publisher."
	ToolQueueText            = "Too many installs are waiting. Try again in a few minutes."
	ToolWaitText             = "CuliBox is installing another tool. Try again when it is done."
	ToolBusyFormat           = "%s is being changed. Try again in a moment."
	ToolStillCheckingText    = "CuliBox is still checking this download."
	ToolBeingAddedText       = "This tool is being added."
	ToolMCPAddedOnlyText     = "Only a tool you added can be used as an MCP server."
	ToolMCPNotReadyFormat    = "%s is not installed. Install it first."
	ToolMCPProgramText       = "The installed version of this tool has no program of that name."
	ToolMCPArgsFormat        = "Use at most %d arguments of at most %d characters each, without line breaks."
	ToolMCPSecretFormat      = "Argument %d holds %s, and a box can read the arguments. Add the secret in Credentials and choose it under Token it needs."
	ToolMCPVariableFormat    = "Argument %d has a variable in ${ }, and a box does not fill those in. Write the value itself. For a secret, use Token it needs."
	ToolMCPInstallingFormat  = "%s is still installing. Try again when it is done."
	ToolMCPFailedFormat      = "The last install of %s failed. %s" // then why, a sentence of its own
	ToolMCPProviderText      = "CuliBox has no token form for this provider."
	ToolRemoveInsteadText    = "You added this tool. Remove it instead."
	ToolNameHeldText         = "A tool you added has this name, so CuliBox keeps its files and does not install its own. Rename yours in library.json, then restart CuliBox."
	ToolBadVersionText       = "A version is up to 64 characters of visible text."
	ToolNothingPickedText    = "Tick at least one program to add."
	ToolNotInCheckText       = "That program is not in this check. Check the address again."
	ToolTooManyProgramFormat = "A tool can add at most %d programs. Untick some."
)

// The codes of a refusal that are not the tool store's own.
const (
	codeNoFingerprint = "no_fingerprint" // the page shows the fingerprint field
	codeInstalling    = "installing"
	codeBusy          = "busy"
)

func programRefuseText(f toolstore.ProgramFact) string {
	switch f.Refuse {
	case toolstore.CodeOtherArch:
		return fmt.Sprintf(ProgramOtherArchFormat, f.Program)
	case toolstore.CodeOtherSystem:
		return fmt.Sprintf(ProgramOtherSysFormat, f.Program)
	}
	return ""
}

// showToolText is text out of a download that is safe to show: one line, nothing
// that hides or turns text around, and not too long.
func showToolText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() > maxShownPath {
			b.WriteString("...")
			break
		}
		if r != unicode.ReplacementChar && unicode.IsPrint(r) {
			b.WriteRune(r)
			continue
		}
		q := strconv.QuoteRuneToASCII(r)
		b.WriteString(q[1 : len(q)-1])
	}
	return b.String()
}

// toolFailure is the refusal for a fault that is not the tool's. The cause goes to
// the log only.
func toolFailure(what string, err error) *Refusal {
	log.Printf("library: %s: %q", what, err)
	return &Refusal{Code: toolstore.CodeContainer, Text: ToolFailedText}
}

// submitRefusal is why the runner did not take a job.
func submitRefusal(err error) *Refusal {
	if errors.Is(err, toolstore.ErrQueueFull) {
		return &Refusal{Code: codeBusy, Text: ToolQueueText}
	}
	return toolFailure("starting an install", err)
}

// toolRefusal is a refusal of the tool store in the words a person reads. arch is
// the box image's processor. A Limit of 0 is not known: state.json keeps the code
// alone.
func toolRefusal(r *toolstore.Refusal, arch toolstore.Arch) *Refusal {
	lim := toolstore.DefaultLimits()
	limit := func(standard int64) int64 { return cmp.Or(r.Limit, standard) }
	content := func(reason string) string { return fmt.Sprintf(toolContentFormat, reason) }
	built := string(arch)
	if arch == toolstore.ArchAMD64 {
		built = "amd64 (also called x86_64)"
	}
	text := ToolFailedText
	switch r.Code {
	case toolstore.CodeDownload:
		text = ToolDownloadText
	case toolstore.CodeTooLarge:
		text = fmt.Sprintf(ToolTooLargeFormat, limit(lim.DownloadBytes)>>20)
	case toolstore.CodeRedirect:
		text = ToolRedirectText
	case toolstore.CodeChecksum:
		text = ToolMismatchText
	case toolstore.CodeAddress:
		text = AddressNotValidText
	case toolstore.CodeLinkOut:
		text = content(toolReasonLinkOut)
	case toolstore.CodeHardLink:
		text = content(toolReasonHardLink)
	case toolstore.CodeDevice:
		text = content(toolReasonDevice)
	case toolstore.CodeCaseClash:
		text = content(toolReasonCaseClash)
	case toolstore.CodeBadName:
		text = content(toolReasonBadName)
	case toolstore.CodeTooManyFiles:
		text = content(fmt.Sprintf(toolReasonManyFormat, limit(int64(lim.Files))))
	case toolstore.CodeTooBigUnpacked:
		text = content(fmt.Sprintf(toolReasonLargeFormat, limit(lim.UnpackedBytes)>>30))
	case toolstore.CodeNoProgram:
		text = ToolNoProgramText
	case toolstore.CodeOtherArch:
		text = fmt.Sprintf(ToolOtherArchFormat, built)
	case toolstore.CodeOtherSystem:
		text = fmt.Sprintf(ToolOtherSystemFormat, built)
	case toolstore.CodeDisk:
		text = ToolDiskText
		if r.Limit > 0 {
			text = fmt.Sprintf(ToolDiskFormat, (r.Limit+1<<30-1)>>30) // rounded up: less is not enough
		}
	case toolstore.CodeStoreFull:
		text = fmt.Sprintf(ToolStoreFullFormat, limit(lim.StoreBytes)>>30)
	case toolstore.CodeTimeout:
		text = fmt.Sprintf(ToolTimeFormat, limit(int64(lim.JobTime/time.Minute)))
	case toolstore.CodeCancelled:
		text = ToolCancelledText
	case toolstore.CodeBoxUnavailable:
		text = cmp.Or(r.Text, ToolFailedText)
	}
	return &Refusal{Code: r.Code, Text: text}
}
