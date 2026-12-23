package toolstore

import "strconv"

// The script's exit codes when what it unpacks passes a limit. Any other code but
// 0 is a failed unpack, with its reason on stderr.
const (
	unpackTooBigExit       = 90 // CULIBOX_TOOL_MAX_KB
	unpackTooManyFilesExit = 91 // CULIBOX_TOOL_MAX_FILES
)

// unpackLimitEnv is the two limits the script keeps, as its inputs. They are the
// ones Import is given, so the two cannot disagree on how large a tool may be.
func unpackLimitEnv(lim Limits) []string {
	return []string{
		"CULIBOX_TOOL_MAX_KB=" + strconv.FormatInt(lim.UnpackedBytes>>10, 10),
		"CULIBOX_TOOL_MAX_FILES=" + strconv.Itoa(lim.Files),
	}
}

// unpackRefusal is what an exit code of the script says about the tool, the same
// refusal Import gives for that limit, or nil when it says nothing.
func unpackRefusal(exit int, lim Limits) *Refusal {
	switch exit {
	case unpackTooBigExit:
		return &Refusal{Code: CodeTooBigUnpacked, Limit: lim.UnpackedBytes}
	case unpackTooManyFilesExit:
		return &Refusal{Code: CodeTooManyFiles, Limit: int64(lim.Files)}
	}
	return nil
}

// unpackScript runs in the install container as `sh -c`: it takes a downloaded
// file on stdin and writes the unpacked tool to stdout as a tar of one folder,
// files/. Everything it is told comes in by name, never inside this text:
//
//	CULIBOX_TOOL_DIR        the work folder, which it makes
//	CULIBOX_TOOL_MAX_KB     how much the unpacked tool may take on the disk
//	CULIBOX_TOOL_MAX_FILES  how many files, folders and links it may hold
//	CULIBOX_TOOL_SHA256     the file's fingerprint
//	CULIBOX_TOOL_FORMAT     tar.gz, tar.xz, zip or bare (the file is the program)
//	CULIBOX_TOOL_STRIP      leading folders to drop, tar formats only
//	CULIBOX_TOOL_EXCLUDE    folders not to unpack, one per line, as the archive
//	                        names them before the strip, tar formats only
//	CULIBOX_TOOL_PROGRAM    for bare: the program's path in files/
//
// The two limits come from unpackLimitEnv.
//
// It is not what keeps a bad archive out: the container holds nothing worth
// reaching, and Import judges every entry of the stream. The one thing it must do
// itself is stop an archive that fills the disk, with bytes or with inodes, because
// the volume has no limit and Import only sees a tool that is already unpacked.
const unpackScript = `set -eu
umask 022
dir=$CULIBOX_TOOL_DIR

fail() { echo "$1" >&2; exit 1; }

mkdir "$dir"
cat > "$dir/.dl"
printf '%s  %s\n' "$CULIBOX_TOOL_SHA256" "$dir/.dl" | sha256sum -c >&2 || fail "the file does not match its fingerprint"

case $CULIBOX_TOOL_FORMAT in
tar.gz | tar.xz) ;;
zip | bare)
	[ "$CULIBOX_TOOL_STRIP" = 0 ] && [ -z "$CULIBOX_TOOL_EXCLUDE" ] || fail "only a tar can lose folders"
	;;
*) fail "unknown format" ;;
esac
[ "$CULIBOX_TOOL_FORMAT" != bare ] || [ -n "${CULIBOX_TOOL_PROGRAM:-}" ] || fail "a bare program needs a name"

# The names are taken as they are: anchored, so only the archive's own top level
# matches, and without wildcards.
set -- --anchored --no-wildcards
while IFS= read -r folder; do
	[ -z "$folder" ] || set -- "$@" "--exclude=$folder"
done <<END
$CULIBOX_TOOL_EXCLUDE
END

# Runs in the background. The execs make $! the unpacker itself, and setsid gives it
# a group of its own for the gzip or xz it starts.
# The file limit (in 512-byte blocks) is just over the whole limit: a single file
# that reaches it is seen as too big by the look after it.
unpack() {
	ulimit -f $((CULIBOX_TOOL_MAX_KB * 2 + 2))
	case $CULIBOX_TOOL_FORMAT in
	tar.gz) exec setsid tar --no-same-owner --no-same-permissions --strip-components="$CULIBOX_TOOL_STRIP" "$@" -C "$dir/files" -xzf "$dir/.dl" ;;
	tar.xz) exec setsid tar --no-same-owner --no-same-permissions --strip-components="$CULIBOX_TOOL_STRIP" "$@" -C "$dir/files" -xJf "$dir/.dl" ;;
	zip) exec setsid unzip -q "$dir/.dl" -d "$dir/files" ;;
	bare) exec setsid install -D -m 0755 "$dir/.dl" "$dir/files/$CULIBOX_TOOL_PROGRAM" ;;
	esac
}

size() { du -sk "$dir" 2>/dev/null | cut -f1; }
inodes() { du -s --inodes "$dir" 2>/dev/null | cut -f1; }
# Until setsid has run there is no group, so the process is named too. The -s and the
# -- are the one spelling every sh takes for a group.
signal() {
	kill -s "$1" "$pid" 2>/dev/null || true
	kill -s "$1" -- "-$pid" 2>/dev/null || true
}
stop() { echo "$2" >&2; exit "$1"; }
# A folder the archive made unreadable would hide what is in it from du, so all are
# opened first, by one process: an archive can hold very many. A du that says nothing
# counts as over.
stop_if_over() {
	chmod -R u+rwX "$dir/files" 2>/dev/null || true
	kb=$(size)
	[ "${kb:-$((max_kb + 1))}" -le "$max_kb" ] || stop 90 "the tool is too large when unpacked"
	files=$(inodes)
	[ "${files:-$((max_files + 1))}" -le "$max_files" ] || stop 91 "the tool holds too many files"
}

# The download and the two folders are there before the tool and are not part of it.
mkdir "$dir/files"
max_kb=$(($(size) + CULIBOX_TOOL_MAX_KB))
max_files=$(($(inodes) + CULIBOX_TOOL_MAX_FILES))
unpack "$@" </dev/null >&2 &
pid=$!
# However the script ends from here on, the unpacker ends before it, paused or not.
trap 'signal KILL; wait "$pid" || true' EXIT
while kill -0 "$pid" 2>/dev/null; do
	# The unpacker stands still during a look. An archive can make a look slow, and
	# that must not be time to write on.
	signal STOP
	stop_if_over
	signal CONT
	sleep 1
done
status=0
wait "$pid" || status=$?
trap - EXIT
stop_if_over
[ "$status" = 0 ] || fail "the file could not be unpacked"

rm "$dir/.dl"
exec tar -C "$dir" -cf - files
`
